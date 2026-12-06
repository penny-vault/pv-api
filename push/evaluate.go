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

package push

import (
	"fmt"
	"time"

	"github.com/penny-vault/pv-api/snapshot"
)

// AllocationSummary is the part of a target allocation the worker tracks.
type AllocationSummary struct {
	ID      string
	Weights map[string]int64 // canonical weights, see snapshot.TargetAllocation
}

// PredictionSummary is the part of a snapshot's next-trade prediction the
// worker needs.
type PredictionSummary struct {
	Date       time.Time // date only
	TradeCount int
}

// RunOutcome is everything the worker learned about one completed run.
type RunOutcome struct {
	Success       bool
	PortfolioName string
	PortfolioSlug string
	Allocation    *AllocationSummary // nil when the snapshot has none
	Prediction    *PredictionSummary // nil when the snapshot has none
	// NextTradingDay is the first trading day after the run's New York
	// date; zero when the calendar could not say.
	NextTradingDay time.Time
}

// Evaluate decides which notifications a completed scheduled run produces
// and the state to record afterwards. It is pure: no I/O, no clock.
//
//   - runFailed is sent only on the transition from a successful run to a
//     failed one, so a portfolio that stays broken alerts once.
//   - allocationChanged is sent when the allocation id differs from the
//     last recorded one. A first id, or one whose source/version prefix
//     differs, only records a new baseline.
//   - upcomingTrades is sent once per trade date, on the run the evening
//     before a predicted trade date that has trades.
//
// State advances whether or not a preference is on, so turning a
// preference back on never replays an old event.
func Evaluate(outcome RunOutcome, state State, prefs Preferences) (State, []Notification) {
	if !outcome.Success {
		return evaluateFailure(outcome, state, prefs)
	}
	state.LastRunSucceeded = boolPtr(true)

	var notifications []Notification
	state, notifications = evaluateAllocation(outcome, state, prefs, notifications)
	state, notifications = evaluateUpcomingTrades(outcome, state, prefs, notifications)
	return state, notifications
}

// evaluateFailure handles a failed run: notify only on the transition from
// success, and leave the allocation state alone.
func evaluateFailure(outcome RunOutcome, state State, prefs Preferences) (State, []Notification) {
	var notifications []Notification
	if state.LastRunSucceeded != nil && *state.LastRunSucceeded && prefs.RunFailed {
		notifications = append(notifications, Notification{
			Kind:          KindRunFailed,
			PortfolioSlug: outcome.PortfolioSlug,
			Title:         outcome.PortfolioName,
			Body:          fmt.Sprintf("The scheduled update for %s failed.", outcome.PortfolioName),
		})
	}
	state.LastRunSucceeded = boolPtr(false)
	return state, notifications
}

// evaluateAllocation records the run's allocation and notifies when it
// replaced a different allocation of the same source and version.
func evaluateAllocation(outcome RunOutcome, state State, prefs Preferences, notifications []Notification) (State, []Notification) {
	alloc := outcome.Allocation
	if alloc == nil {
		return state, notifications
	}
	previous := state.LastAllocationID
	changed := previous != nil && *previous != alloc.ID &&
		snapshot.AllocationIDPrefix(*previous) == snapshot.AllocationIDPrefix(alloc.ID)
	if changed && prefs.AllocationChanged {
		count := changedPositions(state.LastAllocationWeights, alloc.Weights)
		notifications = append(notifications, Notification{
			Kind:          KindAllocationChanged,
			PortfolioSlug: outcome.PortfolioSlug,
			Title:         outcome.PortfolioName,
			Body: fmt.Sprintf("New allocation for %s: %s", outcome.PortfolioName,
				plural(count, "position changes", "positions change")),
			AllocationID: alloc.ID,
		})
	}
	id := alloc.ID
	state.LastAllocationID = &id
	state.LastAllocationWeights = alloc.Weights
	return state, notifications
}

// evaluateUpcomingTrades notifies once per trade date, on the run the
// evening before a predicted trade date that has trades.
func evaluateUpcomingTrades(outcome RunOutcome, state State, prefs Preferences, notifications []Notification) (State, []Notification) {
	prediction := outcome.Prediction
	if prediction == nil || prediction.TradeCount == 0 || outcome.NextTradingDay.IsZero() ||
		!sameDate(prediction.Date, outcome.NextTradingDay) {
		return state, notifications
	}
	if state.LastUpcomingTradeDate != nil && sameDate(*state.LastUpcomingTradeDate, prediction.Date) {
		return state, notifications
	}
	if prefs.UpcomingTrades {
		allocationID := ""
		if outcome.Allocation != nil {
			allocationID = outcome.Allocation.ID
		}
		notifications = append(notifications, Notification{
			Kind:          KindUpcomingTrades,
			PortfolioSlug: outcome.PortfolioSlug,
			Title:         outcome.PortfolioName,
			Body: fmt.Sprintf("%s trades %s: %s", outcome.PortfolioName,
				prediction.Date.Format("Monday"), plural(prediction.TradeCount, "order", "orders")),
			AllocationID: allocationID,
		})
	}
	tradeDate := prediction.Date
	state.LastUpcomingTradeDate = &tradeDate
	return state, notifications
}

// changedPositions counts tickers that were added, removed, or whose
// canonical weight changed.
func changedPositions(previous, current map[string]int64) int {
	count := 0
	for ticker, weight := range current {
		if prior, ok := previous[ticker]; !ok || prior != weight {
			count++
		}
	}
	for ticker := range previous {
		if _, ok := current[ticker]; !ok {
			count++
		}
	}
	return count
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, pluralForm)
}

// sameDate compares calendar dates, ignoring time and location.
func sameDate(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func boolPtr(v bool) *bool { return &v }
