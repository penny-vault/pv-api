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
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/runtime/types"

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
// Returns ErrNotFound when the snapshot contains no trade batch to take
// them from.
//
// The weights are the post-trade positions of the latest batch with a buy or
// sell, at the first close on or after that batch's date, divided by
// portfolio equity on the same day. They are never read from the holdings
// table, whose end-of-backtest weights drift with prices. When pvbt starts
// saving per-batch target weights, those take precedence (WeightSourceTarget).
func (r *Reader) TargetAllocation(ctx context.Context) (*TargetAllocation, error) {
	return r.postTradeAllocation(ctx)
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
	investedWeight := 0.0
	for i := range items {
		items[i].Weight /= equity
		investedWeight += items[i].Weight
	}
	sortTargetWeights(items)

	return &TargetAllocation{
		AsOf:       asOf,
		Source:     WeightSourcePostTrade,
		Items:      items,
		CashWeight: 1 - investedWeight,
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
