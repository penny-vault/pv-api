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

// SecurityAnalyticsReader loads analytics and what is needed to open funds.
type SecurityAnalyticsReader interface {
	portfolio.StyleScoreReader
	// SecurityAnalytics returns the series of each of figis, ordered by name
	// and then date. Securities without analytics are absent.
	SecurityAnalytics(ctx context.Context, figis []string, filter AnalyticsFilter) (map[string][]openapi.AnalyticSeries, error)
}

// PVDataAnalytics reads the analytics view of a pv-data database. Until the
// view is published its methods return portfolio.ErrAnalyticsUnavailable.
type PVDataAnalytics struct {
	Pool *pgxpool.Pool
}

const securityAnalyticsSQL = `
SELECT composite_figi::text, series, event_date, value, coverage
  FROM analytics
 WHERE composite_figi = ANY($1)
   AND ($2::text[] IS NULL OR series = ANY($2))
   AND ($3::date IS NULL OR event_date >= $3)
   AND ($4::date IS NULL OR event_date <= $4)
 ORDER BY composite_figi, series, event_date`

// SecurityAnalytics implements SecurityAnalyticsReader.
func (a PVDataAnalytics) SecurityAnalytics(ctx context.Context, figis []string, filter AnalyticsFilter) (map[string][]openapi.AnalyticSeries, error) {
	rows, err := a.Pool.Query(ctx, securityAnalyticsSQL, figis, filter.Series, filter.From, filter.To)
	if err != nil {
		return nil, analyticsError("security analytics", err)
	}
	defer rows.Close()

	byFigi := make(map[string][]openapi.AnalyticSeries, len(figis))
	for rows.Next() {
		var figi, name string
		var date time.Time
		var point openapi.AnalyticPoint
		if err := rows.Scan(&figi, &name, &date, &point.Value, &point.Coverage); err != nil {
			return nil, fmt.Errorf("security analytics scan: %w", err)
		}
		point.Date = openapi_types.Date{Time: date}
		found := byFigi[figi]
		if len(found) == 0 || found[len(found)-1].Name != name {
			found = append(found, openapi.AnalyticSeries{Name: name})
			byFigi[figi] = found
		}
		series := &found[len(found)-1]
		series.Points = append(series.Points, point)
	}
	if err := rows.Err(); err != nil {
		return nil, analyticsError("security analytics", err)
	}
	return byFigi, nil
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
  SELECT max(event_date) AS event_date FROM analytics
   WHERE series = ANY($2) AND ($3::date IS NULL OR event_date <= $3)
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
func (a PVDataAnalytics) LatestStyleScores(ctx context.Context, figis []string, asOf *time.Time) (*portfolio.StyleScores, error) {
	scores, err := a.styleScores(ctx, latestStyleScoresSQL, figis, styleSeries, asOf)
	if err != nil || len(scores) == 0 {
		return nil, err
	}
	return &scores[0], nil
}

// MonthlyStyleScores implements portfolio.StyleScoreReader.
func (a PVDataAnalytics) MonthlyStyleScores(ctx context.Context, figis []string, from, to time.Time) ([]portfolio.StyleScores, error) {
	return a.styleScores(ctx, monthlyStyleScoresSQL, figis, styleSeries, from, to)
}

// fundReportsSQL reads the latest report of each of $1 that is a fund, between
// $3 and $2. Reports are keyed by the fund's current ticker, in a view that also
// holds indexes, which have no asset of a fund type.
const fundReportsSQL = `
SELECT DISTINCT ON (fund.composite_figi) fund.composite_figi, report.snapshot_date, report.constituents
  FROM (SELECT DISTINCT composite_figi::text AS composite_figi, ticker
          FROM assets
         WHERE composite_figi = ANY($1)
           AND active
           AND asset_type::text IN ('ETF', 'MF', 'ETN', 'CEF')) AS fund
 CROSS JOIN LATERAL (
       SELECT snapshot_date, constituents
         FROM indices_snapshot
        WHERE index_ticker = fund.ticker
          AND snapshot_date BETWEEN $3 AND $2
        ORDER BY snapshot_date DESC
        LIMIT 1) AS report
 ORDER BY fund.composite_figi, report.snapshot_date DESC`

// maxFundReportDays is how old a fund's report may be. pv-data scores funds
// with the same limit.
const maxFundReportDays = 270

// fundConstituent is an element of a report's constituents.
type fundConstituent struct {
	Ticker        string  `json:"ticker"`
	CompositeFigi string  `json:"composite_figi"`
	Weight        float64 `json:"weight"`
}

// FundReports implements portfolio.StyleScoreReader.
func (a PVDataAnalytics) FundReports(ctx context.Context, figis []string, asOf time.Time) (map[string]portfolio.FundReport, error) {
	if len(figis) == 0 {
		return map[string]portfolio.FundReport{}, nil
	}
	rows, err := a.Pool.Query(ctx, fundReportsSQL, figis, asOf, asOf.AddDate(0, 0, -maxFundReportDays))
	if err != nil {
		return nil, analyticsError("fund reports", err)
	}
	defer rows.Close()

	reports := make(map[string]portfolio.FundReport)
	for rows.Next() {
		var figi string
		var report portfolio.FundReport
		var constituents []fundConstituent
		if err := rows.Scan(&figi, &report.Date, &constituents); err != nil {
			return nil, fmt.Errorf("fund reports scan: %w", err)
		}
		report.Holdings = make([]portfolio.FundHolding, 0, len(constituents))
		for _, held := range constituents {
			report.Holdings = append(report.Holdings, portfolio.FundHolding{
				Ticker: held.Ticker, Figi: held.CompositeFigi, Weight: held.Weight,
			})
		}
		reports[figi] = report
	}
	if err := rows.Err(); err != nil {
		return nil, analyticsError("fund reports", err)
	}
	return reports, nil
}

// An asset may have several rows, one per ticker it has traded under. The
// active and most recently updated one comes first.
const lookupSecuritiesSQL = `
SELECT composite_figi::text, ticker, coalesce(name, ''), active
  FROM assets
 WHERE composite_figi = ANY($1) OR (active AND ticker = ANY($2))
 ORDER BY active DESC, last_updated DESC NULLS LAST, ticker`

// LookupSecurities implements portfolio.StyleScoreReader.
func (a PVDataAnalytics) LookupSecurities(ctx context.Context, figis, tickers []string) (portfolio.SecurityLookup, error) {
	rows, err := a.Pool.Query(ctx, lookupSecuritiesSQL, figis, tickers)
	if err != nil {
		return portfolio.SecurityLookup{}, fmt.Errorf("lookup securities: %w", err)
	}
	defer rows.Close()

	lookup := portfolio.SecurityLookup{
		ByFigi:   make(map[string]portfolio.SecurityIdentity),
		ByTicker: make(map[string]portfolio.SecurityIdentity),
	}
	for rows.Next() {
		var found portfolio.SecurityIdentity
		var active bool
		if err := rows.Scan(&found.Figi, &found.Ticker, &found.Name, &active); err != nil {
			return portfolio.SecurityLookup{}, fmt.Errorf("lookup securities scan: %w", err)
		}
		if _, ok := lookup.ByFigi[found.Figi]; !ok {
			lookup.ByFigi[found.Figi] = found
		}
		if _, ok := lookup.ByTicker[found.Ticker]; !ok && active {
			lookup.ByTicker[found.Ticker] = found
		}
	}
	if err := rows.Err(); err != nil {
		return portfolio.SecurityLookup{}, fmt.Errorf("lookup securities: %w", err)
	}
	return lookup, nil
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

		expand, err := portfolio.ParseExpand(c.Query("expand"))
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		top := 0
		if expand {
			top = portfolio.ParseConstituentsTop(c.Query("top"))
		}

		resp, err := securityAnalytics(c.Context(), reader, figi, filter, top)
		if errors.Is(err, portfolio.ErrAnalyticsUnavailable) {
			return WriteProblemWithDetail(c, ErrNotImplemented, portfolio.ErrAnalyticsUnavailable.Error())
		}
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(resp)
	})
}

