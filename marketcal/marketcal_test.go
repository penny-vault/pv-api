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

package marketcal_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pvbt/tradecron"
)

var _ = Describe("marketcal", func() {
	BeforeEach(func() {
		tradecron.SetMarketHolidays([]tradecron.MarketHoliday{
			{Date: time.Date(2025, 5, 26, 0, 0, 0, 0, time.UTC)}, // Memorial Day
		})
	})

	Describe("NextTradingDay", func() {
		It("skips the weekend and a holiday", func() {
			// Friday 2025-05-23 8 PM ET -> Saturday, Sunday, Memorial Day closed.
			friday := time.Date(2025, 5, 23, 20, 0, 0, 0, marketcal.NewYork)
			next, ok := marketcal.NextTradingDay(friday)
			Expect(ok).To(BeTrue())
			Expect(next.Format("2006-01-02")).To(Equal("2025-05-27"))
		})

		It("uses the New York calendar day, not UTC", func() {
			// 2025-04-22 9 PM ET is already 2025-04-23 in UTC; the next
			// trading day after the ET date is still 2025-04-23.
			tuesdayEvening := time.Date(2025, 4, 23, 1, 0, 0, 0, time.UTC)
			next, ok := marketcal.NextTradingDay(tuesdayEvening)
			Expect(ok).To(BeTrue())
			Expect(next.Format("2006-01-02")).To(Equal("2025-04-23"))
		})
	})

	Describe("LastTradingDayOfMonth", func() {
		BeforeEach(func() {
			tradecron.SetMarketHolidays([]tradecron.MarketHoliday{
				{Date: time.Date(2024, 3, 29, 0, 0, 0, 0, time.UTC)}, // Good Friday
			})
		})

		DescribeTable("finds the month's last session",
			func(year int, month time.Month, expected string) {
				day, ok := marketcal.LastTradingDayOfMonth(year, month)
				Expect(ok).To(BeTrue())
				Expect(day.Format("2006-01-02")).To(Equal(expected))
			},
			Entry("a weekday month-end", 2024, time.April, "2024-04-30"),
			Entry("a weekend month-end", 2024, time.June, "2024-06-28"),
			Entry("a weekend month-end after a holiday", 2024, time.March, "2024-03-28"),
			Entry("December", 2024, time.December, "2024-12-31"),
			Entry("the month before January", 2025, time.January-1, "2024-12-31"),
		)
	})

	Describe("NextStrategyTrade", func() {
		It("returns the market close on the last trading day of the month for @monthend", func() {
			now := time.Date(2025, 4, 22, 12, 0, 0, 0, marketcal.NewYork)
			next, ok := marketcal.NextStrategyTrade("@monthend", now)
			Expect(ok).To(BeTrue())
			Expect(next.In(marketcal.NewYork)).To(Equal(time.Date(2025, 4, 30, 16, 0, 0, 0, marketcal.NewYork)))
		})

		It("reports no time for an empty schedule", func() {
			_, ok := marketcal.NextStrategyTrade("", time.Now())
			Expect(ok).To(BeFalse())
		})

		It("reports no time for an unparseable schedule", func() {
			_, ok := marketcal.NextStrategyTrade("not a schedule", time.Now())
			Expect(ok).To(BeFalse())
		})
	})

	Describe("StrategyFiresOn", func() {
		It("treats an empty schedule as every trading day", func() {
			Expect(marketcal.StrategyFiresOn("", time.Date(2025, 4, 22, 15, 0, 0, 0, marketcal.NewYork))).To(BeTrue())
			Expect(marketcal.StrategyFiresOn("", time.Date(2025, 5, 26, 15, 0, 0, 0, marketcal.NewYork))).To(BeFalse())
		})
	})
})
