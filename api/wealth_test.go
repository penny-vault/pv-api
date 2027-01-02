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
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
)

type fakeWealthReader struct {
	rows  []api.WealthRow
	err   error
	calls int
}

func (f *fakeWealthReader) WealthRows(context.Context) ([]api.WealthRow, error) {
	f.calls++
	return f.rows, f.err
}

// wealthRows are one group's rows in one survey. Real values are double the
// survey-year ones.
func wealthRows(year int, groupType, name string, netWorthByPercentile ...[2]int64) []api.WealthRow {
	rows := make([]api.WealthRow, 0, len(netWorthByPercentile))
	for _, point := range netWorthByPercentile {
		rows = append(rows, api.WealthRow{
			SurveyYear: year, DollarYear: 2025, GroupType: groupType, GroupName: name,
			Families: 500, Households: 20_000_000, MeanNetWorth: 900, RealMeanNetWorth: 1800,
			Percentile: int(point[0]), NetWorth: point[1], RealNetWorth: 2 * point[1],
		})
	}
	return rows
}

func testWealthRows() []api.WealthRow {
	var rows []api.WealthRow
	rows = append(rows, wealthRows(2022, "age", "35-44", [2]int64{25, 10}, [2]int64{50, 100})...)
	rows = append(rows, wealthRows(2022, "all", "all", [2]int64{10, -5}, [2]int64{50, 200})...)
	rows = append(rows, wealthRows(2025, "age", "35-44", [2]int64{5, -50}, [2]int64{25, 0}, [2]int64{26, 0}, [2]int64{50, 150}, [2]int64{90, 1000})...)
	rows = append(rows, wealthRows(2025, "age", "unheard of", [2]int64{50, 1})...)
	rows = append(rows, wealthRows(2025, "all", "all", [2]int64{10, -10}, [2]int64{50, 300})...)
	rows = append(rows, wealthRows(2025, "occupation", "technical, sales or services", [2]int64{50, 120})...)
	return rows
}

