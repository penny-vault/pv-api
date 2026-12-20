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
	"strings"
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
	portfolio.StyleScoreReader
	series  map[string][]openapi.AnalyticSeries
	err     error
	figis   []string
	filter  api.AnalyticsFilter
	scores  *portfolio.StyleScores
	asOf    *time.Time
	reports map[string]portfolio.FundReport
	known   portfolio.SecurityLookup
	asked   []string
}

func (f *fakeAnalyticsReader) SecurityAnalytics(_ context.Context, figis []string, filter api.AnalyticsFilter) (map[string][]openapi.AnalyticSeries, error) {
	f.figis, f.filter = figis, filter
	return f.series, f.err
}

func (f *fakeAnalyticsReader) LatestStyleScores(_ context.Context, _ []string, asOf *time.Time) (*portfolio.StyleScores, error) {
	if f.asOf == nil {
		f.asOf = asOf
	}
	return f.scores, f.err
}

func (f *fakeAnalyticsReader) FundReports(_ context.Context, figis []string, _ time.Time) (map[string]portfolio.FundReport, error) {
	found := map[string]portfolio.FundReport{}
	for _, figi := range figis {
		if report, ok := f.reports[figi]; ok {
			found[figi] = report
		}
	}
	return found, nil
}

func (f *fakeAnalyticsReader) LookupSecurities(_ context.Context, _, tickers []string) (portfolio.SecurityLookup, error) {
	if f.asked == nil {
		f.asked = tickers
	}
	return f.known, nil
}

func stockScores(style, size float64) portfolio.SecurityStyleScores {
	return portfolio.SecurityStyleScores{
		Style:   &portfolio.AnalyticScore{Value: style, Coverage: 1},
		Size:    &portfolio.AnalyticScore{Value: size, Coverage: 1},
		IsStock: true,
	}
}

// fundReader knows a fund, BBG000HR9779, that holds three stocks.
func fundReader() *fakeAnalyticsReader {
	return &fakeAnalyticsReader{
		scores: &portfolio.StyleScores{Date: analyticsDate("2024-05-31"), Securities: map[string]portfolio.SecurityStyleScores{
			"BBG000HR9779": stockScores(150, 200),
			"STOCKA":       stockScores(100, 150), "STOCKB": stockScores(200, 150), "STOCKC": stockScores(150, 300),
		}},
		reports: map[string]portfolio.FundReport{"BBG000HR9779": {Date: analyticsDate("2024-03-31"), Holdings: []portfolio.FundHolding{
			{Ticker: "A", Figi: "STOCKA", Weight: 0.3}, {Ticker: "B", Figi: "STOCKB", Weight: 0.3}, {Ticker: "OLD", Figi: "STOCKC", Weight: 0.4},
		}}},
		known: portfolio.SecurityLookup{
			ByFigi:   map[string]portfolio.SecurityIdentity{"STOCKC": {Figi: "STOCKC", Ticker: "C", Name: "C Corp"}},
			ByTicker: map[string]portfolio.SecurityIdentity{"FND": {Figi: "BBG000HR9779", Ticker: "FND"}},
		},
		series: map[string][]openapi.AnalyticSeries{
			"STOCKC": {{Name: "style-score", Points: []openapi.AnalyticPoint{{Date: fundFeeDate("2024-05-31"), Value: 150, Coverage: 1}}}},
		},
	}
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
		reader := &fakeAnalyticsReader{series: map[string][]openapi.AnalyticSeries{"BBG000HR9779": {{
			Name:   "style-score",
			Points: []openapi.AnalyticPoint{{Date: fundFeeDate("2024-05-31"), Value: 151.5, Coverage: 0.98}},
		}}}}
		status, body := get(reader, path)
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`{"compositeFigi":"BBG000HR9779","series":[
			{"name":"style-score","points":[{"date":"2024-05-31","value":151.5,"coverage":0.98}]}]}`))
		Expect(reader.filter).To(Equal(api.AnalyticsFilter{}))
	})

	It("passes the filters on", func() {
		reader := &fakeAnalyticsReader{}
		status, body := get(reader, path+"?series=style-score,%20size-score,&from=2024-01-01&to=2024-12-31")
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`{"compositeFigi":"BBG000HR9779","series":[]}`))
		Expect(reader.figis).To(Equal([]string{"BBG000HR9779"}))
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

	It("returns a fund's ellipse without its holdings", func() {
		reader := fundReader()
		status, body := get(reader, path+"?to=2024-06-15")
		Expect(status).To(Equal(fiber.StatusOK))
		var resp openapi.SecurityAnalyticsResponse
		Expect(sonic.UnmarshalString(body, &resp)).To(Succeed())
		Expect(resp.Ellipse.CenterSize).To(Equal(200.0))
		Expect(resp.HoldingsDate.String()).To(Equal("2024-03-31"))
		Expect(resp.ScoresDate.String()).To(Equal("2024-05-31"))
		Expect(resp.Constituents).To(BeNil())
		Expect(*reader.asOf).To(Equal(analyticsDate("2024-06-15")))
	})

	It("lists a fund's largest holdings with their history", func() {
		reader := fundReader()
		status, body := get(reader, path+"?expand=true&top=2")
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(reader.figis).To(Equal([]string{"BBG000HR9779", "STOCKC", "STOCKA"}))
		var resp openapi.SecurityAnalyticsResponse
		Expect(sonic.UnmarshalString(body, &resp)).To(Succeed())
		Expect(*resp.Constituents).To(HaveLen(2))
		first, second := (*resp.Constituents)[0], (*resp.Constituents)[1]
		Expect(first.Ticker).To(Equal("C"))
		Expect(*first.Name).To(Equal("C Corp"))
		Expect(first.Weight).To(Equal(0.4))
		Expect(first.Series).To(HaveLen(1))
		Expect(second.Ticker).To(Equal("A"))
		Expect(second.Series).To(BeEmpty())
		Expect(body).To(ContainSubstring(`"series":[]`))
	})

	It("has nothing more for a stock", func() {
		reader := fundReader()
		reader.reports = nil
		_, body := get(reader, path+"?expand=true")
		Expect(body).To(MatchJSON(`{"compositeFigi":"BBG000HR9779","series":[]}`))
	})

	It("rejects an expand that is not a boolean", func() {
		status, _ := get(fundReader(), path+"?expand=perhaps")
		Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
	})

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

