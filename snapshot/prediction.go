// Copyright 2021-2026
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

// Prediction reads the next-trade prediction written by pvbt v0.12.0+
// (schema 6): the prediction, predicted_transactions, and predicted_holdings
// tables. Returns ErrNotFound when the snapshot predates schema 6 or
// recorded no prediction. An empty transactions list with a populated
// prediction row is valid and means the strategy would not trade.
//
// Snapshots written by pvbt v0.12.2+ (schema 7) also carry a
// predicted_annotations table; older schema-6 snapshots lack it, so it is
// read only when present.
func (r *Reader) Prediction(ctx context.Context) (*openapi.PredictionResponse, error) {
	var tables int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'prediction'`).Scan(&tables)
	if err != nil {
		return nil, fmt.Errorf("prediction table lookup: %w", err)
	}
	if tables == 0 {
		return nil, ErrNotFound
	}

	var dateStr string
	err = r.db.QueryRowContext(ctx, `SELECT date FROM prediction LIMIT 1`).Scan(&dateStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("prediction query: %w", err)
	}
	date, err := time.Parse(dateLayout, dateStr)
	if err != nil {
		return nil, fmt.Errorf("prediction parse date %q: %w", dateStr, err)
	}

	out := &openapi.PredictionResponse{
		Date:         types.Date{Time: date},
		Transactions: []openapi.PredictedTransaction{},
		Holdings:     []openapi.PredictedHolding{},
		Annotations:  []openapi.PredictionAnnotation{},
	}

	if err := r.readPredictedTransactions(ctx, out); err != nil {
		return nil, err
	}
	if err := r.readPredictedHoldings(ctx, out); err != nil {
		return nil, err
	}
	if err := r.readPredictedAnnotations(ctx, out); err != nil {
		return nil, err
	}
	if err := r.readPredictedTargets(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// readPredictedTargets fills out.Targets from predicted_targets (pvbt
// v0.16.0+, schema 10) when the prediction run set weights. It stays nil for
// older snapshots and for predictions that placed only share-quantity orders;
// a prediction that targeted all cash gets an empty list.
func (r *Reader) readPredictedTargets(ctx context.Context, out *openapi.PredictionResponse) error {
	saves, err := r.savesTargets(ctx)
	if err != nil || !saves {
		return err
	}
	var hasTargets bool
	if err := r.db.QueryRowContext(ctx, `SELECT has_targets FROM prediction LIMIT 1`).Scan(&hasTargets); err != nil {
		return fmt.Errorf("prediction has_targets: %w", err)
	}
	if !hasTargets {
		return nil
	}

	weights, err := r.readTargetWeights(ctx, `SELECT ticker, figi, weight FROM predicted_targets`)
	if err != nil {
		return err
	}
	targets := make([]openapi.PredictedTarget, 0, len(weights))
	for _, weight := range weights {
		target := openapi.PredictedTarget{Ticker: weight.Ticker, Weight: weight.Weight}
		if weight.Figi != "" {
			figi := weight.Figi
			target.Figi = &figi
		}
		targets = append(targets, target)
	}
	out.Targets = &targets
	return nil
}

func (r *Reader) readPredictedTransactions(ctx context.Context, out *openapi.PredictionResponse) error {
	rows, err := r.db.QueryContext(ctx,
		`SELECT type, ticker, figi, quantity, price, amount, justification
		   FROM predicted_transactions ORDER BY rowid`)
	if err != nil {
		return fmt.Errorf("predicted transactions query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var t openapi.PredictedTransaction
		if err := rows.Scan(&t.Type, &t.Ticker, &t.Figi, &t.Quantity, &t.Price, &t.Amount, &t.Justification); err != nil {
			return fmt.Errorf("predicted transactions scan: %w", err)
		}
		out.Transactions = append(out.Transactions, t)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("predicted transactions iterate: %w", err)
	}
	return nil
}

func (r *Reader) readPredictedHoldings(ctx context.Context, out *openapi.PredictionResponse) error {
	rows, err := r.db.QueryContext(ctx,
		`SELECT asset_ticker, asset_figi, quantity, market_value
		   FROM predicted_holdings ORDER BY asset_ticker, asset_figi`)
	if err != nil {
		return fmt.Errorf("predicted holdings query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var total float64
	for rows.Next() {
		var h openapi.PredictedHolding
		var figi string
		if err := rows.Scan(&h.Ticker, &figi, &h.Quantity, &h.MarketValue); err != nil {
			return fmt.Errorf("predicted holdings scan: %w", err)
		}
		if figi != "" {
			h.Figi = &figi
		}
		total += h.MarketValue
		out.Holdings = append(out.Holdings, h)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("predicted holdings iterate: %w", err)
	}

	out.TotalMarketValue = total

	// Weigh each position against the whole portfolio, cash included.
	// Dividing by the summed position values instead leaves cash out and
	// nets shorts against longs, so any short inflates every long's weight.
	// The predicted trades execute at the closing prices the run ended on,
	// which only exchanges cash for positions, so the last recorded equity
	// is also the equity after them.
	divisor := total

	equity, err := r.latestPortfolioValue(ctx)
	if err != nil {
		return err
	}
	if equity != nil {
		cash := *equity - total
		out.PortfolioValue = equity
		out.Cash = &cash
		divisor = *equity
	}

	if divisor > 0 {
		for i := range out.Holdings {
			out.Holdings[i].Weight = out.Holdings[i].MarketValue / divisor
		}
	}
	return nil
}

// latestPortfolioValue returns the most recent portfolio equity in
// perf_data, or nil when the snapshot has none.
func (r *Reader) latestPortfolioValue(ctx context.Context) (*float64, error) {
	var v float64
	err := r.db.QueryRowContext(ctx,
		`SELECT value FROM perf_data WHERE `+portfolioValueClause+` ORDER BY date DESC LIMIT 1`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("latest portfolio value: %w", err)
	}
	return &v, nil
}

// readPredictedAnnotations reads the predicted_annotations table (pvbt
// v0.12.2+, schema 7) in the order the strategy recorded them. Older
// schema-6 snapshots lack this table, so it is skipped rather than treated
// as an error.
func (r *Reader) readPredictedAnnotations(ctx context.Context, out *openapi.PredictionResponse) error {
	var tables int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'predicted_annotations'`).
		Scan(&tables); err != nil {
		return fmt.Errorf("predicted annotations table lookup: %w", err)
	}
	if tables == 0 {
		return nil
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT key, value FROM predicted_annotations ORDER BY rowid`)
	if err != nil {
		return fmt.Errorf("predicted annotations query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var a openapi.PredictionAnnotation
		if err := rows.Scan(&a.Key, &a.Value); err != nil {
			return fmt.Errorf("predicted annotations scan: %w", err)
		}
		out.Annotations = append(out.Annotations, a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("predicted annotations iterate: %w", err)
	}
	return nil
}
