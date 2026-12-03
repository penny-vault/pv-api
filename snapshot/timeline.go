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
	"fmt"
	"slices"
	"strings"
	"time"
)

const cashTicker = "$CASH"

// UnknownSecuritiesError is returned when a security filter names ids that
// the portfolio never held.
type UnknownSecuritiesError struct {
	IDs []string
}

func (e *UnknownSecuritiesError) Error() string {
	return "unknown securities: " + strings.Join(e.IDs, ", ")
}

// tickerKey identifies a holding by ticker + figi (figi may be empty for
// synthetic tickers like $CASH). Keying by both allows same-ticker rows with
// different FIGI to be treated as distinct holdings.
type tickerKey struct {
	ticker, figi string
}

// securityID is the public identifier of a holding: its composite FIGI, or
// its ticker when it has none (which is how $CASH gets the id "$CASH").
func (k tickerKey) securityID() string {
	if k.figi != "" {
		return k.figi
	}
	return k.ticker
}

type posDay struct {
	mv, qty float64
}

type timelineDay struct {
	date      time.Time
	v         float64 // perf_data portfolio equity
	positions map[tickerKey]posDay
	flows     map[tickerKey]float64
}

// loadTimeline reads perf_data, positions_daily, and transactions in three
// passes, returning one timelineDay per perf_data portfolio-equity row in date
// order. Accepts both legacy (portfolio_value) and pvbt (PortfolioEquity)
// metric names. Returns ErrNotFound when positions_daily is empty.
func (r *Reader) loadTimeline(ctx context.Context) ([]timelineDay, error) {
	byDate, order, err := r.loadTimelinePerfDays(ctx)
	if err != nil {
		return nil, err
	}
	positionRowCount, err := r.mergeTimelinePositions(ctx, byDate)
	if err != nil {
		return nil, err
	}
	if positionRowCount == 0 {
		// Pre-v5 snapshots may have perf_data without positions_daily;
		// surface as a 404 rather than computing on missing data.
		return nil, ErrNotFound
	}
	if err := r.mergeTimelineTransactions(ctx, byDate, order); err != nil {
		return nil, err
	}
	out := make([]timelineDay, 0, len(order))
	for _, ds := range order {
		out = append(out, *byDate[ds])
	}
	return out, nil
}