var _ = Describe("POST /style", func() {
	post := func(reader portfolio.StyleScoreReader, body string) (int, string) {
		app := fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		api.RegisterStyleRoutes(app, reader)
		resp, err := app.Test(httptest.NewRequest("POST", "/style", strings.NewReader(body)))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(answer)
	}
	score := func(reader portfolio.StyleScoreReader, body string) openapi.StyleResponse {
		status, answer := post(reader, body)
		Expect(status).To(Equal(fiber.StatusOK), answer)
		var resp openapi.StyleResponse
		Expect(sonic.UnmarshalString(answer, &resp)).To(Succeed())
		return resp
	}

	It("scores securities by ticker or FIGI, with weights in any unit", func() {
		reader := fundReader()
		resp := score(reader, `{"securities":[{"ticker":" fnd ","weight":30},{"compositeFigi":"STOCKC","weight":50},
			{"ticker":"$CASH","weight":10},{"ticker":"NOPE","weight":10}]}`)
		Expect(reader.asked).To(Equal([]string{"FND", "NOPE"}))
		Expect(resp.ScoresDate.String()).To(Equal("2024-05-31"))
		Expect(*resp.Centroid.SizeScore).To(BeNumerically("~", (30*200+50*300)/80.0, 1e-9))
		Expect(resp.Ellipse).NotTo(BeNil())
		Expect(resp.Securities).To(HaveLen(4))
		Expect(resp.Securities[0].Ticker).To(Equal("C"))
		Expect(resp.Securities[0].Weight).To(BeNumerically("~", 0.5, 1e-9))
		Expect(resp.Securities[1].Ticker).To(Equal("FND"))
		Expect(resp.Securities[3].Ticker).To(Equal("NOPE"))
		Expect(resp.Securities[3].Figi).To(BeNil())
	})

	It("breaks funds out and limits the list", func() {
		resp := score(fundReader(), `{"securities":[{"ticker":"FND","weight":1}],"expand":true,"top":2}`)
		Expect(resp.Securities).To(HaveLen(2))
		Expect(resp.Securities[0].Ticker).To(Equal("C"))
		Expect(*resp.Securities[0].HeldThrough).To(HaveLen(1))
	})

	DescribeTable("rejects a bad request with 422",
		func(body, detail string) {
			status, answer := post(fundReader(), body)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(answer).To(ContainSubstring(detail))
		},
		Entry("not JSON", `{`, "not valid JSON"),
		Entry("no securities", `{"securities":[]}`, "at least one"),
		Entry("too many", `{"securities":[`+strings.Repeat(`{"ticker":"A","weight":1},`, 100)+`{"ticker":"A","weight":1}]}`, "at most 100"),
		Entry("unnamed", `{"securities":[{"weight":1}]}`, "compositeFigi or a ticker"),
		Entry("no weight", `{"securities":[{"ticker":"A","weight":0}]}`, "more than 0"),
	)

	It("responds 501 without a reader or published analytics", func() {
		body := `{"securities":[{"ticker":"FND","weight":1}]}`
		status, _ := post(nil, body)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
		reader := fundReader()
		reader.err = portfolio.ErrAnalyticsUnavailable
		status, _ = post(reader, body)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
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

		_, err = pool.Exec(ctx, `CREATE TEMP TABLE assets (
			ticker text, composite_figi text, asset_type text, active boolean, name text, last_updated timestamp)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO assets VALUES
			('STK', 'STOCK0000001', 'CS', true, 'Stock', '2024-01-01'), ('OLD', 'STOCK0000001', 'CS', false, 'Stock', '2024-02-01'),
			('FND', 'FUND00000001', 'ETF', true, NULL, NULL), ('GONE', 'FUND00000002', 'ETF', false, NULL, NULL)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `CREATE TEMP TABLE indices_snapshot (index_ticker text, snapshot_date date, constituents jsonb)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO indices_snapshot VALUES
			('FND', '2023-12-31', '[]'), ('FND', '2024-04-30', '[]'), ('GONE', '2024-02-29', '[]'), ('STK', '2024-02-29', '[]'),
			('FND', '2024-02-29', '[{"ticker": "STK", "weight": 0.6, "composite_figi": "STOCK0000001"}]')`)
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
		scores, err := reader.LatestStyleScores(ctx, []string{stockFigi, fundFigi, bondFigi}, nil)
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
		scores, err := reader.LatestStyleScores(ctx, []string{bondFigi}, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(scores.Date).To(Equal(analyticsDate("2024-03-28")))
		Expect(scores.Securities).To(BeEmpty())
	})

	It("reads the latest month-end on or before a date", func(ctx SpecContext) {
		asOf := analyticsDate("2024-03-27")
		scores, err := reader.LatestStyleScores(ctx, []string{stockFigi}, &asOf)
		Expect(err).NotTo(HaveOccurred())
		Expect(scores.Date).To(Equal(analyticsDate("2024-01-31")))
		Expect(scores.Securities[stockFigi].Style.Value).To(Equal(180.0))
	})

	It("reads each active fund's latest report that is recent enough", func(ctx SpecContext) {
		figis := []string{stockFigi, fundFigi, "FUND00000002"}
		reports, err := reader.FundReports(ctx, figis, analyticsDate("2024-03-28"))
		Expect(err).NotTo(HaveOccurred())
		Expect(reports).To(Equal(map[string]portfolio.FundReport{fundFigi: {
			Date:     analyticsDate("2024-02-29"),
			Holdings: []portfolio.FundHolding{{Ticker: "STK", Figi: stockFigi, Weight: 0.6}},
		}}))

		tooOld, err := reader.FundReports(ctx, figis, analyticsDate("2025-06-30"))
		Expect(err).NotTo(HaveOccurred())
		Expect(tooOld).To(BeEmpty())
	})

	It("looks securities up by FIGI and by active ticker", func(ctx SpecContext) {
		lookup, err := reader.LookupSecurities(ctx, []string{stockFigi}, []string{"FND", "OLD", "GONE"})
		Expect(err).NotTo(HaveOccurred())
		Expect(lookup.ByFigi[stockFigi]).To(Equal(portfolio.SecurityIdentity{Figi: stockFigi, Ticker: "STK", Name: "Stock"}))
		Expect(lookup.ByTicker["FND"].Figi).To(Equal(fundFigi))
		Expect(lookup.ByTicker).NotTo(HaveKey("OLD"))
		Expect(lookup.ByTicker).NotTo(HaveKey("GONE"))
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
		both, err := reader.SecurityAnalytics(ctx, []string{stockFigi, fundFigi}, api.AnalyticsFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(both[fundFigi]).To(HaveLen(1))
		all := both[stockFigi]
		Expect(all).To(HaveLen(3))
		Expect(all[1].Name).To(Equal("style-score"))
		Expect(all[1].Points).To(HaveLen(2))
		Expect(all[1].Points[0].Date.String()).To(Equal("2024-01-31"))

		from, to := analyticsDate("2024-02-01"), analyticsDate("2024-03-28")
		byFigi, err := reader.SecurityAnalytics(ctx, []string{stockFigi}, api.AnalyticsFilter{Series: []string{"style-score"}, From: &from, To: &to})
		Expect(err).NotTo(HaveOccurred())
		filtered := byFigi[stockFigi]
		Expect(filtered).To(HaveLen(1))
		Expect(filtered[0].Points).To(Equal([]openapi.AnalyticPoint{{Date: fundFeeDate("2024-03-28"), Value: 190, Coverage: 1}}))
	})

	It("has no entry for a security without analytics", func(ctx SpecContext) {
		none, err := reader.SecurityAnalytics(ctx, []string{bondFigi}, api.AnalyticsFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(none).To(BeEmpty())
	})

	It("reports an unpublished view as unavailable", func(ctx SpecContext) {
		_, err := pool.Exec(ctx, `ALTER TABLE analytics RENAME TO unpublished`)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			_, err := pool.Exec(ctx, `ALTER TABLE unpublished RENAME TO analytics`)
			Expect(err).NotTo(HaveOccurred())
		})
		_, err = reader.LatestStyleScores(ctx, []string{stockFigi}, nil)
		Expect(err).To(MatchError(portfolio.ErrAnalyticsUnavailable))
		_, err = reader.SecurityAnalytics(ctx, []string{stockFigi}, api.AnalyticsFilter{})
		Expect(err).To(MatchError(portfolio.ErrAnalyticsUnavailable))
	})
})
