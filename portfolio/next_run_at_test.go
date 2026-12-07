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
	"io"
	"net/http/httptest"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/strategy"
	"github.com/penny-vault/pv-api/types"
	"github.com/penny-vault/pvbt/tradecron"
)

var _ = Describe("nextRunAt", func() {
	monthEnd := []byte(`{"shortCode":"adm","schedule":"@monthend"}`)
	now := time.Date(2025, 4, 22, 12, 0, 0, 0, marketcal.NewYork)

	BeforeEach(func() {
		tradecron.SetMarketHolidays([]tradecron.MarketHoliday{
			{Date: time.Date(2025, 5, 26, 0, 0, 0, 0, time.UTC)},
		})
	})

	It("is the close on the last trading day of the month for @monthend", func() {
		next, ok := portfolio.NextRunAt(portfolio.Portfolio{StrategyDescribeJSON: monthEnd}, now)
		Expect(ok).To(BeTrue())
		Expect(next.In(marketcal.NewYork)).To(Equal(time.Date(2025, 4, 30, 16, 0, 0, 0, marketcal.NewYork)))
	})

	It("is absent when the portfolio has an end date", func() {
		end := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
		_, ok := portfolio.NextRunAt(portfolio.Portfolio{StrategyDescribeJSON: monthEnd, EndDate: &end}, now)
		Expect(ok).To(BeFalse())
	})

	It("is absent when the strategy has no schedule", func() {
		_, ok := portfolio.NextRunAt(portfolio.Portfolio{StrategyDescribeJSON: []byte(`{"shortCode":"adm"}`)}, now)
		Expect(ok).To(BeFalse())
		_, ok = portfolio.NextRunAt(portfolio.Portfolio{}, now)
		Expect(ok).To(BeFalse())
	})

	It("is serialized as null rather than omitted", func() {
		sub := "auth0|owner"
		store := &fakeStore{rows: []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1", Status: portfolio.StatusReady,
		}}}
		h := portfolio.NewHandler(store, &fakeStrategyStore{}, nil, nil, nil, nil, strategy.EphemeralOptions{})
		app := fiber.New()
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		app.Get("/portfolios/:slug", h.Get)

		resp, err := app.Test(httptest.NewRequest("GET", "/portfolios/s1", nil))
		Expect(err).NotTo(HaveOccurred())
		body, _ := io.ReadAll(resp.Body)
		var raw map[string]any
		Expect(sonic.Unmarshal(body, &raw)).To(Succeed())
		Expect(raw).To(HaveKeyWithValue("nextRunAt", BeNil()))
	})
})
