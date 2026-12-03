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

func performancePoints(reader *snapshot.Reader, securities ...string) []openapi.PerformancePoint {
	perf, err := reader.Performance(context.Background(), "acme", nil, nil, securities)
	Expect(err).NotTo(HaveOccurred())
	return perf.Points
}

func findSecurity(resp *openapi.PortfolioSecuritiesResponse, id string) *openapi.PortfolioSecurity {
	for i := range resp.Securities {
		if resp.Securities[i].Id == id {
			return &resp.Securities[i]
		}
	}
	return nil
}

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
	`INSERT INTO transactions VALUES (2, '2024-01-05', 'buy', 'VTI', 'BBGOTHER0001', 10, 100, -1000, 0, 'second listing')`,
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

var _ = Describe("Security-filtered Performance", func() {
	It("omits the selected fields when no securities are given", func() {
		for _, point := range performancePoints(openFixture()) {
			Expect(point.SelectedValue).To(BeNil())
			Expect(point.SelectedMarketValue).To(BeNil())
		}
	})

	It("leaves portfolioValue and benchmarkValue unchanged by the filter", func() {
		reader := openFixture()
		unfiltered := performancePoints(reader)
		filtered := performancePoints(reader, vtiFIGI)
		Expect(filtered).To(HaveLen(len(unfiltered)))
		for i := range unfiltered {
			Expect(filtered[i].PortfolioValue).To(Equal(unfiltered[i].PortfolioValue))
			Expect(filtered[i].BenchmarkValue).To(Equal(unfiltered[i].BenchmarkValue))
		}
	})

	It("treats a mid-history deposit as a flow, not profit", func() {
		reader := openFixture(
			`INSERT INTO transactions VALUES (2, '2024-01-05', 'deposit', '$CASH', '', 0, 0, 10000, 0, 'deposit')`,
			`UPDATE positions_daily SET market_value=market_value+10000, quantity=quantity+10000 WHERE ticker='$CASH' AND date IN ('2024-01-05','2024-01-08')`,
			`UPDATE perf_data SET value=value+10000 WHERE metric='portfolio_value' AND date IN ('2024-01-05','2024-01-08')`,
		)
		points := performancePoints(reader, vtiFIGI, cashID)
		Expect(points[4].PortfolioValue).To(BeNumerically("~", 113000, 1e-6))
		Expect(*points[4].SelectedValue).To(BeNumerically("~", 103000, 1e-6))
		Expect(*points[4].SelectedMarketValue).To(BeNumerically("~", 113000, 1e-6))
	})

	It("filters same-ticker listings independently", func() {
		reader := openFixture(secondVTIListing...)
		other := performancePoints(reader, otherFIGI)
		Expect(*other[4].SelectedValue).To(BeNumerically("~", 100200, 1e-6))
		Expect(*other[4].SelectedMarketValue).To(BeNumerically("~", 1200, 1e-6))
		Expect(*other[1].SelectedMarketValue).To(BeZero())
		vti := performancePoints(reader, vtiFIGI)
		Expect(*vti[4].SelectedMarketValue).To(BeNumerically("~", 10300, 1e-6))
	})

	It("returns the same values for a window as for the matching slice of the full series", func() {
		reader := openFixture()
		full := performancePoints(reader, vtiFIGI)
		from := time.Date(2024, 1, 4, 0, 0, 0, 0, time.UTC)
		to := time.Date(2024, 1, 8, 0, 0, 0, 0, time.UTC)
		windowed, err := reader.Performance(context.Background(), "acme", &from, &to, []string{vtiFIGI})
		Expect(err).NotTo(HaveOccurred())
		Expect(windowed.Points).To(HaveLen(3))
		for i, point := range windowed.Points {
			Expect(point.SelectedValue).To(Equal(full[i+2].SelectedValue))
			Expect(point.SelectedMarketValue).To(Equal(full[i+2].SelectedMarketValue))
		}
	})

	It("treats duplicate ids as one", func() {
		reader := openFixture()
		Expect(performancePoints(reader, vtiFIGI, vtiFIGI)).To(Equal(performancePoints(reader, vtiFIGI)))
	})

	It("rejects ids the portfolio never held, naming them", func() {
		reader := openFixture()
		_, err := reader.Performance(context.Background(), "acme", nil, nil, []string{vtiFIGI, "NOPE", "NOPE"})
		var unknown *snapshot.UnknownSecuritiesError
		Expect(errors.As(err, &unknown)).To(BeTrue())
		Expect(unknown.IDs).To(Equal([]string{"NOPE"}))

		_, err = reader.Drawdowns(context.Background(), []string{"NOPE"}, openapi.DrawdownMeasureReturn)
		Expect(errors.As(err, &unknown)).To(BeTrue())
	})

	It("surfaces unknown ids and missing positions as portfolio-layer errors through the Opener", func() {
		path := filepath.Join(GinkgoT().TempDir(), "f.sqlite")
		Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
		adapted, err := snapshot.Opener{}.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = adapted.Close() }()

		_, err = adapted.Drawdowns(context.Background(), []string{"NOPE"}, openapi.DrawdownMeasureReturn)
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

var _ = Describe("Security-filtered Drawdowns", func() {
	// VTI falls from 10100 to 4040 on 2024-01-04 while the portfolio was worth
	// 101000 at the peak, and recovers on 2024-01-05.
	DescribeTable("measures VTI's fall",
		func(measure openapi.DrawdownMeasure, expectedDepth float64) {
			dds, err := openFixture().Drawdowns(context.Background(), []string{vtiFIGI}, measure)
			Expect(err).NotTo(HaveOccurred())
			Expect(dds).To(HaveLen(1))
			Expect(dds[0].Start.Format("2006-01-02")).To(Equal("2024-01-03"))
			Expect(dds[0].Trough.Format("2006-01-02")).To(Equal("2024-01-04"))
			Expect(dds[0].Recovery).NotTo(BeNil())
			Expect(dds[0].Recovery.Format("2006-01-02")).To(Equal("2024-01-05"))
			Expect(dds[0].Depth).To(BeNumerically("~", expectedDepth, 1e-9))
		},
		Entry("as its own return", openapi.DrawdownMeasureReturn, 4040.0/10100-1),
		Entry("as a share of the portfolio", openapi.DrawdownMeasureContribution, (4040.0-10100)/101000),
	)

	It("ignores measure when no securities are given", func() {
		reader := openFixture()
		byReturn, err := reader.Drawdowns(context.Background(), nil, openapi.DrawdownMeasureReturn)
		Expect(err).NotTo(HaveOccurred())
		byContribution, err := reader.Drawdowns(context.Background(), nil, openapi.DrawdownMeasureContribution)
		Expect(err).NotTo(HaveOccurred())
		Expect(byReturn).To(HaveLen(1))
		Expect(byContribution).To(Equal(byReturn))
	})
})
