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

var _ = Describe("Security filter endpoints", func() {
	var (
		app    *fiber.App
		reader *fakeSnapshotReader
		sub    = "auth0|owner"
	)

	const (
		slug         = "demo"
		snapshotPath = "/fake/snap.sqlite"
	)

	BeforeEach(func() {
		store := &fakeStore{}
		reader = &fakeSnapshotReader{}
		opener := &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{
			snapshotPath: reader,
		}}
		path := snapshotPath
		store.rows = []portfolio.Portfolio{{
			ID:           uuid.Must(uuid.NewV7()),
			OwnerSub:     sub,
			Slug:         slug,
			Status:       portfolio.StatusReady,
			SnapshotPath: &path,
		}}

		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		h := portfolio.NewHandler(store, &fakeStrategyStore{}, opener, nil, nil, nil, strategy.EphemeralOptions{})
		app.Get("/portfolios/:slug/securities", h.Securities)
		app.Get("/portfolios/:slug/performance", h.Performance)
		app.Get("/portfolios/:slug/drawdowns", h.Drawdowns)
	})

	get := func(url string) (int, []byte) {
		resp, err := app.Test(httptest.NewRequest("GET", url, nil))
		Expect(err).NotTo(HaveOccurred())
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}

	Describe("GET /securities", func() {
		It("returns the reader's securities", func() {
			reader.securitiesFn = func(_ context.Context, s string) (*openapi.PortfolioSecuritiesResponse, error) {
				return &openapi.PortfolioSecuritiesResponse{
					PortfolioSlug: s,
					Securities:    []openapi.PortfolioSecurity{{Id: "$CASH", Ticker: "$CASH", HoldingDays: 3}},
				}, nil
			}
			status, body := get("/portfolios/" + slug + "/securities")
			Expect(status).To(Equal(fiber.StatusOK))
			var got openapi.PortfolioSecuritiesResponse
			Expect(sonic.Unmarshal(body, &got)).To(Succeed())
			Expect(got.PortfolioSlug).To(Equal(slug))
			Expect(got.Securities).To(HaveLen(1))
			Expect(got.Securities[0].Id).To(Equal("$CASH"))
		})

		It("returns 404 when the snapshot has no positions", func() {
			reader.securitiesFn = func(_ context.Context, _ string) (*openapi.PortfolioSecuritiesResponse, error) {
				return nil, portfolio.ErrSnapshotNotFound
			}
			status, _ := get("/portfolios/" + slug + "/securities")
			Expect(status).To(Equal(fiber.StatusNotFound))
		})
	})

	Describe("securities query parameter", func() {
		var (
			performanceSecurities, drawdownSecurities []string
			drawdownMeasure                           openapi.DrawdownMeasure
		)

		BeforeEach(func() {
			performanceSecurities, drawdownSecurities = nil, nil
			drawdownMeasure = ""
			reader.performanceFn = func(_ context.Context, s string, _, _ *time.Time, securities []string) (*openapi.PortfolioPerformance, error) {
				performanceSecurities = securities
				return &openapi.PortfolioPerformance{PortfolioSlug: s}, nil
			}
			reader.drawdownsFn = func(_ context.Context, securities []string, measure openapi.DrawdownMeasure) ([]openapi.Drawdown, error) {
				drawdownSecurities = securities
				drawdownMeasure = measure
				return []openapi.Drawdown{}, nil
			}
		})

		It("passes the drawdown measure to the reader, defaulting to return", func() {
			status, _ := get("/portfolios/" + slug + "/drawdowns?securities=BBG1")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(drawdownMeasure).To(Equal(openapi.DrawdownMeasureReturn))

			status, _ = get("/portfolios/" + slug + "/drawdowns?securities=BBG1&measure=contribution")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(drawdownMeasure).To(Equal(openapi.DrawdownMeasureContribution))
		})

		It("returns 422 for an unknown drawdown measure", func() {
			status, _ := get("/portfolios/" + slug + "/drawdowns?securities=BBG1&measure=bogus")
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
		})

		It("passes trimmed, de-duplicated ids to the reader", func() {
			status, _ := get("/portfolios/" + slug + "/performance?securities=BBG1,%20$CASH,BBG1,")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(performanceSecurities).To(Equal([]string{"BBG1", "$CASH"}))

			status, _ = get("/portfolios/" + slug + "/drawdowns?securities=BBG1,BBG1")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(drawdownSecurities).To(Equal([]string{"BBG1"}))
		})

		It("treats an empty or absent filter as unfiltered", func() {
			status, _ := get("/portfolios/" + slug + "/performance?securities=")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(performanceSecurities).To(BeNil())

			status, _ = get("/portfolios/" + slug + "/drawdowns")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(drawdownSecurities).To(BeNil())
		})

		It("returns 422 naming the unknown ids", func() {
			unknown := &portfolio.UnknownSecuritiesError{IDs: []string{"NOPE"}}
			reader.performanceFn = func(_ context.Context, _ string, _, _ *time.Time, _ []string) (*openapi.PortfolioPerformance, error) {
				return nil, unknown
			}
			reader.drawdownsFn = func(_ context.Context, _ []string, _ openapi.DrawdownMeasure) ([]openapi.Drawdown, error) {
				return nil, unknown
			}

			status, body := get("/portfolios/" + slug + "/performance?securities=NOPE")
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(string(body)).To(ContainSubstring("NOPE"))

			status, body = get("/portfolios/" + slug + "/drawdowns?securities=NOPE")
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(string(body)).To(ContainSubstring("NOPE"))
		})
	})
})
