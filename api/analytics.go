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
package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
)

const (
	styleScoreSeries = "style-score"
	sizeScoreSeries  = "size-score"

	// undefinedTable is the PostgreSQL error code for a missing relation.
	undefinedTable = "42P01"
)

// styleSeries are the series a style box is drawn from.
var styleSeries = []string{styleScoreSeries, sizeScoreSeries}

// AnalyticsFilter narrows a security's analytics. Empty and nil mean no limit.
type AnalyticsFilter struct {
	Series []string
	From   *time.Time
	To     *time.Time
}

// SecurityAnalyticsReader loads the analytics of one security, ordered by
// series name and then date.
type SecurityAnalyticsReader interface {
	SecurityAnalytics(ctx context.Context, figi string, filter AnalyticsFilter) ([]openapi.AnalyticSeries, error)
}

// PVDataAnalytics reads the analytics view of a pv-data database. Until the
// view is published its methods return portfolio.ErrAnalyticsUnavailable.
type PVDataAnalytics struct {
	Pool *pgxpool.Pool
}

const securityAnalyticsSQL = `
SELECT series, event_date, value, coverage
  FROM analytics
 WHERE composite_figi = $1
   AND ($2::text[] IS NULL OR series = ANY($2))
   AND ($3::date IS NULL OR event_date >= $3)
   AND ($4::date IS NULL OR event_date <= $4)
 ORDER BY series, event_date`

// SecurityAnalytics implements SecurityAnalyticsReader.
func (a PVDataAnalytics) SecurityAnalytics(ctx context.Context, figi string, filter AnalyticsFilter) ([]openapi.AnalyticSeries, error) {
	rows, err := a.Pool.Query(ctx, securityAnalyticsSQL, figi, filter.Series, filter.From, filter.To)
	if err != nil {
		return nil, analyticsError("security analytics", err)
	}
	defer rows.Close()

	found := []openapi.AnalyticSeries{}
	for rows.Next() {
		var name string
		var date time.Time
		var point openapi.AnalyticPoint
		if err := rows.Scan(&name, &date, &point.Value, &point.Coverage); err != nil {
			return nil, fmt.Errorf("security analytics scan: %w", err)
		}
		point.Date = openapi_types.Date{Time: date}
		if len(found) == 0 || found[len(found)-1].Name != name {
			found = append(found, openapi.AnalyticSeries{Name: name})
		}
		series := &found[len(found)-1]
		series.Points = append(series.Points, point)
	}
	if err := rows.Err(); err != nil {
		return nil, analyticsError("security analytics", err)
	}
	return found, nil
}

// styleScoresSelect reads the scores of $1 on every date in scored. A date on
// which none of them has a score still yields one row, with null scores.
const styleScoresSelect = `
SELECT scored.event_date, coalesce(a.composite_figi::text, ''), coalesce(a.series, ''),
       coalesce(a.value, 0), coalesce(a.coverage, 0),
       EXISTS (SELECT 1 FROM assets s
                WHERE s.composite_figi = a.composite_figi
                  AND s.asset_type::text IN ('CS', 'ADRC', 'PS'))
  FROM scored
  LEFT JOIN analytics a
    ON a.event_date = scored.event_date
   AND a.composite_figi = ANY($1)
   AND a.series = ANY($2)
 WHERE scored.event_date IS NOT NULL
 ORDER BY scored.event_date`

const latestStyleScoresSQL = `
WITH scored AS (
  SELECT max(event_date) AS event_date FROM analytics WHERE series = ANY($2)
)` + styleScoresSelect

const monthlyStyleScoresSQL = `
WITH months AS (
  SELECT month_start::date AS month_start, (month_start + interval '1 month')::date AS next_month
    FROM generate_series(date_trunc('month', $3::timestamp), $4::timestamp, interval '1 month') AS month_start
), scored AS (
  SELECT (SELECT max(event_date) FROM analytics
           WHERE series = ANY($2) AND event_date >= month_start AND event_date < next_month) AS event_date
    FROM months
)` + styleScoresSelect

