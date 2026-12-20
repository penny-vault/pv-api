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
	"math"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/strategy"
	"github.com/penny-vault/pv-api/types"
)

type fakeStyleScores struct {
	latest   *portfolio.StyleScores
	monthly  []portfolio.StyleScores
	err      error
	figis    [][]string
	from, to time.Time
	reports  map[string]portfolio.FundReport
	asOf     time.Time
	known    portfolio.SecurityLookup
	knownErr error
}

func (f *fakeStyleScores) FundReports(_ context.Context, figis []string, asOf time.Time) (map[string]portfolio.FundReport, error) {
	f.asOf = asOf
	found := map[string]portfolio.FundReport{}
	for _, figi := range figis {
		if report, ok := f.reports[figi]; ok {
			found[figi] = report
		}
	}
	return found, nil
}

func (f *fakeStyleScores) LookupSecurities(_ context.Context, _, _ []string) (portfolio.SecurityLookup, error) {
	return f.known, f.knownErr
}

func (f *fakeStyleScores) LatestStyleScores(_ context.Context, figis []string, _ *time.Time) (*portfolio.StyleScores, error) {
	f.figis = append(f.figis, figis)
	return f.latest, f.err
}

func (f *fakeStyleScores) MonthlyStyleScores(_ context.Context, figis []string, from, to time.Time) ([]portfolio.StyleScores, error) {
	f.figis = append(f.figis, figis)
	f.from, f.to = from, to
	return f.monthly, f.err
}

// scored is a security whose style and size have the same coverage.
func scored(style, size, coverage float64) portfolio.SecurityStyleScores {
	return portfolio.SecurityStyleScores{
		Style: &portfolio.AnalyticScore{Value: style, Coverage: coverage},
		Size:  &portfolio.AnalyticScore{Value: size, Coverage: coverage},
	}
}

func stockScored(style, size float64) portfolio.SecurityStyleScores {
	scores := scored(style, size, 1)
	scores.IsStock = true
	return scores
}

