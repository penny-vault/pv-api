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
	"errors"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/snapshot"
)

const (
	vtiFIGI   = "BBG000BDTBL9"
	cashID    = "$CASH"
	otherFIGI = "BBGOTHER0001"
)

// openFixture builds the standard snapshot fixture, applies stmts to it, and
// opens a reader on the result.
func openFixture(stmts ...string) *snapshot.Reader {
	path := filepath.Join(GinkgoT().TempDir(), "f.sqlite")
	Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
	if len(stmts) > 0 {
		Expect(execAll(path, stmts)).To(Succeed())
	}
	reader, err := snapshot.Open(path)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = reader.Close() })
	return reader
}

func performanceValues(reader *snapshot.Reader, securities []string) []float64 {
	perf, err := reader.Performance(context.Background(), "acme", nil, nil, securities)
	Expect(err).NotTo(HaveOccurred())
	values := make([]float64, len(perf.Points))
	for i, point := range perf.Points {
		values[i] = point.PortfolioValue
	}
	return values
}

// dailyReturns converts an equity series to per-day returns; entry 0 is 0.
func dailyReturns(values []float64) []float64 {
	returns := make([]float64, len(values))
	for i := 1; i < len(values); i++ {
		returns[i] = values[i]/values[i-1] - 1
	}
	return returns
}

func findSecurity(resp *openapi.PortfolioSecuritiesResponse, id string) *openapi.PortfolioSecurity {
	for i := range resp.Securities {
		if resp.Securities[i].Id == id {
			return &resp.Securities[i]
		}
	}
	return nil
}

var _ = Describe("Reader.Securities", func() {
	It("lists VTI and $CASH with holding statistics in server order", func() {
		reader := openFixture()
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.PortfolioSlug).To(Equal("acme"))
		Expect(resp.AsOf.Format("2006-01-02")).To(Equal("2024-01-08"))
		Expect(resp.Securities).To(HaveLen(2))

		// Both held all 5 days; $CASH has the larger average weight.
		Expect(resp.Securities[0].Id).To(Equal(cashID))
		Expect(resp.Securities[1].Id).To(Equal(vtiFIGI))

		cash := resp.Securities[0]
		Expect(cash.Ticker).To(Equal(cashID))
		Expect(cash.Figi).To(BeNil())
		Expect(cash.HoldingDays).To(Equal(int64(5)))

		vti := resp.Securities[1]
		Expect(vti.Ticker).To(Equal("VTI"))
		Expect(vti.Figi).NotTo(BeNil())
		Expect(*vti.Figi).To(Equal(vtiFIGI))
		Expect(vti.HoldingDays).To(Equal(int64(5)))
		Expect(vti.FirstHeld.Format("2006-01-02")).To(Equal("2024-01-02"))
		Expect(vti.LastHeld.Format("2006-01-02")).To(Equal("2024-01-08"))
		expectedWeight := (10000.0/100000 + 10100.0/101000 + 4040.0/94940 + 10200.0/102000 + 10300.0/103000) / 5
		Expect(vti.AvgWeightHeld).To(BeNumerically("~", expectedWeight, 1e-6))
	})

	It("averages weight only over held days and bounds firstHeld/lastHeld", func() {
		reader := openFixture(soldMidHistory...)
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		vti := findSecurity(resp, vtiFIGI)
		Expect(vti).NotTo(BeNil())
		Expect(vti.HoldingDays).To(Equal(int64(3)))
		Expect(vti.FirstHeld.Format("2006-01-02")).To(Equal("2024-01-02"))
		Expect(vti.LastHeld.Format("2006-01-02")).To(Equal("2024-01-04"))
		expectedWeight := (10000.0/100000 + 10100.0/101000 + 4040.0/94940) / 3
		Expect(vti.AvgWeightHeld).To(BeNumerically("~", expectedWeight, 1e-6))
	})

	It("lists same-ticker securities with different FIGIs as separate rows", func() {
		reader := openFixture(secondVTIListing...)
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Securities).To(HaveLen(3))
		other := findSecurity(resp, otherFIGI)
		Expect(other).NotTo(BeNil())
		Expect(other.Ticker).To(Equal("VTI"))
		Expect(other.HoldingDays).To(Equal(int64(2)))
		Expect(findSecurity(resp, vtiFIGI)).NotTo(BeNil())
	})

	It("returns ErrNotFound when positions_daily is empty", func() {
		reader := openFixture(`DELETE FROM positions_daily`)
		_, err := reader.Securities(context.Background(), "acme")
		Expect(errors.Is(err, snapshot.ErrNotFound)).To(BeTrue())
	})
})

