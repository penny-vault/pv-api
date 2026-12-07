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
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

// WeightSource records where a TargetAllocation's weights came from.
type WeightSource string

const (
	// WeightSourceTarget: the strategy's saved target weights.
	WeightSourceTarget WeightSource = "target"
	// WeightSourcePostTrade: weights reconstructed from the latest trade
	// batch's post-trade positions, for snapshots without saved targets.
	WeightSourcePostTrade WeightSource = "postTrade"
)

// allocationIDPrefix versions the allocationId algorithm per weight source.
// A change of prefix is never reported to users as an allocation change.
var allocationIDPrefix = map[WeightSource]string{
	WeightSourceTarget:    "t1-",
	WeightSourcePostTrade: "p1-",
}

// canonicalWeightScale is the number of canonical units per unit of weight.
// Saved targets are exact up to float noise, so they keep basis points;
// post-trade weights carry whole-share rounding noise, so they are rounded
// to whole percent.
var canonicalWeightScale = map[WeightSource]float64{
	WeightSourceTarget:    10_000,
	WeightSourcePostTrade: 100,
}

// TargetWeight is one position of a TargetAllocation.
type TargetWeight struct {
	Ticker string
	Figi   string // empty when the snapshot recorded none
	Weight float64
}

// TargetAllocation is the set of weights the strategy currently wants held.
type TargetAllocation struct {
	AsOf       time.Time
	Source     WeightSource
	Items      []TargetWeight // sorted by weight descending, then ticker
	CashWeight float64
}

// CanonicalWeights returns ticker -> weight in the source's canonical units
// (whole percent for post-trade weights, basis points for saved targets).
// Positions that round to zero are left out. This map is what the
// allocationId hashes, and what the push worker diffs to count changes.
func (a *TargetAllocation) CanonicalWeights() map[string]int64 {
	scale := canonicalWeightScale[a.Source]
	out := make(map[string]int64, len(a.Items))
	for _, item := range a.Items {
		units := int64(math.Round(item.Weight * scale))
		if units == 0 {
			continue
		}
		out[item.Ticker] += units
	}
	return out
}

// AllocationID returns a stable identifier that changes only when the
// canonical weights change.
func (a *TargetAllocation) AllocationID() string {
	canonical := a.CanonicalWeights()
	tickers := make([]string, 0, len(canonical))
	for ticker := range canonical {
		tickers = append(tickers, ticker)
	}
	sort.Strings(tickers)

	var text strings.Builder
	for _, ticker := range tickers {
		text.WriteString(ticker)
		text.WriteByte('=')
		text.WriteString(strconv.FormatInt(canonical[ticker], 10))
		text.WriteByte('\n')
	}
	digest := sha256.Sum256([]byte(text.String()))
	return allocationIDPrefix[a.Source] + hex.EncodeToString(digest[:])[:16]
}

// ToAPI converts the allocation to its API shape. RunId and NextTradeDate are
// left zero, and every item name nil, for the caller to fill in.
func (a *TargetAllocation) ToAPI() *openapi.TargetAllocationResponse {
	items := make([]openapi.TargetAllocationItem, 0, len(a.Items))
	for _, item := range a.Items {
		apiItem := openapi.TargetAllocationItem{Ticker: item.Ticker, Weight: item.Weight}
		if item.Figi != "" {
			figi := item.Figi
			apiItem.Figi = &figi
		}
		items = append(items, apiItem)
	}
	return &openapi.TargetAllocationResponse{
		AsOf:         types.Date{Time: a.AsOf},
		AllocationId: a.AllocationID(),
		Items:        items,
		CashWeight:   a.CashWeight,
		WeightSource: openapi.TargetWeightSource(a.Source),
	}
}

// AllocationIDPrefix returns the source/version prefix of an allocationId,
// or "" when id has none.
func AllocationIDPrefix(id string) string {
	if dash := strings.IndexByte(id, '-'); dash >= 0 {
		return id[:dash+1]
	}
	return ""
}

// TargetAllocation returns the weights the strategy currently wants held.
// Returns ErrNotFound when the snapshot has neither saved targets nor a trade
// batch to reconstruct them from.
//
// Snapshots from pvbt v0.16.0+ (schema 10) save each batch's target book; the
// latest one is used as is (WeightSourceTarget). For older snapshots, and for
// strategies that only place share-quantity orders and so never set targets,
// the weights are reconstructed from the post-trade positions of the latest
// batch with a buy or sell (WeightSourcePostTrade). Neither reads the holdings
// table, whose end-of-backtest weights drift with prices.
func (r *Reader) TargetAllocation(ctx context.Context) (*TargetAllocation, error) {
	saved, err := r.savedTargetAllocation(ctx)
	if err != nil || saved != nil {
		return saved, err
	}
	return r.postTradeAllocation(ctx)
}

