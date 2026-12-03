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
	"time"

	"github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

// Drawdowns streams the portfolio_value series and emits a Drawdown
// record for each peak-to-trough-to-recovery cycle, sorted by depth
// (deepest first). When securityIDs is non-empty the drawdowns are those of
// the selected securities instead: of their own return, or, when measure is
// contribution, of their cumulative profit relative to portfolio value at the
// peak. measure is ignored when securityIDs is empty.
func (r *Reader) Drawdowns(ctx context.Context, securityIDs []string, measure openapi.DrawdownMeasure) ([]openapi.Drawdown, error) {
	if len(securityIDs) > 0 {
		selection, err := r.loadSelection(ctx, securityIDs)
		if err != nil {
			return nil, err
		}
		series := make([]perfPoint, len(selection))
		for dayIdx, day := range selection {
			if measure == openapi.DrawdownMeasureContribution {
				series[dayIdx] = perfPoint{d: day.date, v: day.value, base: day.portfolioValue}
			} else {
				series[dayIdx] = perfPoint{d: day.date, v: day.returnIndex, base: day.returnIndex}
			}
		}
		return drawdownsFromSeries(series), nil
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT date, value FROM perf_data
		  WHERE `+portfolioValueClause+` ORDER BY date ASC`)
	if err != nil {
		return nil, fmt.Errorf("drawdowns query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var series []perfPoint
	for rows.Next() {
		var s string
		var v float64
		if err := rows.Scan(&s, &v); err != nil {
			return nil, fmt.Errorf("drawdowns scan: %w", err)
		}
		t, _ := time.Parse(dateLayout, s)
		series = append(series, perfPoint{d: t, v: v, base: v})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return drawdownsFromSeries(series), nil
}

// drawdownsFromSeries detects and sorts the drawdowns of an equity series.
func drawdownsFromSeries(series []perfPoint) []openapi.Drawdown {
	if len(series) == 0 {
		return nil
	}
	dds := detectDrawdowns(series)
	sortDrawdowns(dds)
	return dds
}

type perfPoint struct {
	d time.Time
	v float64
	// base is what a fall from this point is divided by to get its depth.
	base float64
}

// minDrawdownDepth is the minimum absolute depth (as a fraction) a cycle must
// reach before it is reported. Shallower cycles — noise in an uptrend — are
// discarded so callers don't receive hundreds of sub-1% blips.
const minDrawdownDepth = 0.05

// detectDrawdowns scans the equity series and emits a Drawdown for each
// peak-to-trough(-to-recovery) cycle deeper than minDrawdownDepth.
func detectDrawdowns(series []perfPoint) []openapi.Drawdown {
	indexOfDate := func(d time.Time) int {
		for i, p := range series {
			if p.d.Equal(d) {
				return i
			}
		}
		return 0
	}

	var dds []openapi.Drawdown
	peak := series[0]
	inDrawdown := false
	var trough perfPoint
	var depth float64

	for i := 1; i < len(series); i++ {
		p := series[i]
		if p.v >= peak.v {
			if inDrawdown {
				if depth <= -minDrawdownDepth {
					days := i - indexOfDate(peak.d)
					recovery := types.Date{Time: p.d}
					dds = append(dds, openapi.Drawdown{
						Start:    types.Date{Time: peak.d},
						Trough:   types.Date{Time: trough.d},
						Recovery: &recovery,
						Depth:    depth,
						Days:     &days,
					})
				}
				inDrawdown = false
			}
			peak = p
			continue
		}
		if !inDrawdown || p.v < trough.v {
			trough = p
			depth = (p.v - peak.v) / peak.base
		}
		inDrawdown = true
	}
	if inDrawdown && depth <= -minDrawdownDepth {
		days := len(series) - indexOfDate(peak.d)
		dds = append(dds, openapi.Drawdown{
			Start:  types.Date{Time: peak.d},
			Trough: types.Date{Time: trough.d},
			Depth:  depth,
			Days:   &days,
		})
	}
	return dds
}

// sortDrawdowns insertion-sorts dds by depth ascending (more negative = deeper first).
func sortDrawdowns(dds []openapi.Drawdown) {
	for i := 1; i < len(dds); i++ {
		for j := i; j > 0 && dds[j].Depth < dds[j-1].Depth; j-- {
			dds[j], dds[j-1] = dds[j-1], dds[j]
		}
	}
}