// moveDay re-dates every row of one fixture day.
func moveDay(from, to string) []string {
	return []string{
		`UPDATE perf_data SET date='` + to + `' WHERE date='` + from + `'`,
		`UPDATE positions_daily SET date='` + to + `' WHERE date='` + from + `'`,
		`UPDATE transactions SET date='` + to + `' WHERE date='` + from + `'`,
	}
}

func withRunStart(date string, stmts ...[]string) []string {
	out := []string{`UPDATE metadata SET value='` + date + `T00:00:00-05:00' WHERE key='run.start'`}
	for _, group := range stmts {
		out = append(out, group...)
	}
	return out
}

// spansYearEnd moves the first two fixture days to 2023-12-28 and 2023-12-29
// so the ytd base point (2023-12-29) differs from inception (2023-12-28).
var spansYearEnd = withRunStart("2023-12-28", moveDay("2024-01-02", "2023-12-28"), moveDay("2024-01-03", "2023-12-29"))

// startsMid2022 moves the first fixture day to 2022-06-01, giving about 19
// months of history: long enough for 1y, too short for 3y and 5y.
var startsMid2022 = withRunStart("2022-06-01", moveDay("2024-01-02", "2022-06-01"))

// valueOn returns the portfolioValue on date from a performance response.
func valueOn(perf *openapi.PortfolioPerformance, date time.Time) float64 {
	for _, point := range perf.Points {
		if point.Date.Equal(date) {
			return point.PortfolioValue
		}
	}
	Fail("no performance point on " + date.Format("2006-01-02"))
	return 0
}

func periodIDs(resp *openapi.PortfolioSecuritiesResponse) []string {
	ids := make([]string, 0, len(*resp.Periods))
	for _, period := range *resp.Periods {
		ids = append(ids, string(period.Period))
	}
	return ids
}

