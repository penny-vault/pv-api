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
package api_test

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
)

type fakeAnalyticsReader struct {
	series []openapi.AnalyticSeries
	err    error
	figi   string
	filter api.AnalyticsFilter
}

func (f *fakeAnalyticsReader) SecurityAnalytics(_ context.Context, figi string, filter api.AnalyticsFilter) ([]openapi.AnalyticSeries, error) {
	f.figi, f.filter = figi, filter
	return f.series, f.err
}

func analyticsDate(value string) time.Time {
	parsed, err := time.Parse(time.DateOnly, value)
	Expect(err).NotTo(HaveOccurred())
	return parsed
}

var _ = Describe("GET /security/{compositeFigi}/analytics", func() {
	const path = "/security/BBG000HR9779/analytics"

	get := func(reader api.SecurityAnalyticsReader, path string) (int, string) {
		app := fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		api.RegisterSecurityAnalyticsRoutes(app, reader)
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}

	It("returns the series of the security", func() {
		reader := &fakeAnalyticsReader{series: []openapi.AnalyticSeries{{
			Name:   "style-score",
			Points: []openapi.AnalyticPoint{{Date: fundFeeDate("2024-05-31"), Value: 151.5, Coverage: 0.98}},
		}}}
		status, body := get(reader, path)
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`{"compositeFigi":"BBG000HR9779","series":[
			{"name":"style-score","points":[{"date":"2024-05-31","value":151.5,"coverage":0.98}]}]}`))
		Expect(reader.filter).To(Equal(api.AnalyticsFilter{}))
	})

	It("passes the filters on", func() {
		reader := &fakeAnalyticsReader{series: []openapi.AnalyticSeries{}}
		status, body := get(reader, path+"?series=style-score,%20size-score,&from=2024-01-01&to=2024-12-31")
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`{"compositeFigi":"BBG000HR9779","series":[]}`))
		Expect(reader.figi).To(Equal("BBG000HR9779"))
		Expect(reader.filter.Series).To(Equal([]string{"style-score", "size-score"}))
		Expect(*reader.filter.From).To(Equal(analyticsDate("2024-01-01")))
		Expect(*reader.filter.To).To(Equal(analyticsDate("2024-12-31")))
	})

	DescribeTable("rejects a malformed date with 422",
		func(query, parameter string) {
			status, body := get(&fakeAnalyticsReader{}, path+query)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(body).To(ContainSubstring(parameter + " must be a date"))
		},
		Entry("from", "?from=May", "from"),
		Entry("to", "?to=2024-13-01", "to"),
	)

	It("responds 501 when no reader is configured", func() {
		status, _ := get(nil, path)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})

	It("responds 501 until pv-data publishes its analytics", func() {
		status, body := get(&fakeAnalyticsReader{err: portfolio.ErrAnalyticsUnavailable}, path)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
		Expect(body).To(ContainSubstring("does not publish analytics"))
	})

	It("responds 500 when reading fails", func() {
		status, _ := get(&fakeAnalyticsReader{err: errors.New("boom")}, path)
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})
})

