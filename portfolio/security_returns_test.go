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

package portfolio_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/eod"
	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/strategy"
	"github.com/penny-vault/pv-api/types"
	"github.com/penny-vault/pvbt/tradecron"
)

type dailyClosesCall struct {
	figis []string
	from  time.Time
}

type fakePriceReader struct {
	closes map[string][]eod.DailyClose
	err    error
	calls  []dailyClosesCall
}

func (f *fakePriceReader) DailyCloses(_ context.Context, figis []string, from time.Time) (map[string][]eod.DailyClose, error) {
	f.calls = append(f.calls, dailyClosesCall{figis: figis, from: from})
	return f.closes, f.err
}

func day(value string) time.Time {
	parsed, err := time.Parse(time.DateOnly, value)
	Expect(err).NotTo(HaveOccurred())
	return parsed
}

func closeOn(date string, price float64) eod.DailyClose {
	return eod.DailyClose{Date: day(date), Close: price, SplitFactor: 1}
}

// flatMonthEnds is a price of 100 on every month-end from January through
// May 2024. March ends on Thursday the 28th because of Good Friday.
func flatMonthEnds() []eod.DailyClose {
	return []eod.DailyClose{
		closeOn("2024-01-31", 100),
		closeOn("2024-02-29", 100),
		closeOn("2024-03-28", 100),
		closeOn("2024-04-30", 100),
		closeOn("2024-05-31", 100),
	}
}

func heldSecurity(figi, ticker, firstHeld, lastHeld string) openapi.PortfolioSecurity {
	return openapi.PortfolioSecurity{
		Id: figi, Figi: &figi, Ticker: ticker,
		FirstHeld: openapi_types.Date{Time: day(firstHeld)},
		LastHeld:  openapi_types.Date{Time: day(lastHeld)},
	}
}