// loadTimelinePerfDays runs the perf_data pass, building one timelineDay per
// portfolio-equity row keyed by date.
func (r *Reader) loadTimelinePerfDays(ctx context.Context) (map[string]*timelineDay, []string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT date, value FROM perf_data
		  WHERE `+portfolioValueClause+` ORDER BY date ASC`)
	if err != nil {
		return nil, nil, fmt.Errorf("timeline perf query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	byDate := map[string]*timelineDay{}
	var order []string
	for rows.Next() {
		var ds string
		var v float64
		if err := rows.Scan(&ds, &v); err != nil {
			return nil, nil, fmt.Errorf("timeline perf scan: %w", err)
		}
		t, perr := time.Parse(dateLayout, ds)
		if perr != nil {
			return nil, nil, fmt.Errorf("timeline perf date %q: %w", ds, perr)
		}
		byDate[ds] = &timelineDay{
			date:      t,
			v:         v,
			positions: map[tickerKey]posDay{},
			flows:     map[tickerKey]float64{},
		}
		order = append(order, ds)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("timeline perf iterate: %w", err)
	}
	return byDate, order, nil
}

// mergeTimelinePositions merges positions_daily rows into byDate, returning
// the total number of position rows seen across all dates (not only those
// with a matching perf_data day).
func (r *Reader) mergeTimelinePositions(ctx context.Context, byDate map[string]*timelineDay) (int, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT date, ticker, figi, market_value, quantity FROM positions_daily ORDER BY date ASC`)
	if err != nil {
		return 0, fmt.Errorf("timeline positions query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var positionRowCount int
	for rows.Next() {
		var ds, ticker, figi string
		var mv, qty float64
		if err := rows.Scan(&ds, &ticker, &figi, &mv, &qty); err != nil {
			return 0, fmt.Errorf("timeline positions scan: %w", err)
		}
		positionRowCount++
		day, ok := byDate[ds]
		if !ok {
			continue
		}
		day.positions[tickerKey{ticker: ticker, figi: figi}] = posDay{mv: mv, qty: qty}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("timeline positions iterate: %w", err)
	}
	return positionRowCount, nil
}

// mergeTimelineTransactions attributes each transaction's cash-flow effects
// to the appropriate ticker and the $CASH bucket. A transaction dated on a day
// with no equity row (pvbt liquidates delisted holdings on such days) counts
// on the next day that has one, which is where positions first reflect it.
// order holds the keys of byDate, ascending.
func (r *Reader) mergeTimelineTransactions(ctx context.Context, byDate map[string]*timelineDay, order []string) error {
	rows, err := r.db.QueryContext(ctx,
		`SELECT date, type, ticker, figi, amount FROM transactions ORDER BY date ASC, rowid ASC`)
	if err != nil {
		return fmt.Errorf("timeline transactions query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ds, typeStr, ticker, figi string
		var amount float64
		if err := rows.Scan(&ds, &typeStr, &ticker, &figi, &amount); err != nil {
			return fmt.Errorf("timeline transactions scan: %w", err)
		}
		dayIdx, _ := slices.BinarySearch(order, ds)
		if dayIdx == len(order) {
			continue
		}
		applyTxFlow(byDate[order[dayIdx]], typeStr, ticker, figi, amount)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("timeline transactions iterate: %w", err)
	}
	return nil
}

// applyTxFlow attributes a transaction's amount to the relevant flow buckets.
// amount is the transaction's cash impact as pvbt records it: positive for
// sells, dividends and deposits; negative for buys, fees and withdrawals.
// A flow is money moving *into* a bucket. pnl = (mv1 - mv0) - flowSum subtracts
// these out so the residual is pure price/yield P&L.
func applyTxFlow(day *timelineDay, typeStr, ticker, figi string, amount float64) {
	cashKey := tickerKey{ticker: cashTicker, figi: ""}
	assetKey := tickerKey{ticker: ticker, figi: figi}
	switch typeStr {
	case "buy", "sell", "dividend", "fee":
		day.flows[assetKey] -= amount
		day.flows[cashKey] += amount
	case "deposit", txWithdrawal:
		day.flows[cashKey] += amount
	case "interest", "journal":
		// interest: organic cash P&L from idle balance; no flow attribution
		// (counting it as a flow would subtract the interest from cash's P&L,
		// but the interest IS cash's P&L).
		// journal: balance-preserving metadata adjustment; no flow attribution.
		// If pvbt ever emits a non-zero journal that breaks the residual
		// identity, the residual guard catches it loudly.
	}
}

// dailyPNL returns, for each timeline day, the P&L of every holding on that
// day:
//
//	pnl_k(t) = mv_k(t) - mv_k(t-1) - flow_k(t)
//
// The entry for the first day is empty; it has no prior day to compare to.
func dailyPNL(timeline []timelineDay) []map[tickerKey]float64 {
	out := make([]map[tickerKey]float64, len(timeline))
	if len(timeline) == 0 {
		return out
	}
	out[0] = map[tickerKey]float64{}
	for dayIdx := 1; dayIdx < len(timeline); dayIdx++ {
		today := timeline[dayIdx]
		yesterday := timeline[dayIdx-1]
		pnlByKey := make(map[tickerKey]float64, len(today.positions))
		for k := range today.positions {
			pnlByKey[k] = 0
		}
		for k := range yesterday.positions {
			pnlByKey[k] = 0
		}
		for k := range today.flows {
			pnlByKey[k] = 0
		}
		for k := range pnlByKey {
			pnlByKey[k] = today.positions[k].mv - yesterday.positions[k].mv - today.flows[k]
		}
		out[dayIdx] = pnlByKey
	}
	return out
}

// growthFactor is one day's own-return factor for a holding or selection:
// 1 + pnl / prior market value, or 1 when the prior market value was not
// positive (nothing held, or net short). The frontend applies the same rule.
func growthFactor(pnl, priorMarketValue float64) float64 {
	if priorMarketValue <= 0 {
		return 1
	}
	return 1 + pnl/priorMarketValue
}

// selectionDay describes a set of selected holdings at one day's close.
type selectionDay struct {
	date           time.Time
	portfolioValue float64
	// value is the portfolio's starting value plus the selection's cumulative
	// profit. Its change from a to b over portfolioValue(a) is the selection's
	// contribution to portfolio return.
	value float64
	// marketValue is what the selected holdings were worth.
	marketValue float64
	// returnIndex compounds the selection's own daily returns from 1.
	returnIndex float64
}

// selectionSeries computes a selectionDay for every timeline day. Profit and
// return accumulate from the first day with positive portfolio equity; days
// before it carry value = portfolio equity and returnIndex = 1.
func selectionSeries(timeline []timelineDay, selected map[tickerKey]struct{}) []selectionDay {
	pnl := dailyPNL(timeline)
	out := make([]selectionDay, len(timeline))
	funded := false
	returnIndex := 1.0
	var value float64
	for dayIdx, day := range timeline {
		var selectedPNL, marketValue float64
		for k := range selected {
			selectedPNL += pnl[dayIdx][k]
			marketValue += day.positions[k].mv
		}
		if funded {
			value += selectedPNL
			returnIndex *= growthFactor(selectedPNL, out[dayIdx-1].marketValue)
		} else {
			value = day.v
			funded = day.v > 0
		}
		out[dayIdx] = selectionDay{
			date:           day.date,
			portfolioValue: day.v,
			value:          value,
			marketValue:    marketValue,
			returnIndex:    returnIndex,
		}
	}
	return out
}

// timelineKeys returns every holding that appears in positions on any
// timeline day, plus the $CASH bucket.
func timelineKeys(timeline []timelineDay) map[tickerKey]struct{} {
	keys := map[tickerKey]struct{}{{ticker: cashTicker}: {}}
	for _, day := range timeline {
		for k := range day.positions {
			keys[k] = struct{}{}
		}
	}
	return keys
}

// resolveSecurities maps security ids to the timeline keys they name.
// Duplicate ids are ignored. Ids that match no holding are reported in an
// *UnknownSecuritiesError.
func resolveSecurities(timeline []timelineDay, securityIDs []string) (map[tickerKey]struct{}, error) {
	keysByID := map[string][]tickerKey{}
	for k := range timelineKeys(timeline) {
		id := k.securityID()
		keysByID[id] = append(keysByID[id], k)
	}
	selected := map[tickerKey]struct{}{}
	var unknown []string
	for _, id := range securityIDs {
		keys, ok := keysByID[id]
		if !ok {
			if !slices.Contains(unknown, id) {
				unknown = append(unknown, id)
			}
			continue
		}
		for _, k := range keys {
			selected[k] = struct{}{}
		}
	}
	if len(unknown) > 0 {
		return nil, &UnknownSecuritiesError{IDs: unknown}
	}
	return selected, nil
}

// loadSelection loads the timeline and returns the selection series for the
// given security ids over the full history.
func (r *Reader) loadSelection(ctx context.Context, securityIDs []string) ([]selectionDay, error) {
	timeline, err := r.loadTimeline(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := resolveSecurities(timeline, securityIDs)
	if err != nil {
		return nil, err
	}
	return selectionSeries(timeline, selected), nil
}