var _ = Describe("Wealth endpoints", func() {
	var (
		reader *fakeWealthReader
		now    time.Time
		app    *fiber.App
	)

	BeforeEach(func() {
		reader = &fakeWealthReader{rows: testWealthRows()}
		now = time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC)
		app = fiber.New()
		api.RegisterWealthRoutes(app, reader, func() time.Time { return now })
	})

	send := func(method, target, body string, into any) int {
		GinkgoHelper()
		response, err := app.Test(httptest.NewRequest(method, target, strings.NewReader(body)))
		Expect(err).NotTo(HaveOccurred())
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		if into != nil {
			Expect(json.Unmarshal(raw, into)).To(Succeed(), string(raw))
		}
		return response.StatusCode
	}

	Describe("GET /wealth/percentiles", func() {
		It("returns the latest survey's groups in display order", func() {
			var got openapi.WealthPercentiles
			Expect(send("GET", "/wealth/percentiles", "", &got)).To(Equal(200))
			Expect(*got.SurveyYear).To(Equal(2025))
			Expect(*got.DollarYear).To(Equal(2025))
			Expect(got.SurveyYears).To(Equal([]int{2022, 2025}))
			Expect(got.Groups).To(HaveLen(3))
			Expect(got.Groups[0]).To(Equal(openapi.WealthGroupPercentiles{
				Id: openapi.WealthGroupAll, Type: openapi.WealthGroupTypeAll, Name: "All households",
				Families: 500, Households: 20_000_000, MeanNetWorth: 900, RealMeanNetWorth: 1800,
				Percentiles: []openapi.WealthPercentile{
					{Percentile: 10, NetWorth: -10, RealNetWorth: -20},
					{Percentile: 50, NetWorth: 300, RealNetWorth: 600},
				},
			}))
			Expect(got.Groups[1].Id).To(Equal(openapi.WealthGroupAge35To44))
			Expect(got.Groups[2].Id).To(Equal(openapi.WealthGroupOccupationTechnicalSalesServices))
		})

		It("returns an earlier survey", func() {
			var got openapi.WealthPercentiles
			Expect(send("GET", "/wealth/percentiles?surveyYear=2022", "", &got)).To(Equal(200))
			Expect(*got.SurveyYear).To(Equal(2022))
			Expect(got.Groups).To(HaveLen(2))
			Expect(got.Groups[0].Percentiles[1].NetWorth).To(Equal(int64(200)))
		})

		It("rejects a year without a survey and a malformed year", func() {
			Expect(send("GET", "/wealth/percentiles?surveyYear=2023", "", nil)).To(Equal(404))
			Expect(send("GET", "/wealth/percentiles?surveyYear=latest", "", nil)).To(Equal(422))
		})
	})

	Describe("GET /wealth/history", func() {
		It("returns all households by default, oldest survey first", func() {
			var got openapi.WealthHistory
			Expect(send("GET", "/wealth/history", "", &got)).To(Equal(200))
			Expect(got.Group.Id).To(Equal(openapi.WealthGroupAll))
			Expect(got.Surveys).To(HaveLen(2))
			Expect(got.Surveys[0].SurveyYear).To(Equal(2022))
			Expect(got.Surveys[1].SurveyYear).To(Equal(2025))
			Expect(got.Surveys[1].Percentiles).To(HaveLen(2))
		})

		It("returns only the requested percentiles and leaves the cached ones alone", func() {
			var got openapi.WealthHistory
			Expect(send("GET", "/wealth/history?group=age-35-44&percentiles=90,5", "", &got)).To(Equal(200))
			Expect(got.Surveys[0].Percentiles).To(BeEmpty())
			Expect(got.Surveys[1].Percentiles).To(Equal([]openapi.WealthPercentile{
				{Percentile: 5, NetWorth: -50, RealNetWorth: -100},
				{Percentile: 90, NetWorth: 1000, RealNetWorth: 2000},
			}))

			var full openapi.WealthPercentiles
			Expect(send("GET", "/wealth/percentiles", "", &full)).To(Equal(200))
			Expect(full.Groups[1].Percentiles).To(HaveLen(5))
		})

		It("rejects an unknown group and bad percentiles", func() {
			Expect(send("GET", "/wealth/history?group=age-36", "", nil)).To(Equal(404))
			for _, percentiles := range []string{"0", "100", "50,", "median"} {
				Expect(send("GET", "/wealth/history?percentiles="+percentiles, "", nil)).To(Equal(422), percentiles)
			}
		})
	})

	Describe("POST /wealth/rank", func() {
		rank := func(body string) openapi.WealthRank {
			GinkgoHelper()
			var got openapi.WealthRank
			Expect(send("POST", "/wealth/rank", body, &got)).To(Equal(200))
			return got
		}

		It("ranks within an age range", func() {
			got := rank(`{"netWorth": 150.5, "group": "age-35-44"}`)
			Expect(got.Group.Id).To(Equal(openapi.WealthGroupAge35To44))
			Expect(*got.SurveyYear).To(Equal(2025))
			Expect(*got.Percentile).To(Equal(50))
			Expect(*got.Next).To(Equal(openapi.WealthPercentile{Percentile: 90, NetWorth: 1000, RealNetWorth: 2000}))
		})

		It("ranks within a profession", func() {
			got := rank(`{"netWorth": 120, "group": "occupation-technical-sales-services"}`)
			Expect(*got.Percentile).To(Equal(50))
			Expect(got.Next).To(BeNil())
		})

		It("ranks among all households by default", func() {
			got := rank(`{"netWorth": 299}`)
			Expect(got.Group.Id).To(Equal(openapi.WealthGroupAll))
			Expect(*got.Percentile).To(Equal(10))
			Expect(got.Next.Percentile).To(Equal(50))
		})

		It("gives the highest of several percentiles with the same net worth", func() {
			Expect(*rank(`{"netWorth": 0, "group": "age-35-44"}`).Percentile).To(Equal(26))
		})

		It("gives no percentile below the lowest one", func() {
			got := rank(`{"netWorth": -51, "group": "age-35-44"}`)
			Expect(got.Percentile).To(BeNil())
			Expect(got.Next.Percentile).To(Equal(5))
		})

		DescribeTable("rejects a bad body",
			func(body string) { Expect(send("POST", "/wealth/rank", body, nil)).To(Equal(422)) },
			Entry("empty", ``),
			Entry("no net worth", `{"group": "all"}`),
			Entry("net worth is not a number", `{"netWorth": "100"}`),
			Entry("unknown group", `{"netWorth": 100, "group": "age-36"}`),
		)
	})

	It("loads once for all endpoints until the daily refresh", func() {
		response, err := app.Test(httptest.NewRequest("GET", "/wealth/history", nil))
		Expect(err).NotTo(HaveOccurred())
		defer response.Body.Close()
		// 15:00 UTC is 11:00 in New York; the refresh is at 21:00.
		Expect(response.Header.Get("Cache-Control")).To(Equal("private, max-age=36000"))
		send("GET", "/wealth/percentiles", "", nil)
		send("POST", "/wealth/rank", `{"netWorth": 1}`, nil)
		Expect(reader.calls).To(Equal(1))

		now = now.Add(10 * time.Hour)
		send("GET", "/wealth/history", "", nil)
		Expect(reader.calls).To(Equal(2))
	})

	It("returns nulls and empty lists when there are no surveys", func() {
		reader.rows = nil
		var percentiles, history, rank map[string]any
		Expect(send("GET", "/wealth/percentiles", "", &percentiles)).To(Equal(200))
		Expect(percentiles).To(Equal(map[string]any{
			"surveyYear": nil, "dollarYear": nil, "surveyYears": []any{}, "groups": []any{},
		}))
		Expect(send("GET", "/wealth/history", "", &history)).To(Equal(200))
		Expect(history).To(And(HaveKeyWithValue("dollarYear", BeNil()), HaveKeyWithValue("surveys", BeEmpty())))
		Expect(send("POST", "/wealth/rank", `{"netWorth": 1}`, &rank)).To(Equal(200))
		Expect(rank).To(And(
			HaveKeyWithValue("surveyYear", BeNil()), HaveKeyWithValue("percentile", BeNil()), HaveKeyWithValue("next", BeNil())))
	})

	It("responds 500 when the load fails and 501 without a database", func() {
		reader.err = errors.New("boom")
		Expect(send("GET", "/wealth/percentiles", "", nil)).To(Equal(500))
		Expect(send("GET", "/wealth/history", "", nil)).To(Equal(500))
		Expect(send("POST", "/wealth/rank", `{"netWorth": 1}`, nil)).To(Equal(500))

		app = fiber.New()
		api.RegisterWealthRoutes(app, nil, time.Now)
		Expect(send("GET", "/wealth/percentiles", "", nil)).To(Equal(501))
		Expect(send("GET", "/wealth/history", "", nil)).To(Equal(501))
		Expect(send("POST", "/wealth/rank", `{"netWorth": 1}`, nil)).To(Equal(501))
	})
})