// LatestStyleScores implements portfolio.StyleScoreReader.
func (a PVDataAnalytics) LatestStyleScores(ctx context.Context, figis []string) (*portfolio.StyleScores, error) {
	scores, err := a.styleScores(ctx, latestStyleScoresSQL, figis, styleSeries)
	if err != nil || len(scores) == 0 {
		return nil, err
	}
	return &scores[0], nil
}

// MonthlyStyleScores implements portfolio.StyleScoreReader.
func (a PVDataAnalytics) MonthlyStyleScores(ctx context.Context, figis []string, from, to time.Time) ([]portfolio.StyleScores, error) {
	return a.styleScores(ctx, monthlyStyleScoresSQL, figis, styleSeries, from, to)
}

func (a PVDataAnalytics) styleScores(ctx context.Context, sql string, args ...any) ([]portfolio.StyleScores, error) {
	rows, err := a.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, analyticsError("style scores", err)
	}
	defer rows.Close()

	var scored []portfolio.StyleScores
	for rows.Next() {
		var date time.Time
		var figi, series string
		var score portfolio.AnalyticScore
		var isStock bool
		if err := rows.Scan(&date, &figi, &series, &score.Value, &score.Coverage, &isStock); err != nil {
			return nil, fmt.Errorf("style scores scan: %w", err)
		}
		if len(scored) == 0 || !scored[len(scored)-1].Date.Equal(date) {
			scored = append(scored, portfolio.StyleScores{Date: date, Securities: map[string]portfolio.SecurityStyleScores{}})
		}
		if figi == "" {
			continue
		}
		securities := scored[len(scored)-1].Securities
		security := securities[figi]
		security.IsStock = isStock
		switch series {
		case styleScoreSeries:
			security.Style = &score
		case sizeScoreSeries:
			security.Size = &score
		}
		securities[figi] = security
	}
	if err := rows.Err(); err != nil {
		return nil, analyticsError("style scores", err)
	}
	return scored, nil
}

// analyticsError reports a missing view as ErrAnalyticsUnavailable.
func analyticsError(operation string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == undefinedTable {
		return fmt.Errorf("%s: %w", operation, portfolio.ErrAnalyticsUnavailable)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

var _ portfolio.StyleScoreReader = PVDataAnalytics{}

// RegisterSecurityAnalyticsRoutes mounts the security analytics endpoint. A
// nil reader responds 501.
func RegisterSecurityAnalyticsRoutes(r fiber.Router, reader SecurityAnalyticsReader) {
	r.Get("/security/:figi/analytics", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}

		// Copy off the fiber buffer: it is reused once the handler returns.
		figi := strings.Clone(strings.TrimSpace(c.Params("figi")))
		if figi == "" {
			return WriteProblemWithDetail(c, ErrInvalidParams, errEmptyFigi.Error())
		}
		filter, err := parseAnalyticsFilter(c)
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}

		series, err := reader.SecurityAnalytics(c.Context(), figi, filter)
		if errors.Is(err, portfolio.ErrAnalyticsUnavailable) {
			return WriteProblemWithDetail(c, ErrNotImplemented, portfolio.ErrAnalyticsUnavailable.Error())
		}
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(openapi.SecurityAnalyticsResponse{CompositeFigi: figi, Series: series})
	})
}

func parseAnalyticsFilter(c fiber.Ctx) (AnalyticsFilter, error) {
	var filter AnalyticsFilter
	for name := range strings.SplitSeq(c.Query("series"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			filter.Series = append(filter.Series, strings.Clone(name))
		}
	}
	var err error
	if filter.From, err = parseDateParam(c, "from"); err != nil {
		return AnalyticsFilter{}, err
	}
	if filter.To, err = parseDateParam(c, "to"); err != nil {
		return AnalyticsFilter{}, err
	}
	return filter, nil
}

// errBadDateParam is wrapped with the name of the offending parameter.
var errBadDateParam = errors.New("must be a date in YYYY-MM-DD form")

// parseDateParam returns nil when the query does not have the parameter.
func parseDateParam(c fiber.Ctx, name string) (*time.Time, error) {
	raw := c.Query(name)
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return nil, fmt.Errorf("%s %w", name, errBadDateParam)
	}
	return &parsed, nil
}