var _ = Describe("Reader.Securities periods and contributions", func() {
	DescribeTable("matches each period's contribution to the filtered performance series",
		func(stmts []string) {
			reader := openFixture(stmts...)
			resp, err := reader.Securities(context.Background(), "acme")
			Expect(err).NotTo(HaveOccurred())
			Expect(*resp.Periods).NotTo(BeEmpty())
			for _, security := range resp.Securities {
				perf, err := reader.Performance(context.Background(), "acme", nil, nil, []string{security.Id})
				Expect(err).NotTo(HaveOccurred())
				Expect(security.Contribution).To(HaveLen(len(*resp.Periods)))
				for _, period := range *resp.Periods {
					expected := valueOn(perf, period.EndDate.Time)/valueOn(perf, period.StartDate.Time) - 1
					Expect(security.Contribution[string(period.Period)]).To(BeNumerically("~", expected, 1e-6),
						"security %s period %s", security.Id, period.Period)
				}
			}
		},
		Entry("standard fixture", []string(nil)),
		Entry("position sold mid-history", soldMidHistory),
		Entry("two listings of one ticker", secondVTIListing),
		Entry("history spanning a year end", spansYearEnd),
		Entry("history longer than one year", startsMid2022),
	)

	DescribeTable("reconciles contributions plus interaction to portfolioReturn",
		func(stmts []string) {
			reader := openFixture(stmts...)
			resp, err := reader.Securities(context.Background(), "acme")
			Expect(err).NotTo(HaveOccurred())
			for _, period := range *resp.Periods {
				sum := period.Interaction
				for _, security := range resp.Securities {
					sum += security.Contribution[string(period.Period)]
				}
				Expect(sum).To(BeNumerically("~", period.PortfolioReturn, 1e-9), "period %s", period.Period)
			}
		},
		Entry("standard fixture", []string(nil)),
		Entry("two listings of one ticker", secondVTIListing),
		Entry("history longer than one year", startsMid2022),
	)

	It("reports the portfolio's equity return when there are no external flows", func() {
		reader := openFixture()
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		Expect(periodIDs(resp)).To(Equal([]string{"inception", "ytd"}))
		inception := (*resp.Periods)[0]
		Expect(inception.Label).To(Equal("Since inception"))
		Expect(inception.StartDate.Format("2006-01-02")).To(Equal("2024-01-02"))
		Expect(inception.EndDate.Format("2006-01-02")).To(Equal("2024-01-08"))
		Expect(inception.PortfolioReturn).To(BeNumerically("~", 0.03, 1e-9))
	})

	It("bases ytd on the prior year end, matching the frontend's annual return", func() {
		reader := openFixture(spansYearEnd...)
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		Expect(periodIDs(resp)).To(Equal([]string{"inception", "ytd"}))
		inception, ytd := (*resp.Periods)[0], (*resp.Periods)[1]
		Expect(inception.StartDate.Format("2006-01-02")).To(Equal("2023-12-28"))
		Expect(ytd.StartDate.Format("2006-01-02")).To(Equal("2023-12-29"))

		vti := findSecurity(resp, vtiFIGI)
		Expect(vti).NotTo(BeNil())
		perf, err := reader.Performance(context.Background(), "acme", nil, nil, []string{vtiFIGI})
		Expect(err).NotTo(HaveOccurred())
		var priorYearEnd, latest float64
		for _, point := range perf.Points {
			if point.Date.Year() == 2023 {
				priorYearEnd = point.PortfolioValue
			}
			latest = point.PortfolioValue
		}
		Expect(vti.Contribution["ytd"]).To(BeNumerically("~", latest/priorYearEnd-1, 1e-6))
		Expect(vti.Contribution["ytd"]).NotTo(BeNumerically("~", vti.Contribution["inception"], 1e-6))
	})

	It("omits 3y and 5y for a portfolio younger than three years", func() {
		reader := openFixture(startsMid2022...)
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		Expect(periodIDs(resp)).To(Equal([]string{"inception", "1y", "ytd"}))
		oneYear := (*resp.Periods)[1]
		Expect(oneYear.Label).To(Equal("Last 1 year"))
		// Last day on or before 2023-01-08 is the first day, 2022-06-01.
		Expect(oneYear.StartDate.Format("2006-01-02")).To(Equal("2022-06-01"))
		for _, security := range resp.Securities {
			Expect(security.Contribution).To(HaveKey("1y"))
			Expect(security.Contribution).NotTo(HaveKey("3y"))
			Expect(security.Contribution).NotTo(HaveKey("5y"))
		}
	})

	It("credits a security bought mid-period only with its gains after the buy", func() {
		reader := openFixture(secondVTIListing...)
		resp, err := reader.Securities(context.Background(), "acme")
		Expect(err).NotTo(HaveOccurred())
		other := findSecurity(resp, otherFIGI)
		Expect(other).NotTo(BeNil())
		Expect(other.Contribution["inception"]).To(BeNumerically("~", 200.0/102000, 1e-6))
	})
})

// soldMidHistory sells all of VTI on 2024-01-05 and moves the proceeds to
// $CASH, keeping portfolio equity unchanged.
var soldMidHistory = []string{
	`DELETE FROM positions_daily WHERE ticker='VTI' AND date IN ('2024-01-05','2024-01-08')`,
	`UPDATE positions_daily SET market_value=102000, quantity=102000 WHERE ticker='$CASH' AND date='2024-01-05'`,
	`UPDATE positions_daily SET market_value=103000, quantity=103000 WHERE ticker='$CASH' AND date='2024-01-08'`,
	`INSERT INTO transactions VALUES (2, '2024-01-05', 'sell', 'VTI', 'BBG000BDTBL9', 100, 102, 10200, 0, 'exit')`,
}

