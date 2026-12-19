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
	"io"
	"net/http/httptest"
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
}

func (f *fakeStyleScores) LatestStyleScores(_ context.Context, figis []string) (*portfolio.StyleScores, error) {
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
		scores = &fakeStyleScores{latest: &latest}

		path := snapshotPath
		store := &fakeStore{}
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: slug,
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		opener := &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{snapshotPath: reader}}
		handler = portfolio.NewHandler(store, &fakeStrategyStore{}, opener, nil, nil, nil, strategy.EphemeralOptions{}).
			WithStyleScores(scores).
			WithSecurityNames(fakeSecurityNamer{names: map[string]string{fundFigi: "A Fund"}})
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
	getStyle := func() openapi.PortfolioStyleResponse {
		status, body := get("/style")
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