// savesTargets reports whether the snapshot was written by pvbt v0.16.0+
// (schema 10), which added the targets and predicted_targets tables and the
// has_targets columns of batches and prediction.
func (r *Reader) savesTargets(ctx context.Context) (bool, error) {
	var tables int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'targets'`).Scan(&tables); err != nil {
		return false, fmt.Errorf("targets table lookup: %w", err)
	}
	return tables > 0, nil
}

// savedTargetAllocation returns the target book of the latest batch that set
// targets, or nil when the snapshot predates saved targets or no batch set
// any. A batch that targeted all cash has the flag but no rows: an
// allocation with no items and a cash weight of 1.
func (r *Reader) savedTargetAllocation(ctx context.Context) (*TargetAllocation, error) {
	saves, err := r.savesTargets(ctx)
	if err != nil || !saves {
		return nil, err
	}

	var batchID, timestampNanos int64
	err = r.db.QueryRowContext(ctx,
		`SELECT batch_id, timestamp FROM batches WHERE has_targets = 1
		  ORDER BY timestamp DESC, batch_id DESC LIMIT 1`).Scan(&batchID, &timestampNanos)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("target allocation batch: %w", err)
	}

	items, err := r.readTargetWeights(ctx,
		`SELECT ticker, figi, weight FROM targets WHERE batch_id = ?`, batchID)
	if err != nil {
		return nil, err
	}

	// Batch timestamps are instants; the trade date is the New York date.
	batchTime := time.Unix(0, timestampNanos).In(marketcal.NewYork)
	return &TargetAllocation{
		AsOf:       time.Date(batchTime.Year(), batchTime.Month(), batchTime.Day(), 0, 0, 0, 0, time.UTC),
		Source:     WeightSourceTarget,
		Items:      items,
		CashWeight: 1 - sumWeights(items),
	}, nil
}

// readTargetWeights runs query, which selects ticker, figi and weight, and
// returns the rows sorted by weight descending, then ticker.
func (r *Reader) readTargetWeights(ctx context.Context, query string, args ...any) ([]TargetWeight, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("target weights query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := []TargetWeight{}
	for rows.Next() {
		var item TargetWeight
		if err := rows.Scan(&item.Ticker, &item.Figi, &item.Weight); err != nil {
			return nil, fmt.Errorf("target weights scan: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("target weights iterate: %w", err)
	}
	sortTargetWeights(items)
	return items, nil
}

func sumWeights(items []TargetWeight) float64 {
	total := 0.0
	for _, item := range items {
		total += item.Weight
	}
	return total
}

func (r *Reader) postTradeAllocation(ctx context.Context) (*TargetAllocation, error) {
	var batchDate sql.NullString
	err := r.db.QueryRowContext(ctx,
		`SELECT MAX(date) FROM transactions
		  WHERE batch_id = (SELECT MAX(batch_id) FROM transactions WHERE type IN ('buy','sell'))
		    AND type IN ('buy','sell')`).Scan(&batchDate)
	if err != nil {
		return nil, fmt.Errorf("target allocation batch: %w", err)
	}
	if !batchDate.Valid {
		return nil, ErrNotFound
	}

	// The first positions_daily day on or after the trade date holds the
	// positions after the batch filled.
	var positionsDate sql.NullString
	err = r.db.QueryRowContext(ctx,
		`SELECT MIN(date) FROM positions_daily WHERE date >= ?`, batchDate.String).Scan(&positionsDate)
	if err != nil {
		return nil, fmt.Errorf("target allocation positions date: %w", err)
	}
	if !positionsDate.Valid {
		return nil, ErrNotFound
	}
	asOf, err := time.Parse(dateLayout, positionsDate.String)
	if err != nil {
		return nil, fmt.Errorf("target allocation parse date %q: %w", positionsDate.String, err)
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT ticker, figi, market_value FROM positions_daily WHERE date = ?`, positionsDate.String)
	if err != nil {
		return nil, fmt.Errorf("target allocation positions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var (
		items      []TargetWeight
		valueTotal float64
	)
	for rows.Next() {
		var (
			ticker, figi string
			marketValue  float64
		)
		if err := rows.Scan(&ticker, &figi, &marketValue); err != nil {
			return nil, fmt.Errorf("target allocation positions scan: %w", err)
		}
		valueTotal += marketValue
		if ticker == cashTicker {
			continue
		}
		items = append(items, TargetWeight{Ticker: ticker, Figi: figi, Weight: marketValue})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("target allocation positions iterate: %w", err)
	}

	equity := valueTotal
	recorded, err := r.readPortfolioValueOn(ctx, asOf)
	if err != nil {
		return nil, err
	}
	if recorded != nil {
		equity = *recorded
	}
	if equity <= 0 {
		return nil, ErrNotFound
	}

	// Cash is the remainder, so items and cash always sum to 1 even when the
	// recorded equity and the summed positions differ by rounding.
	for i := range items {
		items[i].Weight /= equity
	}
	sortTargetWeights(items)

	return &TargetAllocation{
		AsOf:       asOf,
		Source:     WeightSourcePostTrade,
		Items:      items,
		CashWeight: 1 - sumWeights(items),
	}, nil
}

// sortTargetWeights orders items by weight descending, then ticker.
func sortTargetWeights(items []TargetWeight) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Weight != items[j].Weight {
			return items[i].Weight > items[j].Weight
		}
		return items[i].Ticker < items[j].Ticker
	})
}