// secondVTIListing buys $1000 of a second VTI listing (different FIGI) on
// 2024-01-05, which gains $200 by 2024-01-08.
var secondVTIListing = []string{
	`INSERT INTO positions_daily VALUES ('2024-01-05','VTI','BBGOTHER0001',1000,10)`,
	`INSERT INTO positions_daily VALUES ('2024-01-08','VTI','BBGOTHER0001',1200,10)`,
	`UPDATE positions_daily SET market_value=90800, quantity=90800 WHERE ticker='$CASH' AND date='2024-01-05'`,
	`UPDATE positions_daily SET market_value=91700, quantity=91700 WHERE ticker='$CASH' AND date='2024-01-08'`,
	`UPDATE perf_data SET value=103200 WHERE metric='portfolio_value' AND date='2024-01-08'`,
	`INSERT INTO transactions VALUES (2, '2024-01-05', 'buy', 'VTI', 'BBGOTHER0001', 10, 100, 1000, 0, 'second listing')`,
}

var _ = Describe("Security-filtered Performance and Drawdowns", func() {
	It("reproduces the unfiltered series when every security is selected", func() {
		reader := openFixture()
		unfiltered := performanceValues(reader, nil)
		all := performanceValues(reader, []string{vtiFIGI, cashID})
		Expect(all).To(HaveLen(len(unfiltered)))
		for i := range unfiltered {
			Expect(all[i]).To(BeNumerically("~", unfiltered[i], unfiltered[i]*1e-6))
		}
	})

	It("time-weights the all-securities curve across a mid-history deposit", func() {
		reader := openFixture(
			`INSERT INTO transactions VALUES (2, '2024-01-05', 'deposit', '$CASH', '', 0, 0, 10000, 0, 'deposit')`,
			`UPDATE positions_daily SET market_value=market_value+10000, quantity=quantity+10000 WHERE ticker='$CASH' AND date IN ('2024-01-05','2024-01-08')`,
			`UPDATE perf_data SET value=value+10000 WHERE metric='portfolio_value' AND date IN ('2024-01-05','2024-01-08')`,
		)
		unfiltered := performanceValues(reader, nil)
		all := performanceValues(reader, []string{vtiFIGI, cashID})
		Expect(unfiltered[4]).To(BeNumerically("~", 113000, 1e-6))
		// The deposit is a flow, not P&L: 01-05 ends at 102000 rather than
		// 112000, and 01-08 compounds the $1000 gain on 112000 of equity.
		Expect(all[3]).To(BeNumerically("~", 102000, 1e-6))
		Expect(all[4]).To(BeNumerically("~", 102000*(1+1000.0/112000), 1e-6))
	})

	It("adds the daily returns of a split back to the whole", func() {
		reader := openFixture(secondVTIListing...)
		allReturns := dailyReturns(performanceValues(reader, []string{vtiFIGI, otherFIGI, cashID}))
		groupA := dailyReturns(performanceValues(reader, []string{vtiFIGI, otherFIGI}))
		groupB := dailyReturns(performanceValues(reader, []string{cashID}))
		for i := range allReturns {
			Expect(groupA[i] + groupB[i]).To(BeNumerically("~", allReturns[i], 1e-12))
		}
	})

	It("stays flat on days the security was not held", func() {
		reader := openFixture(soldMidHistory...)
		vti := performanceValues(reader, []string{vtiFIGI})
		Expect(vti[4]).To(Equal(vti[3]))
		Expect(vti[3]).NotTo(Equal(vti[2]))
	})

	It("filters same-ticker listings independently", func() {
		reader := openFixture(secondVTIListing...)
		other := dailyReturns(performanceValues(reader, []string{otherFIGI}))
		vti := dailyReturns(performanceValues(reader, []string{vtiFIGI}))
		Expect(other[4]).To(BeNumerically("~", 200.0/102000, 1e-12))
		Expect(vti[4]).To(BeNumerically("~", 100.0/102000, 1e-12))
		Expect(other[1]).To(Equal(0.0))
	})

	It("accepts $CASH as a filter id", func() {
		reader := openFixture()
		cash := performanceValues(reader, []string{cashID})
		Expect(cash[0]).To(BeNumerically("~", 100000, 1e-6))
		Expect(cash[1]).To(BeNumerically("~", 100000*(1+900.0/100000), 1e-6))
	})

	It("returns the same values for a window as for the matching slice of the full series", func() {
		reader := openFixture()
		full := performanceValues(reader, []string{vtiFIGI})
		from := time.Date(2024, 1, 4, 0, 0, 0, 0, time.UTC)
		to := time.Date(2024, 1, 8, 0, 0, 0, 0, time.UTC)
		windowed, err := reader.Performance(context.Background(), "acme", &from, &to, []string{vtiFIGI})
		Expect(err).NotTo(HaveOccurred())
		Expect(windowed.Points).To(HaveLen(3))
		for i, point := range windowed.Points {
			Expect(point.PortfolioValue).To(Equal(full[i+2]))
		}
	})

	It("detects drawdowns on the filtered performance series", func() {
		reader := openFixture()
		perf, err := reader.Performance(context.Background(), "acme", nil, nil, []string{vtiFIGI})
		Expect(err).NotTo(HaveOccurred())
		dds, err := reader.Drawdowns(context.Background(), []string{vtiFIGI})
		Expect(err).NotTo(HaveOccurred())
		Expect(dds).To(Equal(snapshot.DrawdownsFromPerformance(perf.Points)))
		Expect(dds).To(HaveLen(1))
		// VTI alone: 100100 -> 94094 is a 6% fall.
		Expect(dds[0].Depth).To(BeNumerically("~", -0.06, 1e-9))
	})

	It("treats duplicate ids as one", func() {
		reader := openFixture()
		Expect(performanceValues(reader, []string{vtiFIGI, vtiFIGI})).To(Equal(performanceValues(reader, []string{vtiFIGI})))
	})

	It("rejects ids the portfolio never held, naming them", func() {
		reader := openFixture()
		_, err := reader.Performance(context.Background(), "acme", nil, nil, []string{vtiFIGI, "NOPE", "NOPE"})
		var unknown *snapshot.UnknownSecuritiesError
		Expect(errors.As(err, &unknown)).To(BeTrue())
		Expect(unknown.IDs).To(Equal([]string{"NOPE"}))

		_, err = reader.Drawdowns(context.Background(), []string{"NOPE"})
		Expect(errors.As(err, &unknown)).To(BeTrue())
	})

	It("surfaces unknown ids and missing positions as portfolio-layer errors through the Opener", func() {
		path := filepath.Join(GinkgoT().TempDir(), "f.sqlite")
		Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
		adapted, err := snapshot.Opener{}.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = adapted.Close() }()

		_, err = adapted.Drawdowns(context.Background(), []string{"NOPE"})
		var unknown *portfolio.UnknownSecuritiesError
		Expect(errors.As(err, &unknown)).To(BeTrue())
		Expect(unknown.IDs).To(Equal([]string{"NOPE"}))

		Expect(execAll(path, []string{`DELETE FROM positions_daily`})).To(Succeed())
		_, err = adapted.Securities(context.Background(), "acme")
		Expect(errors.Is(err, portfolio.ErrSnapshotNotFound)).To(BeTrue())
	})

	It("does not match on ticker", func() {
		reader := openFixture()
		_, err := reader.Performance(context.Background(), "acme", nil, nil, []string{"VTI"})
		var unknown *snapshot.UnknownSecuritiesError
		Expect(errors.As(err, &unknown)).To(BeTrue())
	})
})
