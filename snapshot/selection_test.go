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

package snapshot_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/snapshot"
)

// history replaces the fixture's equity, positions and transactions. Each
// security's FIGI is its ticker, except $CASH which has none.
type history struct {
	dates        []string
	perf         []string
	positions    []string
	transactions []string
}

// addDay records each holding's market value at the close. Portfolio equity is
// their sum.
func (h *history) addDay(date string, marketValues map[string]float64) {
	var equity float64
	for ticker, marketValue := range marketValues {
		equity += marketValue
		figi := ticker
		if ticker == cashID {
			figi = ""
		}
		h.positions = append(h.positions, fmt.Sprintf("('%s','%s','%s',%.17g,1)", date, ticker, figi, marketValue))
	}
	h.perf = append(h.perf, fmt.Sprintf("('%s','PortfolioEquity',%.17g)", date, equity))
	h.dates = append(h.dates, date)
}

// addTransaction records a transaction with its signed cash impact.
func (h *history) addTransaction(date, kind, ticker string, cashImpact float64) {
	h.transactions = append(h.transactions,
		fmt.Sprintf("(1,'%s','%s','%s','%s',1,1,%.17g,0,'')", date, kind, ticker, ticker, cashImpact))
}

func (h *history) open() *snapshot.Reader {
	stmts := []string{
		`DELETE FROM perf_data`,
		`DELETE FROM positions_daily`,
		`DELETE FROM transactions`,
		`UPDATE metadata SET value='` + h.dates[0] + `T00:00:00-05:00' WHERE key='run.start'`,
		`UPDATE metadata SET value='` + h.dates[len(h.dates)-1] + `T23:59:59-05:00' WHERE key='run.end'`,
		`INSERT INTO perf_data VALUES ` + strings.Join(h.perf, ","),
		`INSERT INTO positions_daily VALUES ` + strings.Join(h.positions, ","),
	}
	if len(h.transactions) > 0 {
		stmts = append(stmts, `INSERT INTO transactions VALUES `+strings.Join(h.transactions, ","))
	}
	return openFixture(stmts...)
}

const simulatedWeeks = 312

var simulatedIDs = []string{"AAA", "BBB", "CCC", cashID}

func simulatedPrice(ticker string, week int) float64 {
	w := float64(week)
	switch ticker {
	case "AAA":
		return 100 + 0.3*w + 8*math.Sin(w/7)
	case "BBB":
		return 50 + 0.02*w + 5*math.Sin(w/11)
	default:
		return 80 - 0.05*w + 15*math.Cos(w/5)
	}
}

// openSimulated opens six years of weekly closes, 2018-06-01 to 2024-05-24. AAA
// and BBB are held throughout and rebalanced, BBB pays dividends and fees, and
// CCC is repeatedly bought and then liquidated at its last known price on a day
// with no equity row.
func openSimulated() *snapshot.Reader {
	h := &history{}
	start := time.Date(2018, 6, 1, 0, 0, 0, 0, time.UTC)
	cash := 100000.0
	quantities := map[string]float64{}
	trade := func(date, ticker string, quantity, price float64) {
		kind := "buy"
		if quantity < 0 {
			kind = "sell"
		}
		h.addTransaction(date, kind, ticker, -quantity*price)
		quantities[ticker] += quantity
		cash -= quantity * price
	}
	for week := 0; week <= simulatedWeeks; week++ {
		day := start.AddDate(0, 0, 7*week)
		date := day.Format("2006-01-02")
		if week == 0 {
			trade(date, "AAA", 400, simulatedPrice("AAA", week))
			trade(date, "BBB", 600, simulatedPrice("BBB", week))
		}
		if week%40 == 39 {
			trade(date, "AAA", -20, simulatedPrice("AAA", week))
			trade(date, "BBB", 20, simulatedPrice("BBB", week))
		}
		if week%26 == 13 {
			trade(date, "CCC", 200, simulatedPrice("CCC", week))
		}
		if week%26 == 20 {
			trade(day.AddDate(0, 0, -2).Format("2006-01-02"), "CCC", -200, simulatedPrice("CCC", week-1))
		}
		if week%13 == 6 {
			dividend := 0.4 * quantities["BBB"]
			h.addTransaction(date, "dividend", "BBB", dividend)
			cash += dividend
		}
		if week%52 == 30 {
			h.addTransaction(date, "fee", "BBB", -25)
			cash -= 25
		}
		marketValues := map[string]float64{cashID: cash}
		for ticker, quantity := range quantities {
			if quantity != 0 {
				marketValues[ticker] = quantity * simulatedPrice(ticker, week)
			}
		}
		h.addDay(date, marketValues)
	}
	return h.open()
}