var _ = Describe("portfolio style endpoints", func() {
	const (
		slug         = "demo"
		snapshotPath = "/fake/snap.sqlite"
		sub          = "auth0|owner"
		stockFigi    = "BBG000000001"
		fundFigi     = "BBG000000002"
		bondFigi     = "BBG000000003"
	)

	var (
		app     *fiber.App
		reader  *fakeSnapshotReader
		scores  *fakeStyleScores
		handler *portfolio.Handler
	)

	holding := func(date string, positions ...portfolio.Position) portfolio.DayPositions {
		return portfolio.DayPositions{Date: day(date), Positions: positions}
	}
	position := func(ticker, figi string, marketValue float64) portfolio.Position {
		return portfolio.Position{Ticker: ticker, Figi: figi, MarketValue: marketValue}
	}
	scoresOn := func(date string, securities map[string]portfolio.SecurityStyleScores) portfolio.StyleScores {
		return portfolio.StyleScores{Date: day(date), Securities: securities}
	}

	BeforeEach(func() {
		reader = &fakeSnapshotReader{monthEnds: []portfolio.DayPositions{
			holding("2024-06-12",
				position("$CASH", "", 100),
				position("BND", bondFigi, 200),
				position("FUND", fundFigi, 400),
				position("STK", stockFigi, 300)),
		}}
		latest := scoresOn("2024-05-31", map[string]portfolio.SecurityStyleScores{
			stockFigi: stockScored(190, 250),
			fundFigi:  scored(110, 150, 0.5),
		})
		scores = &fakeStyleScores{latest: &latest, known: portfolio.SecurityLookup{
			ByFigi: map[string]portfolio.SecurityIdentity{fundFigi: {Figi: fundFigi, Ticker: "RENAMED", Name: "A Fund"}},
		}}

		path := snapshotPath
		store := &fakeStore{}
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: slug,
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		opener := &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{snapshotPath: reader}}
		handler = portfolio.NewHandler(store, &fakeStrategyStore{}, opener, nil, nil, nil, strategy.EphemeralOptions{}).
			WithStyleScores(scores)
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		app.Get("/portfolios/:slug/style", func(c fiber.Ctx) error { return handler.Style(c) })
		app.Get("/portfolios/:slug/style/history", func(c fiber.Ctx) error { return handler.StyleHistory(c) })
	})

	get := func(path string) (int, string) {
		resp, err := app.Test(httptest.NewRequest("GET", "/portfolios/"+slug+path, nil))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}
	getStyle := func(query ...string) openapi.PortfolioStyleResponse {
		status, body := get("/style" + strings.Join(query, ""))
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.PortfolioStyleResponse
		Expect(sonic.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}
	getHistory := func() openapi.PortfolioStyleHistoryResponse {
		status, body := get("/style/history")
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.PortfolioStyleHistoryResponse
		Expect(sonic.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}

	Describe("GET /portfolios/{slug}/style", func() {
		It("weights each score by portfolio weight times coverage", func() {
			resp := getStyle()
			Expect(resp.PortfolioSlug).To(Equal(slug))
			Expect(resp.HoldingsDate.String()).To(Equal("2024-06-12"))
			Expect(resp.ScoresDate.String()).To(Equal("2024-05-31"))
			// The stock counts 0.3 x 1 and the fund 0.4 x 0.5.
			Expect(*resp.Centroid.StyleScore).To(BeNumerically("~", (0.3*190+0.2*110)/0.5, 1e-9))
			Expect(*resp.Centroid.SizeScore).To(BeNumerically("~", (0.3*250+0.2*150)/0.5, 1e-9))
			Expect(resp.Centroid.StyleCoverage).To(BeNumerically("~", 0.5, 1e-9))
			Expect(*resp.Centroid.Style).To(Equal(openapi.StyleBlend))
			Expect(*resp.Centroid.Size).To(Equal(openapi.SizeLarge))
		})

		It("averages style and size over their own coverage", func() {
			scores.latest.Securities[fundFigi] = portfolio.SecurityStyleScores{
				Size: &portfolio.AnalyticScore{Value: 150, Coverage: 1},
			}
			centroid := getStyle().Centroid
			Expect(*centroid.StyleScore).To(BeNumerically("~", 190, 1e-9))
			Expect(centroid.StyleCoverage).To(BeNumerically("~", 0.3, 1e-9))
			Expect(centroid.SizeCoverage).To(BeNumerically("~", 0.7, 1e-9))
		})

		It("lists every holding by weight, unscored ones with nulls", func() {
			securities := getStyle().Securities
			Expect(securities).To(HaveLen(4))
			fund, stock, bond, cash := securities[0], securities[1], securities[2], securities[3]

			Expect(fund.Ticker).To(Equal("FUND"))
			Expect(fund.Weight).To(BeNumerically("~", 0.4, 1e-9))
			Expect(*fund.Name).To(Equal("A Fund"))
			Expect(fund.StyleCoverage).To(Equal(0.5))
			Expect(stock.Ticker).To(Equal("STK"))
			Expect(stock.Name).To(BeNil())
			Expect(bond.Ticker).To(Equal("BND"))
			Expect(bond.StyleScore).To(BeNil())
			Expect(bond.Style).To(BeNil())
			Expect(bond.StyleCoverage).To(BeZero())
			Expect(cash.Ticker).To(Equal("$CASH"))
			Expect(cash.Figi).To(BeNil())
		})

		It("holds a fund to closer style boundaries than a stock", func() {
			securities := getStyle().Securities
			// 110 is value for a fund; 190 is blend for a stock.
			Expect(*securities[0].Style).To(Equal(openapi.StyleValue))
			Expect(*securities[1].Style).To(Equal(openapi.StyleBlend))
		})

		DescribeTable("labels scores, boundaries included in the middle",
			func(scoresOfStock portfolio.SecurityStyleScores, style openapi.StyleLabel, size openapi.SizeLabel) {
				reader.monthEnds[0].Positions = []portfolio.Position{position("STK", stockFigi, 100)}
				scores.latest.Securities[stockFigi] = scoresOfStock
				security := getStyle().Securities[0]
				Expect(*security.Style).To(Equal(style))
				Expect(*security.Size).To(Equal(size))
			},
			Entry("stock below", stockScored(99.9, 99.9), openapi.StyleValue, openapi.SizeSmall),
			Entry("stock at the lower boundary", stockScored(100, 100), openapi.StyleBlend, openapi.SizeMid),
			Entry("stock at the upper boundary", stockScored(200, 200), openapi.StyleBlend, openapi.SizeMid),
			Entry("stock above", stockScored(200.1, 200.1), openapi.StyleGrowth, openapi.SizeLarge),
			Entry("fund at the lower boundary", scored(125, 100, 1), openapi.StyleBlend, openapi.SizeMid),
			Entry("fund at the upper boundary", scored(175, 200, 1), openapi.StyleBlend, openapi.SizeMid),
			Entry("fund above", scored(175.1, 200.1, 1), openapi.StyleGrowth, openapi.SizeLarge),
		)

		It("leaves a short position out of the centroid", func() {
			reader.monthEnds[0].Positions = []portfolio.Position{
				position("$CASH", "", 1000),
				position("FUND", fundFigi, -500),
				position("STK", stockFigi, 500),
			}
			resp := getStyle()
			Expect(*resp.Centroid.StyleScore).To(BeNumerically("~", 190, 1e-9))
			Expect(resp.Securities[2].Ticker).To(Equal("FUND"))
			Expect(resp.Securities[2].Weight).To(BeNumerically("~", -0.5, 1e-9))
		})

		It("has a null centroid when nothing held is scored", func() {
			scores.latest.Securities = map[string]portfolio.SecurityStyleScores{}
			resp := getStyle()
			Expect(resp.ScoresDate).NotTo(BeNil())
			Expect(resp.Centroid).To(Equal(openapi.StyleBoxPosition{}))
		})

		It("has a null scoresDate when pv-data has calculated nothing", func() {
			scores.latest = nil
			resp := getStyle()
			Expect(resp.ScoresDate).To(BeNil())
			Expect(resp.Centroid.StyleScore).To(BeNil())
			Expect(resp.Securities).To(HaveLen(4))
		})

		It("asks for every holding's scores at once, without cash", func() {
			getStyle()
			Expect(scores.figis).To(HaveLen(1))
			Expect(scores.figis[0]).To(ConsistOf(stockFigi, fundFigi, bondFigi))
		})

		It("uses the latest day's holdings", func() {
			reader.monthEnds = append([]portfolio.DayPositions{
				holding("2024-05-31", position("BND", bondFigi, 100)),
			}, reader.monthEnds...)
			Expect(getStyle().HoldingsDate.String()).To(Equal("2024-06-12"))
		})
	})

	Describe("funds in GET /portfolios/{slug}/style", func() {
		const (
			innerFigi = "BBG000000004"
			otherFigi = "BBG000000005"
		)
		weight := func(security openapi.SecurityStyle, want float64) {
			GinkgoHelper()
			Expect(security.Weight).To(BeNumerically("~", want, 1e-9))
		}

		// FUND is 40% of the portfolio. It holds STK, a fund that holds STK
		// and OTH, and 10% its report does not identify.
		BeforeEach(func() {
			scores.reports = map[string]portfolio.FundReport{
				fundFigi: {Date: day("2024-03-31"), Holdings: []portfolio.FundHolding{
					{Ticker: "OLDSTK", Figi: stockFigi, Weight: 0.5},
					{Ticker: "INNER", Figi: innerFigi, Weight: 0.4},
				}},
				innerFigi: {Date: day("2024-03-31"), Holdings: []portfolio.FundHolding{
					{Ticker: "OLDSTK", Figi: stockFigi, Weight: 0.25},
					{Ticker: "OTH", Figi: otherFigi, Weight: 0.75},
				}},
			}
			scores.latest.Securities[otherFigi] = stockScored(90, 50)
		})

		It("lists funds as they are without expand", func() {
			resp := getStyle()
			Expect(resp.Securities).To(HaveLen(4))
			Expect(resp.Securities[0].Ticker).To(Equal("FUND"))
			Expect(resp.Securities[0].HeldThrough).To(BeNil())
		})

		It("breaks funds out, combining what is held more than once", func() {
			securities := getStyle("?expand=true").Securities
			Expect(securities).To(HaveLen(4))
			stock, bond, other, rest := securities[0], securities[1], securities[2], securities[3]

			Expect(stock.Ticker).To(Equal("STK"))
			weight(stock, 0.3+0.4*(0.5+0.4*0.25))
			Expect(*stock.HeldThrough).To(HaveLen(1))
			Expect((*stock.HeldThrough)[0].Ticker).To(Equal("FUND"))
			Expect((*stock.HeldThrough)[0].Weight).To(BeNumerically("~", 0.24, 1e-9))
			Expect(bond.HeldThrough).To(BeNil())
			Expect(other.Ticker).To(Equal("OTH"))
			weight(other, 0.4*0.4*0.75)
			Expect(*other.StyleScore).To(Equal(90.0))

			Expect(*rest.Unidentified).To(BeTrue())
			Expect(*rest.Figi).To(Equal(fundFigi))
			Expect(rest.StyleScore).To(BeNil())
			weight(rest, 0.4*0.1)
			Expect(scores.asOf).To(Equal(day("2024-05-31")))
		})

		It("gives the same centroid and ellipse whatever is listed", func() {
			closed, opened := getStyle(), getStyle("?expand=true&top=1")
			Expect(opened.Securities).To(HaveLen(1))
			Expect(opened.Centroid).To(Equal(closed.Centroid))
			Expect(opened.Ellipse).To(Equal(closed.Ellipse))
		})

		It("lists the largest holdings, without cash, with top", func() {
			reader.monthEnds[0].Positions[0].MarketValue = 5000
			securities := getStyle("?top=2").Securities
			Expect(securities).To(HaveLen(2))
			Expect(securities[0].Ticker).To(Equal("FUND"))
			Expect(securities[1].Ticker).To(Equal("STK"))
		})

		DescribeTable("limits the list",
			func(query string, want int) {
				holdings := make([]portfolio.FundHolding, 60)
				for i := range holdings {
					holdings[i] = portfolio.FundHolding{Figi: fmt.Sprintf("HELD%08d", i), Weight: 1.0 / 60}
				}
				scores.reports = map[string]portfolio.FundReport{fundFigi: {Holdings: holdings}}
				Expect(getStyle(query).Securities).To(HaveLen(want))
			},
			Entry("to 50 when funds are broken out", "?expand=true", 50),
			Entry("to 50 at most", "?expand=true&top=1000", 50),
			Entry("to 1 at least", "?top=0", 1),
			Entry("not at all for a top that is not a number", "?top=many", 4),
		)

		It("does not open short positions in funds", func() {
			reader.monthEnds[0].Positions = []portfolio.Position{
				position("$CASH", "", 1000), position("FUND", fundFigi, -500), position("STK", stockFigi, 500),
			}
			securities := getStyle("?expand=true").Securities
			Expect(securities[len(securities)-1].Ticker).To(Equal("FUND"))
			weight(securities[len(securities)-1], -0.5)
		})

		It("stops at funds that hold each other", func() {
			scores.reports[innerFigi] = portfolio.FundReport{Holdings: []portfolio.FundHolding{{Ticker: "FUND", Figi: fundFigi, Weight: 1}}}
			total := 0.0
			for _, security := range getStyle("?expand=true").Securities {
				total += security.Weight
			}
			Expect(total).To(BeNumerically("~", 0.9, 1e-9))
		})

		It("goes without names when they cannot be looked up", func() {
			scores.knownErr = errors.New("boom")
			Expect(getStyle().Securities[0].Name).To(BeNil())
		})

		It("rejects an expand that is not a boolean", func() {
			status, _ := get("/style?expand=perhaps")
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
		})
	})

	Describe("the ellipse", func() {
		// hold makes a portfolio of equal positions with these scores.
		hold := func(points ...[2]float64) {
			positions := make([]portfolio.Position, 0, len(points))
			for i, point := range points {
				figi := fmt.Sprintf("HELD%08d", i)
				positions = append(positions, position("H", figi, 100))
				scores.latest.Securities[figi] = stockScored(point[0], point[1])
			}
			reader.monthEnds[0].Positions = positions
		}

		It("has the spread's axes and just holds 75% of the weight", func() {
			hold([2]float64{170, 200}, [2]float64{130, 200}, [2]float64{150, 210}, [2]float64{150, 190},
				[2]float64{170, 200}, [2]float64{130, 200}, [2]float64{190, 200}, [2]float64{110, 200})
			ellipse := getStyle().Ellipse
			Expect(ellipse.CenterStyle).To(BeNumerically("~", 150, 1e-9))
			Expect(ellipse.CenterSize).To(BeNumerically("~", 200, 1e-9))
			// The variances are 600 and 25. Relative to them the two at sizes
			// 190 and 210 are farthest out, so the ellipse ends at the two at
			// styles 110 and 190.
			Expect(ellipse.SemiMajorAxis).To(BeNumerically("~", 40, 1e-9))
			Expect(ellipse.SemiMinorAxis).To(BeNumerically("~", 40*math.Sqrt(25.0/600), 1e-9))
			Expect(ellipse.Angle).To(BeNumerically("~", 0, 1e-9))
			Expect(ellipse.Containment).To(BeNumerically("~", 0.75, 1e-9))
		})

		DescribeTable("measures its angle counterclockwise from the style axis",
			func(alongStyle, alongSize, want float64) {
				hold([2]float64{150 + alongStyle, 200 + alongSize}, [2]float64{150 - alongStyle, 200 - alongSize},
					[2]float64{150 + alongSize/10, 200 - alongStyle/10}, [2]float64{150 - alongSize/10, 200 + alongStyle/10})
				Expect(getStyle().Ellipse.Angle).To(BeNumerically("~", want, 1e-6))
			},
			Entry("large value to small growth", 30.0, -30.0, -45.0),
			Entry("small value to large growth", 30.0, 30.0, 45.0),
			Entry("mostly size", 0.0, 30.0, 90.0),
			Entry("mostly style", 30.0, 0.0, 0.0),
		)

		It("passes through its farthest holding, by the documented formula", func() {
			hold([2]float64{180, 230}, [2]float64{140, 180}, [2]float64{120, 210}, [2]float64{160, 180})
			ellipse := getStyle().Ellipse
			sin, cos := math.Sincos(ellipse.Angle * math.Pi / 180)
			closest := math.Inf(1)
			for degrees := 0.0; degrees < 360; degrees += 0.01 {
				sinT, cosT := math.Sincos(degrees * math.Pi / 180)
				style := ellipse.CenterStyle + ellipse.SemiMajorAxis*cosT*cos - ellipse.SemiMinorAxis*sinT*sin
				size := ellipse.CenterSize + ellipse.SemiMajorAxis*cosT*sin + ellipse.SemiMinorAxis*sinT*cos
				for _, held := range [][2]float64{{180, 230}, {140, 180}, {120, 210}, {160, 180}} {
					closest = min(closest, math.Hypot(style-held[0], size-held[1]))
				}
			}
			Expect(closest).To(BeNumerically("<", 0.01))
		})

		It("is drawn from what funds hold even when they are not broken out", func() {
			reader.monthEnds[0].Positions = []portfolio.Position{position("FUND", fundFigi, 100)}
			Expect(getStyle().Ellipse).To(BeNil())
			scores.reports = map[string]portfolio.FundReport{fundFigi: {Holdings: []portfolio.FundHolding{
				{Figi: "A", Weight: 0.3}, {Figi: "B", Weight: 0.3}, {Figi: "C", Weight: 0.4},
			}}}
			scores.latest.Securities["A"] = stockScored(100, 100)
			scores.latest.Securities["B"] = stockScored(200, 100)
			scores.latest.Securities["C"] = stockScored(150, 250)
			Expect(getStyle().Ellipse).NotTo(BeNil())
		})

		DescribeTable("is null without a spread in two directions",
			func(points ...[2]float64) {
				hold(points...)
				Expect(getStyle().Ellipse).To(BeNil())
			},
			Entry("one holding", [2]float64{150, 200}),
			Entry("two holdings", [2]float64{150, 200}, [2]float64{100, 120}),
			Entry("holdings in a line", [2]float64{100, 100}, [2]float64{150, 150}, [2]float64{200, 200}),
		)
	})

	Describe("GET /portfolios/{slug}/style/history", func() {
		BeforeEach(func() {
			reader.monthEnds = []portfolio.DayPositions{
				holding("2024-03-28", position("STK", stockFigi, 100)),
				holding("2024-04-30", position("FUND", fundFigi, 100)),
				holding("2024-05-31", position("BND", bondFigi, 100)),
				holding("2024-06-12", position("STK", stockFigi, 100)),
			}
			all := map[string]portfolio.SecurityStyleScores{
				stockFigi: stockScored(190, 250),
				fundFigi:  scored(110, 150, 1),
			}
			scores.monthly = []portfolio.StyleScores{
				scoresOn("2024-03-28", all), scoresOn("2024-04-30", all), scoresOn("2024-05-31", all),
			}
		})

		It("scores each month's own holdings, including months with nothing scored", func() {
			points := getHistory().Points
			Expect(points).To(HaveLen(3))
			Expect(points[0].Date.String()).To(Equal("2024-03-28"))
			Expect(*points[0].StyleScore).To(BeNumerically("~", 190, 1e-9))
			// A portfolio is labeled like a fund, whatever it holds.
			Expect(*points[0].Style).To(Equal(openapi.StyleGrowth))
			Expect(*points[1].StyleScore).To(BeNumerically("~", 110, 1e-9))
			Expect(points[2].StyleScore).To(BeNil())
			Expect(points[2].StyleCoverage).To(BeZero())
		})

		It("leaves out months pv-data has not scored", func() {
			scores.monthly = scores.monthly[1:2]
			points := getHistory().Points
			Expect(points).To(HaveLen(1))
			Expect(points[0].Date.String()).To(Equal("2024-04-30"))
		})

		It("leaves out a month-end the snapshot does not reach", func() {
			scores.monthly = append(scores.monthly, scoresOn("2024-06-28", nil))
			Expect(getHistory().Points).To(HaveLen(3))
		})

		It("keeps a month whose scores predate its last day of positions", func() {
			scores.monthly[1].Date = day("2024-04-29")
			Expect(*getHistory().Points[1].StyleScore).To(BeNumerically("~", 110, 1e-9))
		})

		It("reads every month in one call", func() {
			getHistory()
			Expect(scores.figis).To(HaveLen(1))
			Expect(scores.figis[0]).To(ConsistOf(stockFigi, fundFigi, bondFigi))
			Expect(scores.from).To(Equal(day("2024-03-28")))
			Expect(scores.to).To(Equal(day("2024-06-12")))
		})

		It("returns an empty list when nothing has been scored", func() {
			scores.monthly = nil
			_, body := get("/style/history")
			Expect(body).To(ContainSubstring(`"points":[]`))
		})
	})

	DescribeTableSubtree("failures", func(path string) {
		It("responds 501 when no scores are configured", func() {
			handler.WithStyleScores(nil)
			status, _ := get(path)
			Expect(status).To(Equal(fiber.StatusNotImplemented))
		})

		It("responds 501 until pv-data publishes its analytics", func() {
			scores.err = portfolio.ErrAnalyticsUnavailable
			status, body := get(path)
			Expect(status).To(Equal(fiber.StatusNotImplemented))
			Expect(body).To(ContainSubstring("does not publish analytics"))
		})

		It("responds 500 when reading scores fails", func() {
			scores.err = errors.New("boom")
			status, _ := get(path)
			Expect(status).To(Equal(fiber.StatusInternalServerError))
		})

		It("responds 404 when the snapshot has no positions", func() {
			reader.monthEnds = nil
			status, _ := get(path)
			Expect(status).To(Equal(fiber.StatusNotFound))
		})
	},
		Entry("style", "/style"),
		Entry("history", "/style/history"),
	)
})