// Runs against temporary assets and analytics tables, so the database is left
// unchanged.
var _ = Describe("PVDataAnalytics smoke", Ordered, func() {
	const (
		stockFigi = "STOCK0000001"
		fundFigi  = "FUND00000001"
		bondFigi  = "BOND00000001"
	)
	var (
		reader api.PVDataAnalytics
		pool   *pgxpool.Pool
	)

	BeforeAll(func(ctx SpecContext) {
		dbURL := os.Getenv("PVAPI_SMOKE_DB_URL")
		if dbURL == "" {
			Skip("PVAPI_SMOKE_DB_URL not set; skipping analytics smoke test")
		}
		config, err := pgxpool.ParseConfig(dbURL)
		Expect(err).NotTo(HaveOccurred())
		// A temporary table is visible only to the connection that created it.
		config.MaxConns = 1
		pool, err = pgxpool.NewWithConfig(context.Background(), config)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)

		_, err = pool.Exec(ctx, `CREATE TEMP TABLE assets (ticker text, composite_figi text, asset_type text, active boolean)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO assets VALUES
			('STK', 'STOCK0000001', 'CS', true), ('OLD', 'STOCK0000001', 'CS', false), ('FND', 'FUND00000001', 'ETF', true)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `CREATE TEMP TABLE analytics (
			ticker text, composite_figi character(12), event_date date, series text,
			value double precision, coverage double precision)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO analytics VALUES
			('STK', 'STOCK0000001', '2024-01-31', 'style-score', 180, 1),
			('STK', 'STOCK0000001', '2024-03-28', 'style-score', 190, 1),
			('STK', 'STOCK0000001', '2024-03-28', 'size-score',  250, 1),
			('STK', 'STOCK0000001', '2024-03-28', 'value-score',  40, 1),
			('FND', 'FUND00000001', '2024-03-28', 'size-score',  150, 0.5)`)
		Expect(err).NotTo(HaveOccurred())
	})

	BeforeEach(func() { reader = api.PVDataAnalytics{Pool: pool} })

	It("reads the latest month-end's scores of the requested securities", func(ctx SpecContext) {
		scores, err := reader.LatestStyleScores(ctx, []string{stockFigi, fundFigi, bondFigi})
		Expect(err).NotTo(HaveOccurred())
		Expect(*scores).To(Equal(portfolio.StyleScores{
			Date: analyticsDate("2024-03-28"),
			Securities: map[string]portfolio.SecurityStyleScores{
				stockFigi: {
					Style:   &portfolio.AnalyticScore{Value: 190, Coverage: 1},
					Size:    &portfolio.AnalyticScore{Value: 250, Coverage: 1},
					IsStock: true,
				},
				fundFigi: {Size: &portfolio.AnalyticScore{Value: 150, Coverage: 0.5}},
			},
		}))
	})

	It("gives the date even when no requested security has a score", func(ctx SpecContext) {
		scores, err := reader.LatestStyleScores(ctx, []string{bondFigi})
		Expect(err).NotTo(HaveOccurred())
		Expect(scores.Date).To(Equal(analyticsDate("2024-03-28")))
		Expect(scores.Securities).To(BeEmpty())
	})

	It("reads one entry per scored month", func(ctx SpecContext) {
		scored, err := reader.MonthlyStyleScores(ctx, []string{fundFigi}, analyticsDate("2024-01-31"), analyticsDate("2024-04-15"))
		Expect(err).NotTo(HaveOccurred())
		// February was never scored; January was, but not for the fund.
		Expect(scored).To(HaveLen(2))
		Expect(scored[0].Date).To(Equal(analyticsDate("2024-01-31")))
		Expect(scored[0].Securities).To(BeEmpty())
		Expect(scored[1].Date).To(Equal(analyticsDate("2024-03-28")))
		Expect(scored[1].Securities).To(HaveKey(fundFigi))
	})

	It("covers the whole first and last months", func(ctx SpecContext) {
		scored, err := reader.MonthlyStyleScores(ctx, []string{stockFigi}, analyticsDate("2024-03-29"), analyticsDate("2024-03-29"))
		Expect(err).NotTo(HaveOccurred())
		Expect(scored).To(HaveLen(1))
	})

	It("reads a security's series, all or filtered", func(ctx SpecContext) {
		all, err := reader.SecurityAnalytics(ctx, stockFigi, api.AnalyticsFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(HaveLen(3))
		Expect(all[1].Name).To(Equal("style-score"))
		Expect(all[1].Points).To(HaveLen(2))
		Expect(all[1].Points[0].Date.String()).To(Equal("2024-01-31"))

		from, to := analyticsDate("2024-02-01"), analyticsDate("2024-03-28")
		filtered, err := reader.SecurityAnalytics(ctx, stockFigi, api.AnalyticsFilter{Series: []string{"style-score"}, From: &from, To: &to})
		Expect(err).NotTo(HaveOccurred())
		Expect(filtered).To(HaveLen(1))
		Expect(filtered[0].Points).To(Equal([]openapi.AnalyticPoint{{Date: fundFeeDate("2024-03-28"), Value: 190, Coverage: 1}}))
	})

	It("returns an empty list for a security without analytics", func(ctx SpecContext) {
		none, err := reader.SecurityAnalytics(ctx, bondFigi, api.AnalyticsFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(none).To(Equal([]openapi.AnalyticSeries{}))
	})

	It("reports an unpublished view as unavailable", func(ctx SpecContext) {
		_, err := pool.Exec(ctx, `ALTER TABLE analytics RENAME TO unpublished`)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			_, err := pool.Exec(ctx, `ALTER TABLE unpublished RENAME TO analytics`)
			Expect(err).NotTo(HaveOccurred())
		})
		_, err = reader.LatestStyleScores(ctx, []string{stockFigi})
		Expect(err).To(MatchError(portfolio.ErrAnalyticsUnavailable))
		_, err = reader.SecurityAnalytics(ctx, stockFigi, api.AnalyticsFilter{})
		Expect(err).To(MatchError(portfolio.ErrAnalyticsUnavailable))
	})
})
