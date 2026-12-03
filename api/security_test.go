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

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
)

type fakeSecuritySearcher struct {
	queries []string
	result  []openapi.Security
	err     error
}

func (f *fakeSecuritySearcher) SearchSecurities(_ context.Context, query string) ([]openapi.Security, error) {
	f.queries = append(f.queries, query)
	return f.result, f.err
}

var _ = Describe("GET /security", func() {
	get := func(searcher api.SecuritySearcher, path string) (int, string) {
		app := fiber.New()
		api.RegisterSecurityRoutes(app, searcher)
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Range", "items=0-9")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}

	It("returns the matching securities", func() {
		searcher := &fakeSecuritySearcher{result: []openapi.Security{
			{Ticker: "SPY", Name: "SPDR S&P 500 ETF Trust", CompositeFigi: "BBG000BDTBL9"},
		}}
		status, body := get(searcher, "/security?q=s%26p")
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`[{"ticker":"SPY","name":"SPDR S&P 500 ETF Trust","compositeFigi":"BBG000BDTBL9"}]`))
		Expect(searcher.queries).To(Equal([]string{"s&p"}))
	})

	DescribeTable("returns an empty array without searching when q is empty",
		func(path string) {
			searcher := &fakeSecuritySearcher{}
			status, body := get(searcher, path)
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(body).To(MatchJSON(`[]`))
			Expect(searcher.queries).To(BeEmpty())
		},
		Entry("omitted", "/security"),
		Entry("empty", "/security?q="),
		Entry("blank", "/security?q=%20"),
	)

	It("returns 500 when the search fails", func() {
		status, _ := get(&fakeSecuritySearcher{err: errors.New("boom")}, "/security?q=spy")
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})

	It("returns 501 when no searcher is configured", func() {
		status, _ := get(nil, "/security?q=spy")
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})
})

// Runs against a temporary assets table, so the database is left unchanged.
var _ = Describe("PVDataSecurities smoke", Ordered, func() {
	var securities api.PVDataSecurities

	BeforeAll(func(ctx SpecContext) {
		dbURL := os.Getenv("PVAPI_SMOKE_DB_URL")
		if dbURL == "" {
			Skip("PVAPI_SMOKE_DB_URL not set; skipping security search smoke test")
		}
		config, err := pgxpool.ParseConfig(dbURL)
		Expect(err).NotTo(HaveOccurred())
		// A temporary table is visible only to the connection that created it.
		config.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)

		_, err = pool.Exec(ctx, `CREATE TEMP TABLE assets (ticker text, name text, composite_figi text, active boolean)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO assets VALUES
			('AAA',  'Spy Optics Inc',    'F1', true),
			('SPYG', 'Growth ETF',        'F2', true),
			('SPY',  'S&P 500 ETF Trust', 'F3', true),
			('SPYX', NULL,                'F4', true),
			('SPYD', 'Delisted ETF',      'F5', false),
			('PCT',  '100% Bond Fund',    'F6', true)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO assets
			SELECT 'ZZ' || n, 'Filler', 'Z' || n, true FROM generate_series(1, 20) n`)
		Expect(err).NotTo(HaveOccurred())
		securities = api.PVDataSecurities{Pool: pool}
	})

	search := func(ctx context.Context, query string) []string {
		found, err := securities.SearchSecurities(ctx, query)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).NotTo(BeNil())
		tickers := make([]string, 0, len(found))
		for _, security := range found {
			tickers = append(tickers, security.Ticker)
		}
		return tickers
	}

	It("ranks exact tickers, then ticker prefixes, then names, skipping inactive assets", func(ctx SpecContext) {
		Expect(search(ctx, "spy")).To(Equal([]string{"SPY", "SPYG", "SPYX", "AAA"}))
	})

	It("matches wildcard characters literally", func(ctx SpecContext) {
		Expect(search(ctx, "%")).To(Equal([]string{"PCT"}))
		Expect(search(ctx, "_")).To(BeEmpty())
	})

	It("returns at most 10 securities", func(ctx SpecContext) {
		Expect(search(ctx, "filler")).To(HaveLen(10))
	})
})