// securityAnalytics builds the response for figi, with its top holdings when
// it is a fund.
func securityAnalytics(ctx context.Context, reader SecurityAnalyticsReader, figi string, filter AnalyticsFilter, top int) (*openapi.SecurityAnalyticsResponse, error) {
	resp := &openapi.SecurityAnalyticsResponse{CompositeFigi: figi}
	fund, err := portfolio.FundConstituents(ctx, reader, figi, filter.To, top)
	if err != nil {
		return nil, err
	}

	figis := []string{figi}
	if fund != nil {
		resp.HoldingsDate = &openapi_types.Date{Time: fund.HoldingsDate}
		resp.ScoresDate = &openapi_types.Date{Time: fund.ScoresDate}
		resp.Ellipse = fund.Ellipse
		for _, constituent := range fund.Largest {
			figis = append(figis, constituent.Figi)
		}
	}
	byFigi, err := reader.SecurityAnalytics(ctx, figis, filter)
	if err != nil {
		return nil, err
	}

	resp.Series = byFigi[figi]
	if resp.Series == nil {
		resp.Series = []openapi.AnalyticSeries{}
	}
	if fund != nil && top > 0 {
		for i, constituent := range fund.Largest {
			if series := byFigi[constituent.Figi]; series != nil && constituent.Unidentified == nil {
				fund.Largest[i].Series = series
			}
		}
		resp.Constituents = &fund.Largest
	}
	return resp, nil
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
