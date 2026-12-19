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
	"time"

	"github.com/gofiber/fiber/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/eod"
	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

type dailyClosesCall struct {
	figis []string
	from  time.Time
}

type indicatorCall struct {
	series string
	from   time.Time
}

type fakeMarketDataReader struct {
	closes         map[string][]eod.DailyClose
	observations   []api.IndicatorObservation
	err            error
	closesCalls    []dailyClosesCall
	indicatorCalls []indicatorCall
}

func (f *fakeMarketDataReader) DailyCloses(_ context.Context, figis []string, from time.Time) (map[string][]eod.DailyClose, error) {
	f.closesCalls = append(f.closesCalls, dailyClosesCall{figis: figis, from: from})
	return f.closes, f.err
}

func (f *fakeMarketDataReader) IndicatorSeries(_ context.Context, series string, from time.Time) ([]api.IndicatorObservation, error) {
	f.indicatorCalls = append(f.indicatorCalls, indicatorCall{series: series, from: from})
	return f.observations, f.err
}

func marketDate(value string) time.Time {
	parsed, err := time.Parse(time.DateOnly, value)
	Expect(err).NotTo(HaveOccurred())
	return parsed
}

// plainClose is a close without a dividend or split.
func plainClose(date string, price float64) eod.DailyClose {
	return eod.DailyClose{Date: marketDate(date), Close: price, SplitFactor: 1}
}

const (
	stocksFigi  = "STOCKS000001"
	bondsFigi   = "BONDS0000001"
	startupFigi = "STARTUP00001"
)

// testMarketGroups is a two-level tree: stocks opens the sectors group.
var testMarketGroups = []api.MarketGroup{
	{
		ID:             "test-classes",
		Name:           "Test classes",
		Treasury10Year: true,
		Members: []api.MarketMember{
			{ID: "stocks", Name: "Stocks", Ticker: "STK", CompositeFigi: stocksFigi, Opens: "test-sectors"},
			{ID: "bonds", Name: "Bonds", Ticker: "BND", CompositeFigi: bondsFigi},
			{ID: "startup", Name: "Startup", Ticker: "NEW", CompositeFigi: startupFigi},
		},
	},
	{
		ID:   "test-sectors",
		Name: "Test sectors",
		Members: []api.MarketMember{
			{ID: "tech", Name: "Tech", Ticker: "TEK", CompositeFigi: "TECH00000001"},
		},
	},
}

// testMarketCloses covers 2023 through a 2026 year to date ending Tuesday
// 2026-03-10. Nobody has a close in 2024.
func testMarketCloses() map[string][]eod.DailyClose {
	return map[string][]eod.DailyClose{
		// 2023: a 2-for-1 split with a $1 dividend on the same ex-date
		// grows 2 * (50 + 1) / 100 = 1.02, then 51 / 50 = 1.02 to year end.
		stocksFigi: {
			plainClose("2022-12-30", 100),
			{Date: marketDate("2023-06-15"), Close: 50, Dividend: 1, SplitFactor: 2},
			plainClose("2023-12-29", 51),
			plainClose("2025-12-31", 60),
			plainClose("2026-03-10", 66),
		},
		// The last close this year is a day before the group's.
		bondsFigi: {
			plainClose("2022-12-30", 100),
			plainClose("2023-12-29", 110),
			plainClose("2025-12-31", 40),
			plainClose("2026-03-09", 44),
		},
		// Started trading in July 2023.
		startupFigi: {
			plainClose("2023-07-03", 20),
			plainClose("2023-12-29", 25),
			plainClose("2025-12-31", 10),
			plainClose("2026-03-10", 12),
		},
	}
}

func testTreasuryObservations() []api.IndicatorObservation {
	return []api.IndicatorObservation{
		{Date: marketDate("2025-12-30"), Value: 4.14},
		{Date: marketDate("2025-12-31"), Value: 4.18},
		{Date: marketDate("2026-03-06"), Value: 4.80},
		{Date: marketDate("2026-03-09"), Value: 4.84},
	}
}

