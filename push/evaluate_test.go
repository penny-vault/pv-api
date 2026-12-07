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

package push_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/push"
)

func ptr[T any](v T) *T { return &v }

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func kinds(notifications []push.Notification) []push.Kind {
	out := make([]push.Kind, 0, len(notifications))
	for _, n := range notifications {
		out = append(out, n.Kind)
	}
	return out
}

var _ = Describe("Evaluate", func() {
	all := push.DefaultPreferences

	succeeded := func(alloc *push.AllocationSummary) push.RunOutcome {
		return push.RunOutcome{
			Success: true, PortfolioName: "Adaptive Momentum", PortfolioSlug: "adm-x7k2",
			Allocation: alloc,
		}
	}
	failed := push.RunOutcome{Success: false, PortfolioName: "Adaptive Momentum", PortfolioSlug: "adm-x7k2"}

	allocA := &push.AllocationSummary{ID: "p1-aaaa", Weights: map[string]int64{"VTI": 60, "BND": 40}}
	allocB := &push.AllocationSummary{ID: "p1-bbbb", Weights: map[string]int64{"VTI": 50, "BND": 40, "GLD": 10}}

	Describe("allocationChanged", func() {
		It("records the first allocation as a baseline without notifying", func() {
			state, notifications := push.Evaluate(succeeded(allocA), push.State{}, all)
			Expect(notifications).To(BeEmpty())
			Expect(*state.LastAllocationID).To(Equal("p1-aaaa"))
			Expect(state.LastAllocationWeights).To(Equal(allocA.Weights))
		})

		It("does not notify when the allocation id is unchanged", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}
			_, notifications := push.Evaluate(succeeded(allocA), state, all)
			Expect(notifications).To(BeEmpty())
		})

		It("notifies when the allocation id changes, counting changed positions", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}
			next, notifications := push.Evaluate(succeeded(allocB), state, all)

			Expect(notifications).To(HaveLen(1))
			n := notifications[0]
			Expect(n.Kind).To(Equal(push.KindAllocationChanged))
			Expect(n.Title).To(Equal("Adaptive Momentum"))
			// VTI changed weight, GLD was added; BND is unchanged.
			Expect(n.Body).To(Equal("New allocation for Adaptive Momentum: 2 positions change"))
			Expect(n.AllocationID).To(Equal("p1-bbbb"))
			Expect(n.PortfolioSlug).To(Equal("adm-x7k2"))
			Expect(*next.LastAllocationID).To(Equal("p1-bbbb"))
		})

		It("counts a removed position", func() {
			state := push.State{LastAllocationID: ptr("p1-bbbb"), LastAllocationWeights: allocB.Weights}
			removedGold := &push.AllocationSummary{ID: "p1-cccc", Weights: map[string]int64{"VTI": 50, "BND": 40}}
			_, notifications := push.Evaluate(succeeded(removedGold), state, all)
			Expect(notifications[0].Body).To(Equal("New allocation for Adaptive Momentum: 1 position changes"))
		})

		It("records a new baseline without notifying when only the id prefix changed", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}
			target := &push.AllocationSummary{ID: "t1-aaaa", Weights: map[string]int64{"VTI": 6000, "BND": 4000}}
			next, notifications := push.Evaluate(succeeded(target), state, all)
			Expect(notifications).To(BeEmpty())
			Expect(*next.LastAllocationID).To(Equal("t1-aaaa"))
		})

		It("advances state but does not notify when the preference is off", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}
			prefs := all
			prefs.AllocationChanged = false
			next, notifications := push.Evaluate(succeeded(allocB), state, prefs)
			Expect(notifications).To(BeEmpty())
			Expect(*next.LastAllocationID).To(Equal("p1-bbbb"))
		})

		It("keeps the recorded allocation when the snapshot has none", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}
			next, notifications := push.Evaluate(succeeded(nil), state, all)
			Expect(notifications).To(BeEmpty())
			Expect(*next.LastAllocationID).To(Equal("p1-aaaa"))
		})
	})

	Describe("runFailed", func() {
		It("notifies on the transition from success to failure", func() {
			next, notifications := push.Evaluate(failed, push.State{LastRunSucceeded: ptr(true)}, all)
			Expect(kinds(notifications)).To(Equal([]push.Kind{push.KindRunFailed}))
			Expect(notifications[0].Body).To(Equal("The scheduled update for Adaptive Momentum failed."))
			Expect(*next.LastRunSucceeded).To(BeFalse())
		})

		It("does not notify again while the portfolio keeps failing", func() {
			_, notifications := push.Evaluate(failed, push.State{LastRunSucceeded: ptr(false)}, all)
			Expect(notifications).To(BeEmpty())
		})

		It("does not notify when no outcome has been recorded yet", func() {
			next, notifications := push.Evaluate(failed, push.State{}, all)
			Expect(notifications).To(BeEmpty())
			Expect(*next.LastRunSucceeded).To(BeFalse())
		})

		It("notifies again after a success in between", func() {
			state, _ := push.Evaluate(failed, push.State{LastRunSucceeded: ptr(true)}, all)
			state, _ = push.Evaluate(succeeded(nil), state, all)
			Expect(*state.LastRunSucceeded).To(BeTrue())
			_, notifications := push.Evaluate(failed, state, all)
			Expect(kinds(notifications)).To(Equal([]push.Kind{push.KindRunFailed}))
		})

		It("leaves allocation state alone on failure", func() {
			state := push.State{LastAllocationID: ptr("p1-aaaa"), LastRunSucceeded: ptr(true)}
			next, _ := push.Evaluate(failed, state, all)
			Expect(*next.LastAllocationID).To(Equal("p1-aaaa"))
		})

		It("respects the preference", func() {
			prefs := all
			prefs.RunFailed = false
			_, notifications := push.Evaluate(failed, push.State{LastRunSucceeded: ptr(true)}, prefs)
			Expect(notifications).To(BeEmpty())
		})
	})

	Describe("upcomingTrades", func() {
		// Friday 2025-05-23's run; the next trading day is Tuesday 2025-05-27.
		withPrediction := func(tradeDate time.Time, trades int) push.RunOutcome {
			outcome := succeeded(allocA)
			outcome.Prediction = &push.PredictionSummary{Date: tradeDate, TradeCount: trades}
			outcome.NextTradingDay = time.Date(2025, 5, 27, 0, 0, 0, 0, time.FixedZone("EDT", -4*3600))
			return outcome
		}
		baseline := push.State{LastAllocationID: ptr("p1-aaaa"), LastAllocationWeights: allocA.Weights}

		It("notifies the evening before a predicted trade date with trades", func() {
			next, notifications := push.Evaluate(withPrediction(date(2025, 5, 27), 3), baseline, all)
			Expect(kinds(notifications)).To(Equal([]push.Kind{push.KindUpcomingTrades}))
			Expect(notifications[0].Body).To(Equal("Adaptive Momentum trades Tuesday: 3 orders"))
			Expect(notifications[0].AllocationID).To(Equal("p1-aaaa"))
			Expect(next.LastUpcomingTradeDate.Format("2006-01-02")).To(Equal("2025-05-27"))
		})

		It("notifies only once per trade date", func() {
			state, _ := push.Evaluate(withPrediction(date(2025, 5, 27), 3), baseline, all)
			_, notifications := push.Evaluate(withPrediction(date(2025, 5, 27), 3), state, all)
			Expect(notifications).To(BeEmpty())
		})

		It("does not notify when the strategy would not trade", func() {
			_, notifications := push.Evaluate(withPrediction(date(2025, 5, 27), 0), baseline, all)
			Expect(notifications).To(BeEmpty())
		})

		It("does not notify when the trade date is further away than the next trading day", func() {
			next, notifications := push.Evaluate(withPrediction(date(2025, 5, 30), 3), baseline, all)
			Expect(notifications).To(BeEmpty())
			Expect(next.LastUpcomingTradeDate).To(BeNil())
		})

		It("does not notify when the calendar could not name the next trading day", func() {
			outcome := withPrediction(date(2025, 5, 27), 3)
			outcome.NextTradingDay = time.Time{}
			_, notifications := push.Evaluate(outcome, baseline, all)
			Expect(notifications).To(BeEmpty())
		})

		It("respects the preference but still records the date", func() {
			prefs := all
			prefs.UpcomingTrades = false
			next, notifications := push.Evaluate(withPrediction(date(2025, 5, 27), 1), baseline, prefs)
			Expect(notifications).To(BeEmpty())
			Expect(next.LastUpcomingTradeDate).NotTo(BeNil())
		})

		It("uses the singular for one order", func() {
			_, notifications := push.Evaluate(withPrediction(date(2025, 5, 27), 1), baseline, all)
			Expect(notifications[0].Body).To(Equal("Adaptive Momentum trades Tuesday: 1 order"))
		})
	})
})
