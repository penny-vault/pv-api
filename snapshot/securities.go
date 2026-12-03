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
	"sort"
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

// Securities lists every holding that appears in positions_daily on any day,
// plus the $CASH bucket. Each entry's id is the value accepted by the
// securities filter on Performance and Drawdowns.
func (r *Reader) Securities(ctx context.Context, slug string) (*openapi.PortfolioSecuritiesResponse, error) {
	timeline, err := r.loadTimeline(ctx)
	if err != nil {
		return nil, err
	}
	if len(timeline) == 0 {
		return nil, ErrNotFound
	}

	keys := timelineKeys(timeline)
	securities := make([]openapi.PortfolioSecurity, 0, len(keys))
	for k := range keys {
		securities = append(securities, summarizeSecurity(timeline, k))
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
		Securities:    securities,
	}, nil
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