// Runs against a temporary wealth_percentiles table, so the database is left
// unchanged.
var _ = Describe("PVDataWealth smoke", func() {
	It("reads every column in order", func(ctx SpecContext) {
		dbURL := os.Getenv("PVAPI_SMOKE_DB_URL")
		if dbURL == "" {
			Skip("PVAPI_SMOKE_DB_URL not set; skipping wealth smoke test")
		}
		config, err := pgxpool.ParseConfig(dbURL)
		Expect(err).NotTo(HaveOccurred())
		// A temporary table is visible only to the connection that created it.
		config.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		_, err = pool.Exec(ctx, `CREATE TEMP TABLE wealth_percentiles (
			survey_year integer, group_type text, group_name text, percentile integer,
			net_worth bigint, real_net_worth bigint, mean_net_worth bigint, real_mean_net_worth bigint,
			dollar_year integer, families integer, households bigint)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO wealth_percentiles VALUES
			(2025, 'all', 'all', 50, 1, 2, 3, 4, 2025, 5, 6), (2022, 'all', 'all', 50, 7, 8, 9, 10, 2025, 11, 12)`)
		Expect(err).NotTo(HaveOccurred())

		rows, err := api.PVDataWealth{Pool: pool}.WealthRows(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]api.WealthRow{
			{SurveyYear: 2022, DollarYear: 2025, GroupType: "all", GroupName: "all", Families: 11, Households: 12,
				MeanNetWorth: 9, RealMeanNetWorth: 10, Percentile: 50, NetWorth: 7, RealNetWorth: 8},
			{SurveyYear: 2025, DollarYear: 2025, GroupType: "all", GroupName: "all", Families: 5, Households: 6,
				MeanNetWorth: 3, RealMeanNetWorth: 4, Percentile: 50, NetWorth: 1, RealNetWorth: 2},
		}))
	})
})
