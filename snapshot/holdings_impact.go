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
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

const (
	residualTolerance = 1e-4 // dollar tolerance on the P&L vs equity-change identity
	minTopN           = 1
	maxTopN           = 50
)

// Holdings-impact period identifiers that are always reported regardless of
// history length.
const (
	periodInception = "inception"
	periodYTD       = "ytd"
)

// ErrZeroV0 is returned when a holdings-impact period's opening equity is zero,
// which would otherwise produce a division-by-zero when computing contributions.
var ErrZeroV0 = errors.New("holdings-impact: opening equity is zero")

// ErrResidualCheck is returned when the residual of the P&L vs equity-change
// identity exceeds residualTolerance, indicating an internal accounting bug.
var ErrResidualCheck = errors.New("holdings-impact: residual check failed")

// HoldingsImpact returns per-ticker contribution to portfolio return across
// canonical periods (inception, 5y, 3y, 1y, ytd). Items per period are capped
// at topN; the remainder is summed into rest. Contributions are expressed as
// fractions of the period's opening portfolio equity; items + rest sums to
// the period's cumulative return.
func (r *Reader) HoldingsImpact(ctx context.Context, slug string, topN int) (*openapi.HoldingsImpactResponse, error) {
	topN = clampTopN(topN)

	timeline, err := r.loadTimeline(ctx)
	if err != nil {
		return nil, err
	}
	if len(timeline) == 0 {
		return nil, ErrNotFound
	}

	windows := buildPeriodWindows(timeline)

	out := &openapi.HoldingsImpactResponse{
		PortfolioSlug: slug,
		AsOf:          types.Date{Time: timeline[len(timeline)-1].date},
		Currency:      "USD",
		Periods:       make([]openapi.HoldingsImpactPeriod, 0, len(windows)),
	}
	for _, w := range windows {
		p, err := computePeriod(timeline, w, topN)
		if err != nil {
			return nil, err
		}
		out.Periods = append(out.Periods, *p)
	}
	return out, nil
}

func clampTopN(n int) int {
	if n < minTopN {
		return minTopN
	}
	if n > maxTopN {
		return maxTopN
	}
	return n
}

type periodWindow struct {
	id, label string
	startIdx  int
	endIdx    int
}

// buildPeriodWindows returns the canonical periods in the order
// inception, 5y, 3y, 1y, ytd. A window is included only if its snapped
// start index is strictly before the end index.
func buildPeriodWindows(timeline []timelineDay) []periodWindow {
	last := timeline[len(timeline)-1].date
	endIdx := len(timeline) - 1

	type spec struct {
		id, label string
		start     time.Time
	}
	specs := []spec{
		{periodInception, "Since inception", timeline[0].date},
		{"5y", "Last 5 years", time.Date(last.Year()-5, last.Month(), last.Day(), 0, 0, 0, 0, last.Location())},
		{"3y", "Last 3 years", time.Date(last.Year()-3, last.Month(), last.Day(), 0, 0, 0, 0, last.Location())},
		{"1y", "Last 1 year", time.Date(last.Year()-1, last.Month(), last.Day(), 0, 0, 0, 0, last.Location())},
		{periodYTD, "Year to date", time.Date(last.Year(), 1, 1, 0, 0, 0, 0, last.Location())},
	}

	var out []periodWindow
	for _, s := range specs {
		// Omit fixed-length trailing windows (5y/3y/1y) when history is
		// shorter than the requested span — i.e. the requested start date
		// is before the earliest bar we have. YTD and inception are always
		// reported when any timeline exists.
		if s.id != periodInception && s.id != periodYTD && timeline[0].date.After(s.start) {
			continue
		}
		idx := snapForward(timeline, s.start)
		if idx < 0 || idx >= endIdx {
			continue
		}
		// Advance past leading days where portfolio equity is zero (newly
		// funded portfolios start at V=0 before the first deposit lands).
		// If every remaining day in the window has V==0, omit the period.
		for idx < endIdx && timeline[idx].v == 0 {
			idx++
		}
		if idx >= endIdx {
			continue
		}
		out = append(out, periodWindow{id: s.id, label: s.label, startIdx: idx, endIdx: endIdx})
	}
	return out
}

// snapForward returns the first index i such that timeline[i].date >= want,
// or -1 if none exists.
func snapForward(timeline []timelineDay, want time.Time) int {
	for i, d := range timeline {
		if !d.date.Before(want) {
			return i
		}
	}
	return -1
}