var _ = Describe("GET /portfolios/{slug}/securities/returns", func() {
	const (
		slug         = "demo"
		snapshotPath = "/fake/snap.sqlite"
		sub          = "auth0|owner"
		firstFigi    = "BBG000000001"
		secondFigi   = "BBG000000002"
	)

	var (
		app     *fiber.App
		reader  *fakeSnapshotReader
		prices  *fakePriceReader
		handler *portfolio.Handler
		held    *openapi.PortfolioSecuritiesResponse
	)

	cash := func() openapi.PortfolioSecurity {
		return openapi.PortfolioSecurity{
			Id: "$CASH", Ticker: "$CASH",
			FirstHeld: openapi_types.Date{Time: day("2024-01-17")},
			LastHeld:  openapi_types.Date{Time: day("2024-06-12")},
		}
	}

	BeforeEach(func() {
		tradecron.SetMarketHolidays([]tradecron.MarketHoliday{
			{Date: day("2024-01-01")},
			{Date: day("2024-03-29")},
			{Date: day("2024-05-27")},
		})

		// Runs mid-January to mid-June, so February through May are complete.
		held = &openapi.PortfolioSecuritiesResponse{
			PortfolioSlug: slug,
			AsOf:          openapi_types.Date{Time: day("2024-06-12")},
			Securities: []openapi.PortfolioSecurity{
				cash(),
				heldSecurity(firstFigi, "AAA", "2024-04-02", "2024-04-20"),
				heldSecurity(secondFigi, "BBB", "2024-01-17", "2024-06-12"),
			},
		}
		reader = &fakeSnapshotReader{
			securitiesFn: func(context.Context, string) (*openapi.PortfolioSecuritiesResponse, error) { return held, nil },
		}
		prices = &fakePriceReader{closes: map[string][]eod.DailyClose{
			firstFigi:  flatMonthEnds(),
			secondFigi: flatMonthEnds(),
		}}

		path := snapshotPath
		store := &fakeStore{}
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: slug,
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		opener := &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{snapshotPath: reader}}
		handler = portfolio.NewHandler(store, &fakeStrategyStore{}, opener, nil, nil, nil, strategy.EphemeralOptions{}).
			WithSecurityPrices(prices).
			WithSecurityNames(fakeSecurityNamer{names: map[string]string{firstFigi: "First Fund"}})
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		app.Get("/portfolios/:slug/securities/returns", func(c fiber.Ctx) error { return handler.SecurityReturns(c) })
	})

	get := func(query string) (int, string) {
		resp, err := app.Test(httptest.NewRequest("GET", "/portfolios/"+slug+"/securities/returns"+query, nil))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}

	getReturns := func(query string) openapi.PortfolioSecurityReturnsResponse {
		status, body := get(query)
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.PortfolioSecurityReturnsResponse
		Expect(sonic.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}

	monthsOf := func(security openapi.SecurityMonthlyReturns) []string {
		months := make([]string, 0, len(security.Returns))
		for _, monthly := range security.Returns {
			months = append(months, monthly.Month)
		}
		return months
	}

	tickersOf := func(resp openapi.PortfolioSecurityReturnsResponse) []string {
		tickers := make([]string, 0, len(resp.Securities))
		for _, security := range resp.Securities {
			tickers = append(tickers, security.Ticker)
		}
		return tickers
	}

	It("covers every full month of the portfolio, including months the security was not held", func() {
		resp := getReturns("")
		Expect(resp.PortfolioSlug).To(Equal(slug))
		Expect(resp.Securities[0].Id).To(Equal(firstFigi))
		// AAA was held only in April.
		Expect(monthsOf(resp.Securities[0])).To(Equal([]string{"2024-02", "2024-03", "2024-04", "2024-05"}))
		Expect(monthsOf(resp.Securities[1])).To(Equal(monthsOf(resp.Securities[0])))
	})

	It("leaves out the month in progress", func() {
		prices.closes[firstFigi] = append(prices.closes[firstFigi], closeOn("2024-06-12", 150))
		resp := getReturns("")
		Expect(resp.Securities[0].Returns).To(HaveLen(4))
		Expect(resp.Securities[0].Returns[3].Month).To(Equal("2024-05"))
		Expect(resp.AsOf.String()).To(Equal("2024-05-31"))
	})

	It("includes a month once its last trading day is in the snapshot, and dates asOf at the calendar month-end", func() {
		// June 2024 ends on a Sunday; its last session is Friday the 28th.
		held.AsOf = openapi_types.Date{Time: day("2024-06-28")}
		prices.closes[firstFigi] = append(prices.closes[firstFigi], closeOn("2024-06-28", 110))
		resp := getReturns("")
		Expect(monthsOf(resp.Securities[0])).To(HaveLen(5))
		Expect(resp.Securities[0].Returns[4].Month).To(Equal("2024-06"))
		Expect(resp.Securities[0].Returns[4].TotalReturn).To(BeNumerically("~", 0.10, 1e-12))
		Expect(resp.AsOf.String()).To(Equal("2024-06-30"))
	})

	It("counts the first month as full when the portfolio started on its first trading day", func() {
		held.Securities[0].FirstHeld = openapi_types.Date{Time: day("2024-01-02")}
		prices.closes[firstFigi] = append([]eod.DailyClose{closeOn("2023-12-29", 80)}, prices.closes[firstFigi]...)
		resp := getReturns("")
		Expect(resp.Securities[0].Returns[0].Month).To(Equal("2024-01"))
		Expect(resp.Securities[0].Returns[0].TotalReturn).To(BeNumerically("~", 0.25, 1e-12))
	})

	It("reinvests dividends: a flat price with a dividend has a positive return", func() {
		closes := flatMonthEnds()
		dividendDay := closeOn("2024-02-15", 100)
		dividendDay.Dividend = 2
		prices.closes[firstFigi] = append([]eod.DailyClose{closes[0], dividendDay}, closes[1:]...)
		returns := getReturns("").Securities[0].Returns
		Expect(returns[0].Month).To(Equal("2024-02"))
		Expect(returns[0].TotalReturn).To(BeNumerically("~", 0.02, 1e-12))
		Expect(returns[1].TotalReturn).To(BeZero())
	})

	It("does not report a split as a return", func() {
		splitDay := closeOn("2024-02-15", 50)
		splitDay.SplitFactor = 2
		prices.closes[firstFigi] = []eod.DailyClose{
			closeOn("2024-01-31", 100), splitDay, closeOn("2024-02-29", 50), closeOn("2024-03-28", 55),
		}
		returns := getReturns("").Securities[0].Returns
		Expect(returns).To(HaveLen(2))
		Expect(returns[0].TotalReturn).To(BeNumerically("~", 0, 1e-12))
		Expect(returns[1].TotalReturn).To(BeNumerically("~", 0.10, 1e-12))
	})

	It("starts a security listed partway through at its first full month", func() {
		prices.closes[firstFigi] = []eod.DailyClose{
			closeOn("2024-03-11", 20), closeOn("2024-03-28", 25), closeOn("2024-04-30", 30), closeOn("2024-05-31", 33),
		}
		returns := getReturns("").Securities[0].Returns
		Expect(returns).To(HaveLen(2))
		Expect(returns[0].Month).To(Equal("2024-04"))
		Expect(returns[0].TotalReturn).To(BeNumerically("~", 0.20, 1e-12))
	})

	It("omits the months on both sides of a missing month-end close", func() {
		prices.closes[firstFigi] = []eod.DailyClose{
			closeOn("2024-01-31", 100), closeOn("2024-02-29", 100), closeOn("2024-03-27", 100),
			closeOn("2024-04-30", 100), closeOn("2024-05-31", 100),
		}
		Expect(monthsOf(getReturns("").Securities[0])).To(Equal([]string{"2024-02", "2024-05"}))
	})

	It("returns a security without prices with an empty array", func() {
		delete(prices.closes, secondFigi)
		_, body := get("")
		Expect(body).To(ContainSubstring(`"id":"` + secondFigi + `","name":null,"returns":[]`))
	})

	It("leaves out $CASH without using up a place in top", func() {
		resp := getReturns("?top=1")
		Expect(tickersOf(resp)).To(Equal([]string{"AAA"}))
		Expect(resp.TotalSecurities).To(Equal(2))
		Expect(tickersOf(getReturns("?top=2"))).To(Equal([]string{"AAA", "BBB"}))
	})

	It("lists a security held under two tickers once", func() {
		held.Securities = append(held.Securities, heldSecurity(firstFigi, "OLD", "2024-01-17", "2024-01-20"))
		resp := getReturns("")
		Expect(tickersOf(resp)).To(Equal([]string{"AAA", "BBB"}))
		Expect(resp.TotalSecurities).To(Equal(2))
	})

	DescribeTable("top",
		func(query string, expected int) {
			held.Securities = []openapi.PortfolioSecurity{cash()}
			for index := range 60 {
				held.Securities = append(held.Securities,
					heldSecurity(fmt.Sprintf("BBGMANY%05d", index), fmt.Sprintf("T%02d", index), "2024-01-17", "2024-06-12"))
			}
			resp := getReturns(query)
			Expect(resp.Securities).To(HaveLen(expected))
			Expect(resp.TotalSecurities).To(Equal(60))
		},
		Entry("defaults to 12", "", 12),
		Entry("is used as given", "?top=20", 20),
		Entry("clamps zero", "?top=0", 1),
		Entry("clamps negatives", "?top=-5", 1),
		Entry("clamps above 50", "?top=51", 50),
		Entry("clamps a number too large for an int", "?top=99999999999999999999", 50),
		Entry("defaults when not a number", "?top=many", 12),
	)

	It("reads every security's prices in one call, from the first month's opening close", func() {
		getReturns("")
		Expect(prices.calls).To(Equal([]dailyClosesCall{{figis: []string{firstFigi, secondFigi}, from: day("2024-01-31")}}))
	})

	It("names securities, leaving unknown names null", func() {
		resp := getReturns("")
		Expect(resp.Securities[0].Name).To(HaveValue(Equal("First Fund")))
		Expect(resp.Securities[1].Name).To(BeNil())

		handler.WithSecurityNames(fakeSecurityNamer{err: errors.New("pv-data down")})
		Expect(getReturns("").Securities[0].Name).To(BeNil())
	})

	It("has a null asOf and no returns before the first full month", func() {
		held.AsOf = openapi_types.Date{Time: day("2024-02-10")}
		resp := getReturns("")
		Expect(resp.AsOf).To(BeNil())
		Expect(resp.Securities).To(HaveLen(2))
		Expect(resp.Securities[0].Returns).To(BeEmpty())
	})

	It("answers 404 when there are no daily positions", func() {
		reader.securitiesFn = func(context.Context, string) (*openapi.PortfolioSecuritiesResponse, error) {
			return nil, portfolio.ErrSnapshotNotFound
		}
		status, _ := get("")
		Expect(status).To(Equal(fiber.StatusNotFound))
	})

	It("answers 500 when prices cannot be read", func() {
		prices.err = errors.New("database unavailable")
		status, _ := get("")
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})

	It("answers 501 without a price source", func() {
		handler.WithSecurityPrices(nil)
		status, _ := get("")
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})
})
