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

	"github.com/penny-vault/pv-api/portfolio"
)

// MonthEndPositions returns the positions of the last day of each month in
// positions_daily, oldest first. The last entry is the latest day, which need
// not be a month-end. Returns ErrNotFound when there are no positions.
func (r *Reader) MonthEndPositions(ctx context.Context) ([]portfolio.DayPositions, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT date, ticker, figi, market_value FROM positions_daily
		  WHERE date IN (SELECT MAX(date) FROM positions_daily GROUP BY substr(date, 1, 7))
		  ORDER BY date, ticker, figi`)
	if err != nil {
		return nil, fmt.Errorf("month-end positions query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var months []portfolio.DayPositions
	for rows.Next() {
		var dateText string
		var position portfolio.Position
		if err := rows.Scan(&dateText, &position.Ticker, &position.Figi, &position.MarketValue); err != nil {
			return nil, fmt.Errorf("month-end positions scan: %w", err)
		}
		date, err := time.Parse(dateLayout, dateText)
		if err != nil {
			return nil, fmt.Errorf("month-end positions date %q: %w", dateText, err)
		}
		if len(months) == 0 || !months[len(months)-1].Date.Equal(date) {
			months = append(months, portfolio.DayPositions{Date: date})
		}
		if position.MarketValue == 0 {
			continue
		}
		month := &months[len(months)-1]
		month.Positions = append(month.Positions, position)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("month-end positions iterate: %w", err)
	}
	if len(months) == 0 {
		return nil, ErrNotFound
	}
	return months, nil
}