func holdingsImpact(reader *snapshot.Reader, topN int) []openapi.HoldingsImpactPeriod {
	resp, err := reader.HoldingsImpact(context.Background(), "acme", topN)
	Expect(err).NotTo(HaveOccurred())
	return resp.Periods
}

func itemsByTicker(period openapi.HoldingsImpactPeriod) map[string]openapi.HoldingsImpactItem {
	items := map[string]openapi.HoldingsImpactItem{}
	for _, item := range period.Items {
		items[item.Ticker] = item
	}
	return items
}

func indexOfDate(points []openapi.PerformancePoint, date time.Time) int {
	for i, point := range points {
		if point.Date.Equal(date) {
			return i
		}
	}
	Fail("no performance point on " + date.Format("2006-01-02"))
	return -1
}

func contributionBetween(points []openapi.PerformancePoint, start, end int) float64 {
	return (*points[end].SelectedValue - *points[start].SelectedValue) / points[start].PortfolioValue
}

func ownReturnBetween(points []openapi.PerformancePoint, start, end int) float64 {
	growth := 1.0
	for i := start + 1; i <= end; i++ {
		if priorMarketValue := *points[i-1].SelectedMarketValue; priorMarketValue > 0 {
			growth *= 1 + (*points[i].SelectedValue-*points[i-1].SelectedValue)/priorMarketValue
		}
	}
	return growth - 1
}

var _ = Describe("Own return and contribution", func() {
	It("reports both for a two-stock portfolio", func() {
		h := &history{}
		h.addDay("2023-01-10", map[string]float64{"AAPL": 10, "MSFT": 90})
		h.addDay("2024-01-10", map[string]float64{"AAPL": 11.909, "MSFT": 94.5})
		for _, period := range holdingsImpact(h.open(), portfolio.AllHoldings) {
			Expect(period.CumulativeReturn).To(BeNumerically("~", 0.06409, 1e-9))
			items := itemsByTicker(period)
			Expect(items["AAPL"].Contribution).To(BeNumerically("~", 0.01909, 1e-9))
			Expect(items["AAPL"].HoldingReturn).To(BeNumerically("~", 0.1909, 1e-9))
			Expect(items["MSFT"].Contribution).To(BeNumerically("~", 0.045, 1e-9))
			Expect(items["MSFT"].HoldingReturn).To(BeNumerically("~", 0.05, 1e-9))
		}
	})

	It("reports $10 growing to $11.50 as +15% whatever else is held", func() {
		h := &history{}
		h.addDay("2023-01-10", map[string]float64{"QQQ": 10, "OTHER": 990})
		h.addDay("2023-06-12", map[string]float64{"QQQ": 8, "OTHER": 400})
		h.addDay("2024-01-10", map[string]float64{"QQQ": 11.5, "OTHER": 700})
		reader := h.open()
		Expect(ownReturnBetween(performancePoints(reader, "QQQ"), 0, 2)).To(BeNumerically("~", 0.15, 1e-12))
		Expect(itemsByTicker(holdingsImpact(reader, 10)[0])["QQQ"].HoldingReturn).To(BeNumerically("~", 0.15, 1e-9))
	})

	It("reports no own return for a short position, only its contribution", func() {
		h := &history{}
		h.addDay("2024-01-02", map[string]float64{"SHORT": -50, cashID: 150})
		h.addDay("2024-01-03", map[string]float64{"SHORT": -40, cashID: 150})
		short := itemsByTicker(holdingsImpact(h.open(), 10)[0])["SHORT"]
		Expect(short.HoldingReturn).To(BeZero())
		Expect(short.Contribution).To(BeNumerically("~", 0.1, 1e-9))
	})

	It("is not distorted by trades in the security", func() {
		items := itemsByTicker(holdingsImpact(openSimulated(), portfolio.AllHoldings)[0])
		expected := simulatedPrice("AAA", simulatedWeeks)/simulatedPrice("AAA", 0) - 1
		Expect(items["AAA"].HoldingReturn).To(BeNumerically("~", expected, 1e-6))
		// Cash earns nothing here; all trades, dividends and fees are flows.
		Expect(items[cashID].HoldingReturn).To(BeZero())
		Expect(items[cashID].Contribution).To(BeNumerically("~", 0, 1e-9))
	})

	It("gives the same numbers from /performance and /holdings-impact", func() {
		reader := openSimulated()
		periods := holdingsImpact(reader, portfolio.AllHoldings)
		Expect(periods).To(HaveLen(5))
		for _, id := range simulatedIDs {
			points := performancePoints(reader, id)
			for _, period := range periods {
				item, listed := itemsByTicker(period)[id]
				Expect(listed).To(BeTrue(), "%s %s", id, period.Period)
				start := indexOfDate(points, period.StartDate.Time)
				end := indexOfDate(points, period.EndDate.Time)
				Expect(item.Contribution).To(BeNumerically("~", contributionBetween(points, start, end), 1e-6), "%s %s", id, period.Period)
				Expect(item.HoldingReturn).To(BeNumerically("~", ownReturnBetween(points, start, end), 1e-6), "%s %s", id, period.Period)
			}
		}
	})

	It("splits every month and year of portfolio return between two groups", func() {
		reader := openSimulated()
		groupA := performancePoints(reader, "AAA", cashID)
		groupB := performancePoints(reader, "BBB", "CCC")
		for _, layout := range []string{"2006-01", "2006"} {
			start := 0
			for end := range groupA {
				isLast := end == len(groupA)-1
				if !isLast && groupA[end].Date.Format(layout) == groupA[end+1].Date.Format(layout) {
					continue
				}
				portfolioReturn := groupA[end].PortfolioValue/groupA[start].PortfolioValue - 1
				Expect(contributionBetween(groupA, start, end) + contributionBetween(groupB, start, end)).
					To(BeNumerically("~", portfolioReturn, 1e-9))
				start = end
			}
		}
	})

	It("equals the portfolio every day when everything is selected", func() {
		for _, point := range performancePoints(openSimulated(), simulatedIDs...) {
			Expect(*point.SelectedValue).To(BeNumerically("~", point.PortfolioValue, 1e-6))
			Expect(*point.SelectedMarketValue).To(BeNumerically("~", point.PortfolioValue, 1e-6))
		}
	})

	It("stays flat while the selection is not held", func() {
		points := performancePoints(openSimulated(), "CCC")
		var daysNotHeld int
		for i := 1; i < len(points); i++ {
			if *points[i-1].SelectedMarketValue == 0 {
				daysNotHeld++
				Expect(*points[i].SelectedValue).To(BeNumerically("~", *points[i-1].SelectedValue, 1e-9))
			}
		}
		Expect(daysNotHeld).To(BeNumerically(">", 100))
	})
})