var _ = Describe("Markets endpoints", func() {
	var (
		reader *fakeMarketDataReader
		now    time.Time
		app    *fiber.App
	)

	// Tuesday 2026-03-10, after pv-data's 21:00 load.
	afterTuesdayLoad := time.Date(2026, time.March, 10, 22, 0, 0, 0, marketcal.NewYork)

	BeforeEach(func() {
		reader = &fakeMarketDataReader{closes: testMarketCloses(), observations: testTreasuryObservations()}
		now = afterTuesdayLoad
		app = fiber.New()
		api.RegisterMarketRoutes(app, api.MarketRoutesConfig{
			Groups: testMarketGroups,
			Reader: reader,
			Now:    func() time.Time { return now },
		})
	})

	get := func(path string) (int, string, string) {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body), resp.Header.Get("Cache-Control")
	}

	groupReturns := func(path string) openapi.MarketGroupReturns {
		status, body, _ := get(path)
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.MarketGroupReturns
		Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}

	periodByLabel := func(returns openapi.MarketGroupReturns, label string) openapi.MarketPeriod {
		for _, period := range returns.Periods {
			if period.Label == label {
				return period
			}
		}
		Fail("no period " + label)
		return openapi.MarketPeriod{}
	}

	returnOf := func(period openapi.MarketPeriod, member string) *float64 {
		for _, memberReturn := range period.Returns {
			if memberReturn.Member == member {
				return memberReturn.TotalReturn
			}
		}
		Fail("no return for " + member)
		return nil
	}

	memberOrder := func(period openapi.MarketPeriod) []string {
		members := make([]string, 0, len(period.Returns))
		for _, memberReturn := range period.Returns {
			members = append(members, memberReturn.Member)
		}
		return members
	}

	Describe("GET /markets/{group}", func() {
		It("compounds a dividend and a split inside a year", func() {
			year := periodByLabel(groupReturns("/markets/test-classes?years=3"), "2023")
			Expect(year.Kind).To(Equal(openapi.MarketPeriodCalendarYear))
			Expect(year.StartDate.String()).To(Equal("2022-12-30"))
			Expect(year.EndDate.String()).To(Equal("2023-12-29"))
			Expect(*returnOf(year, "stocks")).To(BeNumerically("~", 0.0404, 1e-12))
			Expect(*returnOf(year, "bonds")).To(BeNumerically("~", 0.10, 1e-12))
		})

		It("gives null, not a partial return, for the year an ETF started", func() {
			year := periodByLabel(groupReturns("/markets/test-classes?years=3"), "2023")
			Expect(returnOf(year, "startup")).To(BeNil())

			status, body, _ := get("/markets/test-classes?years=3")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(body).To(ContainSubstring(`{"member":"startup","totalReturn":null}`))
		})

		It("gives a year with no closes no end date and every return null", func() {
			returns := groupReturns("/markets/test-classes?years=3")

			emptyYear := periodByLabel(returns, "2024")
			Expect(emptyYear.StartDate.String()).To(Equal("2023-12-29"))
			Expect(emptyYear.EndDate).To(BeNil())
			for _, memberReturn := range emptyYear.Returns {
				Expect(memberReturn.TotalReturn).To(BeNil(), memberReturn.Member)
			}

			// The year after has no prior-year close to start from.
			followingYear := periodByLabel(returns, "2025")
			Expect(followingYear.StartDate).To(BeNil())
			Expect(followingYear.EndDate.String()).To(Equal("2025-12-31"))
			for _, memberReturn := range followingYear.Returns {
				Expect(memberReturn.TotalReturn).To(BeNil(), memberReturn.Member)
			}
		})

		It("ends the year to date on the latest close and reports it as asOf", func() {
			returns := groupReturns("/markets/test-classes?years=3")
			Expect(returns.AsOf.String()).To(Equal("2026-03-10"))

			ytd := returns.Periods[len(returns.Periods)-1]
			Expect(ytd.Label).To(Equal("YTD"))
			Expect(ytd.Kind).To(Equal(openapi.MarketPeriodYearToDate))
			Expect(ytd.StartDate.String()).To(Equal("2025-12-31"))
			Expect(ytd.EndDate.String()).To(Equal("2026-03-10"))
			Expect(*returnOf(ytd, "stocks")).To(BeNumerically("~", 0.10, 1e-12))
			Expect(*returnOf(ytd, "startup")).To(BeNumerically("~", 0.20, 1e-12))
			// Its last close is a day short of the year to date's end.
			Expect(returnOf(ytd, "bonds")).To(BeNil())
		})

		It("ranks each period best first with nulls last", func() {
			returns := groupReturns("/markets/test-classes?years=3")
			Expect(memberOrder(periodByLabel(returns, "2023"))).To(Equal([]string{"bonds", "stocks", "startup"}))
			Expect(memberOrder(periodByLabel(returns, "YTD"))).To(Equal([]string{"startup", "stocks", "bonds"}))
			// All null: display order.
			Expect(memberOrder(periodByLabel(returns, "2024"))).To(Equal([]string{"stocks", "bonds", "startup"}))
		})

		It("lists the members with the group each opens", func() {
			returns := groupReturns("/markets/test-classes")
			Expect(returns.Id).To(Equal("test-classes"))
			Expect(returns.Name).To(Equal("Test classes"))
			Expect(returns.Members).To(HaveLen(3))
			stocks := returns.Members[0]
			Expect(stocks.Id).To(Equal("stocks"))
			Expect(stocks.Ticker).To(Equal("STK"))
			Expect(stocks.CompositeFigi).To(Equal(stocksFigi))
			Expect(stocks.Opens).To(HaveValue(Equal("test-sectors")))
			Expect(returns.Members[1].Opens).To(BeNil())

			_, body, _ := get("/markets/test-classes")
			Expect(body).To(ContainSubstring(`"opens":null`))
		})

		It("returns the last 9 complete years and the year to date by default", func() {
			returns := groupReturns("/markets/test-classes")
			labels := make([]string, 0, len(returns.Periods))
			for _, period := range returns.Periods {
				labels = append(labels, period.Label)
			}
			Expect(labels).To(Equal([]string{
				"2017", "2018", "2019", "2020", "2021", "2022", "2023", "2024", "2025", "YTD",
			}))
		})

		It("reads prices far enough back for the longest history", func() {
			groupReturns("/markets/test-classes?years=2")
			Expect(reader.closesCalls).To(HaveLen(1))
			Expect(reader.closesCalls[0].figis).To(Equal([]string{stocksFigi, bondsFigi, startupFigi}))
			Expect(reader.closesCalls[0].from).To(Equal(marketDate("1995-01-01")))
		})

		DescribeTable("rejects a years value outside 1 to 30",
			func(years string) {
				status, body, _ := get("/markets/test-classes?years=" + years)
				Expect(status).To(Equal(fiber.StatusUnprocessableEntity), body)
			},
			Entry("zero", "0"),
			Entry("above the cap", "31"),
			Entry("not a number", "nine"),
		)

		It("accepts the cap", func() {
			Expect(groupReturns("/markets/test-classes?years=30").Periods).To(HaveLen(31))
		})

		It("answers 404 for an unknown group", func() {
			status, _, _ := get("/markets/no-such-group")
			Expect(status).To(Equal(fiber.StatusNotFound))
		})

		It("answers 501 without a pv-data database", func() {
			app = fiber.New()
			api.RegisterMarketRoutes(app, api.MarketRoutesConfig{
				Groups: testMarketGroups,
				Now:    func() time.Time { return now },
			})
			status, _, _ := get("/markets/test-classes")
			Expect(status).To(Equal(fiber.StatusNotImplemented))
		})

		It("passes a reader error through", func() {
			reader.err = errors.New("database unavailable")
			status, _, _ := get("/markets/test-classes")
			Expect(status).To(Equal(fiber.StatusInternalServerError))
		})

		Describe("the 10-year Treasury yield", func() {
			It("gives the latest value and last year's end as fractions with the change in basis points", func() {
				treasury := groupReturns("/markets/test-classes").Treasury10Year
				Expect(treasury).NotTo(BeNil())
				Expect(treasury.Latest.Date.String()).To(Equal("2026-03-09"))
				Expect(treasury.Latest.Value).To(Equal(0.0484))
				Expect(treasury.PriorYearEnd.Date.String()).To(Equal("2025-12-31"))
				Expect(treasury.PriorYearEnd.Value).To(Equal(0.0418))
				Expect(treasury.ChangeBps).To(Equal(66))

				Expect(reader.indicatorCalls).To(Equal([]indicatorCall{{series: "DGS10", from: marketDate("2025-01-01")}}))
			})

			It("is left out when there is no value before the year", func() {
				reader.observations = testTreasuryObservations()[2:]
				Expect(groupReturns("/markets/test-classes").Treasury10Year).To(BeNil())
				_, body, _ := get("/markets/test-classes")
				Expect(body).NotTo(ContainSubstring("treasury10Year"))
			})

			It("is only read for a group that carries it", func() {
				Expect(groupReturns("/markets/test-sectors").Treasury10Year).To(BeNil())
				Expect(reader.indicatorCalls).To(BeEmpty())
			})
		})

		Describe("caching", func() {
			It("serves the figures until the next trading day's load", func() {
				_, _, cacheControl := get("/markets/test-classes")
				// Wednesday 21:00 is 23 hours away.
				Expect(cacheControl).To(Equal("private, max-age=82800"))

				now = now.Add(22 * time.Hour)
				_, _, cacheControl = get("/markets/test-classes?years=2")
				Expect(cacheControl).To(Equal("private, max-age=3600"))
				Expect(reader.closesCalls).To(HaveLen(1))

				now = now.Add(time.Hour)
				get("/markets/test-classes")
				Expect(reader.closesCalls).To(HaveLen(2))
			})

			It("waits over a weekend for Monday's load", func() {
				now = time.Date(2026, time.March, 13, 21, 30, 0, 0, marketcal.NewYork)
				reader.closes[stocksFigi] = append(reader.closes[stocksFigi], plainClose("2026-03-13", 70))
				_, _, cacheControl := get("/markets/test-classes")
				// Friday 21:30 to Monday 21:00.
				Expect(cacheControl).To(Equal("private, max-age=257400"))
			})

			It("retries soon when the day's closes are late", func() {
				now = time.Date(2026, time.March, 11, 21, 30, 0, 0, marketcal.NewYork)
				_, _, cacheControl := get("/markets/test-classes")
				// Wednesday's closes should be loaded but the latest is Tuesday's.
				Expect(cacheControl).To(Equal("private, max-age=900"))
			})

			It("does not cache an error", func() {
				reader.err = errors.New("database unavailable")
				status, _, _ := get("/markets/test-classes")
				Expect(status).To(Equal(fiber.StatusInternalServerError))

				reader.err = nil
				status, _, _ = get("/markets/test-classes")
				Expect(status).To(Equal(fiber.StatusOK))
			})
		})
	})

	Describe("GET /markets", func() {
		summaries := func() []openapi.MarketGroupSummary {
			status, body, _ := get("/markets")
			Expect(status).To(Equal(fiber.StatusOK), body)
			var decoded []openapi.MarketGroupSummary
			Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
			return decoded
		}

		It("lists the groups in order with the member that opens each", func() {
			groups := summaries()
			Expect(groups).To(HaveLen(2))
			Expect(groups[0].Id).To(Equal("test-classes"))
			Expect(groups[0].OpenedFrom).To(BeNil())
			Expect(groups[1].Id).To(Equal("test-sectors"))
			Expect(groups[1].Name).To(Equal("Test sectors"))
			Expect(groups[1].OpenedFrom).NotTo(BeNil())
			Expect(groups[1].OpenedFrom.Group).To(Equal("test-classes"))
			Expect(groups[1].OpenedFrom.Member).To(Equal("stocks"))
		})

		It("needs no pv-data database", func() {
			app = fiber.New()
			api.RegisterMarketRoutes(app, api.MarketRoutesConfig{Groups: testMarketGroups, Now: time.Now})
			Expect(summaries()).To(HaveLen(2))
		})
	})
})