// computePeriod builds one HoldingsImpactPeriod. It enforces the identity
//
//	(V1 - V0) == sum_k pnl_k
//
// by summing pnl across every ticker that appears in positions on any day in
// [startIdx..endIdx] and checking the residual against residualTolerance.
func computePeriod(timeline []timelineDay, w periodWindow, topN int) (*openapi.HoldingsImpactPeriod, error) {
	t0 := timeline[w.startIdx].date
	t1 := timeline[w.endIdx].date
	v0 := timeline[w.startIdx].v
	v1 := timeline[w.endIdx].v

	if v0 == 0 {
		return nil, fmt.Errorf("%w: period %s", ErrZeroV0, w.id)
	}

	items, totalPNL := computePeriodItems(timeline, w, v0)

	residual := (v1 - v0) - totalPNL
	if math.Abs(residual) > residualTolerance {
		return nil, fmt.Errorf("%w: period %s residual=%g", ErrResidualCheck, w.id, residual)
	}

	sort.SliceStable(items, func(i, j int) bool {
		ai, aj := math.Abs(items[i].Contribution), math.Abs(items[j].Contribution)
		if ai != aj {
			return ai > aj
		}
		bi, bj := math.Abs(items[i].AvgWeight), math.Abs(items[j].AvgWeight)
		if bi != bj {
			return bi > bj
		}
		return items[i].Ticker < items[j].Ticker
	})

	cumulativeReturn := v1/v0 - 1

	// Split top-N into items; fold the remainder into rest. Round named items
	// first, then derive rest.Contribution as round6(cumulativeReturn) minus
	// sum(round6(named)), so items + rest == round6(cumulativeReturn) exactly.
	rest := openapi.HoldingsImpactRest{}
	if len(items) > topN {
		rest.Count = int64(len(items) - topN)
		items = items[:topN]
	}
	var namedSum float64
	for i := range items {
		items[i].Contribution = round6(items[i].Contribution)
		namedSum += items[i].Contribution
	}
	rest.Contribution = round6(round6(cumulativeReturn) - namedSum)

	years := t1.Sub(t0).Hours() / 24.0 / 365.25
	annualizedReturn := 0.0
	if years > 0 {
		annualizedReturn = math.Pow(1+cumulativeReturn, 1.0/years) - 1
	}

	return &openapi.HoldingsImpactPeriod{
		AnnualizedReturn: round6(annualizedReturn),
		CumulativeReturn: round6(cumulativeReturn),
		EndDate:          types.Date{Time: t1},
		Items:            items,
		Label:            w.label,
		Period:           openapi.HoldingsImpactPeriodPeriod(w.id),
		Rest:             rest,
		StartDate:        types.Date{Time: t0},
		Years:            round6(years),
	}, nil
}

// round6 rounds x to 6 decimal places.
func round6(x float64) float64 {
	return math.Round(x*1e6) / 1e6
}

// computePeriodItems builds the per-ticker contribution items and the total
// P&L for a period window. Returns the unsorted items along with their
// summed pnl so the caller can verify the residual identity.
func computePeriodItems(timeline []timelineDay, w periodWindow, v0 float64) ([]openapi.HoldingsImpactItem, float64) {
	keys := map[tickerKey]struct{}{}
	for i := w.startIdx; i <= w.endIdx; i++ {
		for k := range timeline[i].positions {
			keys[k] = struct{}{}
		}
	}
	items := make([]openapi.HoldingsImpactItem, 0, len(keys))
	var totalPNL float64
	for k := range keys {
		item, pnl := computePeriodItem(timeline, w, k, v0)
		totalPNL += pnl
		items = append(items, item)
	}
	return items, totalPNL
}

// computePeriodItem returns the per-ticker holdings-impact item plus the
// raw P&L contribution (used to verify the residual identity).
func computePeriodItem(timeline []timelineDay, w periodWindow, k tickerKey, v0 float64) (openapi.HoldingsImpactItem, float64) {
	mv0 := timeline[w.startIdx].positions[k].mv
	mv1 := timeline[w.endIdx].positions[k].mv

	// flowSum is summed on (t0, t1] — transactions on t0 itself are excluded,
	// since mv0 already reflects the post-t0-transaction balance.
	var flowSum float64
	for i := w.startIdx + 1; i <= w.endIdx; i++ {
		flowSum += timeline[i].flows[k]
	}
	pnl := (mv1 - mv0) - flowSum

	var weightSum float64
	var weightCount int
	var holdingDays int64
	for i := w.startIdx; i <= w.endIdx; i++ {
		p := timeline[i].positions[k]
		if timeline[i].v > 0 {
			weightSum += p.mv / timeline[i].v
			weightCount++
		}
		if p.mv != 0 || p.qty != 0 {
			holdingDays++
		}
	}
	avgWeight := 0.0
	if weightCount > 0 {
		avgWeight = weightSum / float64(weightCount)
	}

	item := openapi.HoldingsImpactItem{
		Ticker:       k.ticker,
		Contribution: pnl / v0, // full precision; rounded after split below
		AvgWeight:    round6(avgWeight),
		HoldingDays:  holdingDays,
	}
	if k.figi != "" {
		figi := k.figi
		item.Figi = &figi
	}
	return item, pnl
}