var _ = Describe("Reader.HoldingsImpact periods", func() {
	It("starts each period at the prior close", func() {
		starts := map[string]string{}
		for _, period := range holdingsImpact(openSimulated(), 10) {
			starts[string(period.Period)] = period.StartDate.Format("2006-01-02")
			Expect(period.EndDate.Format("2006-01-02")).To(Equal("2024-05-24"))
		}
		Expect(starts).To(Equal(map[string]string{
			"inception": "2018-06-01",
			"5y":        "2019-05-24",
			"3y":        "2021-05-21",
			"1y":        "2023-05-19",
			"ytd":       "2023-12-29",
		}))
	})

	It("includes the first trading day of the year in ytd", func() {
		h := &history{}
		h.addDay("2023-12-28", map[string]float64{"AAA": 50})
		h.addDay("2023-12-29", map[string]float64{"AAA": 100})
		h.addDay("2024-01-02", map[string]float64{"AAA": 110})
		periods := holdingsImpact(h.open(), 10)
		Expect(periods).To(HaveLen(2))
		ytd := periods[1]
		Expect(ytd.Period).To(Equal(openapi.HoldingsImpactPeriodPeriodYtd))
		Expect(ytd.StartDate.Format("2006-01-02")).To(Equal("2023-12-29"))
		Expect(ytd.Items[0].Contribution).To(BeNumerically("~", 0.1, 1e-9))
	})

	It("names every holding with AllHoldings, past the numeric cap", func() {
		first, last := map[string]float64{}, map[string]float64{}
		for i := range 60 {
			ticker := fmt.Sprintf("T%02d", i)
			first[ticker] = 100
			last[ticker] = 100 + float64(i)/7
		}
		h := &history{}
		h.addDay("2024-01-02", first)
		h.addDay("2024-01-03", last)
		reader := h.open()

		for _, period := range holdingsImpact(reader, portfolio.AllHoldings) {
			Expect(period.Items).To(HaveLen(60))
			Expect(period.Rest.Count).To(BeZero())
			sum := period.Rest.Contribution
			for _, item := range period.Items {
				sum += item.Contribution
			}
			Expect(sum).To(BeNumerically("~", period.CumulativeReturn, 1e-9))
		}
		Expect(holdingsImpact(reader, 999)[0].Items).To(HaveLen(50))
	})
})