var _ = Describe("MarketGroups", func() {
	groupsByID := func() map[string]api.MarketGroup {
		byID := make(map[string]api.MarketGroup, len(api.MarketGroups))
		for _, group := range api.MarketGroups {
			byID[group.ID] = group
		}
		return byID
	}

	It("starts with the asset classes, which carry the Treasury yield", func() {
		Expect(api.MarketGroups[0].ID).To(Equal("asset-classes"))
		for _, group := range api.MarketGroups {
			Expect(group.Treasury10Year).To(Equal(group.ID == "asset-classes"), group.ID)
		}
	})

	It("links each asset class to its parts", func() {
		opens := map[string]string{}
		for _, member := range groupsByID()["asset-classes"].Members {
			opens[member.ID] = member.Opens
		}
		Expect(opens).To(Equal(map[string]string{
			"us-stocks":         "us-sectors",
			"developed-markets": "developed-countries",
			"emerging-markets":  "emerging-countries",
			"us-bonds":          "us-bonds",
			"real-estate":       "real-estate",
			"commodities":       "commodities",
			"cash":              "",
		}))
	})

	It("opens every group but the asset classes from exactly one member", func() {
		openedFrom := map[string]int{}
		for _, group := range api.MarketGroups {
			for _, member := range group.Members {
				if member.Opens != "" {
					Expect(groupsByID()).To(HaveKey(member.Opens), member.ID)
					openedFrom[member.Opens]++
				}
			}
		}
		for _, group := range api.MarketGroups {
			if group.ID == "asset-classes" {
				Expect(openedFrom).NotTo(HaveKey(group.ID))
			} else {
				Expect(openedFrom[group.ID]).To(Equal(1), group.ID)
			}
		}
	})

	It("gives every member an id unique within its group and a 12-character FIGI", func() {
		for _, group := range api.MarketGroups {
			seen := map[string]bool{}
			for _, member := range group.Members {
				Expect(seen).NotTo(HaveKey(member.ID), group.ID)
				seen[member.ID] = true
				Expect(member.CompositeFigi).To(HaveLen(12), member.Ticker)
				Expect(member.Name).NotTo(BeEmpty())
				Expect(member.Ticker).NotTo(BeEmpty())
			}
		}
	})
})
