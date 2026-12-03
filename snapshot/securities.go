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
	"slices"
	"sort"
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

// securityPeriod is a canonical period over the timeline, from base point
// startIdx to end point endIdx.
type securityPeriod struct {
	id, label        string
	startIdx, endIdx int
}

// Securities lists every holding that appears in positions_daily on any day,
// plus the $CASH bucket, with each holding's compounded contribution to
// portfolio return per period. Each entry's id is the value accepted by the
// securities filter on Performance and Drawdowns, and each contribution
// matches the same window read off that filtered series.
func (r *Reader) Securities(ctx context.Context, slug string) (*openapi.PortfolioSecuritiesResponse, error) {
	timeline, err := r.loadTimeline(ctx)
	if err != nil {
		return nil, err
	}
	if len(timeline) == 0 {
		return nil, ErrNotFound
	}

	periods := securityPeriods(timeline)
	pnl := dailyPNL(timeline)
	keys := timelineKeys(timeline)
	contributionSums := make([]float64, len(periods))
	securities := make([]openapi.PortfolioSecurity, 0, len(keys))
	for k := range keys {
		security := summarizeSecurity(timeline, k)
		curve := compoundContribution(timeline, pnl, map[tickerKey]struct{}{k: {}})
		security.Contribution = make(map[string]float64, len(periods))
		for periodIdx, period := range periods {
			contribution := round6(periodReturn(curve, period))
			security.Contribution[period.id] = contribution
			contributionSums[periodIdx] += contribution
		}
		securities = append(securities, security)
	}

	allCurve := compoundContribution(timeline, pnl, keys)
	apiPeriods := make([]openapi.PortfolioSecurityPeriod, len(periods))
	for periodIdx, period := range periods {
		portfolioReturn := round6(periodReturn(allCurve, period))
		apiPeriods[periodIdx] = openapi.PortfolioSecurityPeriod{
			Period:          openapi.PortfolioSecurityPeriodPeriod(period.id),
			Label:           period.label,
			StartDate:       types.Date{Time: timeline[period.startIdx].date},
			EndDate:         types.Date{Time: timeline[period.endIdx].date},
			PortfolioReturn: portfolioReturn,
			Interaction:     round6(portfolioReturn - contributionSums[periodIdx]),
		}
	}
	sort.Slice(securities, func(i, j int) bool {
		a, b := securities[i], securities[j]
		if a.HoldingDays != b.HoldingDays {
			return a.HoldingDays > b.HoldingDays
		}
		if a.AvgWeightHeld != b.AvgWeightHeld {
			return a.AvgWeightHeld > b.AvgWeightHeld
		}
		if a.Ticker != b.Ticker {
			return a.Ticker < b.Ticker
		}
		return a.Id < b.Id
	})

	return &openapi.PortfolioSecuritiesResponse{
		PortfolioSlug: slug,
		AsOf:          types.Date{Time: timeline[len(timeline)-1].date},
		Periods:       &apiPeriods,
		Securities:    securities,
	}, nil
}

// securityPeriods returns the periods that apply to the timeline, in the
// order inception, 5y, 3y, 1y, ytd. Base points:
//
//   - inception: the first day with V > 0
//   - 5y/3y/1y: the last day on or before (last day minus N years); omitted
//     when that date is before inception
//   - ytd: the last day of the prior calendar year, or inception if the
//     portfolio started this year
//
// Every period ends on the last day. Returns nil when no day after the first
// funded day exists.
func securityPeriods(timeline []timelineDay) []securityPeriod {
	inceptionIdx := slices.IndexFunc(timeline, func(day timelineDay) bool { return day.v > 0 })
	endIdx := len(timeline) - 1
	if inceptionIdx < 0 || inceptionIdx >= endIdx {
		return nil
	}
	last := timeline[endIdx].date
	inceptionDate := timeline[inceptionIdx].date

	periods := []securityPeriod{{id: periodInception, label: labelInception, startIdx: inceptionIdx, endIdx: endIdx}}
	trailing := []struct {
		id, label string
		years     int
	}{
		{period5Y, label5Y, 5},
		{period3Y, label3Y, 3},
		{period1Y, label1Y, 1},
	}
	for _, spec := range trailing {
		target := yearsBefore(last, spec.years)
		if target.Before(inceptionDate) {
			continue
		}
		periods = append(periods, securityPeriod{
			id:       spec.id,
			label:    spec.label,
			startIdx: lastOnOrBefore(timeline, target),
			endIdx:   endIdx,
		})
	}

	ytdIdx := inceptionIdx
	for dayIdx := endIdx; dayIdx > inceptionIdx; dayIdx-- {
		if timeline[dayIdx].date.Year() < last.Year() {
			ytdIdx = dayIdx
			break
		}
	}
	periods = append(periods, securityPeriod{id: periodYTD, label: labelYTD, startIdx: ytdIdx, endIdx: endIdx})
	return periods
}

// yearsBefore returns the calendar date the given number of years before t.
func yearsBefore(t time.Time, years int) time.Time {
	return time.Date(t.Year()-years, t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// lastOnOrBefore returns the index of the last timeline day on or before
// want, or 0 when every day is after it.
func lastOnOrBefore(timeline []timelineDay, want time.Time) int {
	for dayIdx := len(timeline) - 1; dayIdx >= 0; dayIdx-- {
		if !timeline[dayIdx].date.After(want) {
			return dayIdx
		}
	}
	return 0
}

// periodReturn is the compounded return of a contribution curve over a
// period: E(b) / E(a) - 1, or 0 when E(a) is 0.
func periodReturn(curve []perfPoint, period securityPeriod) float64 {
	base := curve[period.startIdx].v
	if base == 0 {
		return 0
	}
	return curve[period.endIdx].v/base - 1
}

// summarizeSecurity computes holding statistics for one key across the full
// timeline. firstHeld/lastHeld bound the days with non-zero market value or
// quantity; a key that was never actually held falls back to the days it
// appears in positions, and to the timeline bounds if it never appears.
func summarizeSecurity(timeline []timelineDay, k tickerKey) openapi.PortfolioSecurity {
	var holdingDays int64
	var weightSum float64
	var weightCount int
	var firstHeld, lastHeld, firstSeen, lastSeen time.Time
	for _, day := range timeline {
		position, present := day.positions[k]
		if !present {
			continue
		}
		if firstSeen.IsZero() {
			firstSeen = day.date
		}
		lastSeen = day.date
		if position.mv == 0 && position.qty == 0 {
			continue
		}
		holdingDays++
		if firstHeld.IsZero() {
			firstHeld = day.date
		}
		lastHeld = day.date
		if day.v > 0 {
			weightSum += position.mv / day.v
			weightCount++
		}
	}
	if holdingDays == 0 {
		firstHeld, lastHeld = firstSeen, lastSeen
	}
	if firstHeld.IsZero() {
		firstHeld, lastHeld = timeline[0].date, timeline[len(timeline)-1].date
	}
	avgWeightHeld := 0.0
	if weightCount > 0 {
		avgWeightHeld = round6(weightSum / float64(weightCount))
	}

	security := openapi.PortfolioSecurity{
		Id:            k.securityID(),
		Ticker:        k.ticker,
		HoldingDays:   holdingDays,
		AvgWeightHeld: avgWeightHeld,
		FirstHeld:     types.Date{Time: firstHeld},
		LastHeld:      types.Date{Time: lastHeld},
	}
	if k.figi != "" {
		figi := k.figi
		security.Figi = &figi
	}
	return security
}
