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

package alert

import (
	"time"

	"github.com/penny-vault/pv-api/marketcal"
)

// isDue reports whether alert a should be sent for a run completing at now.
// strategySchedule is the portfolio's rebalance schedule, used by the
// scheduled_run ("every run") cadence. A second send is suppressed once an
// alert has already gone out for the current ET day. Daily runs fire at 8 PM
// America/New_York, so the dedup is done in that zone -- in UTC the date has
// already rolled over and the cadence checks would land on the wrong day.
func isDue(a Alert, strategySchedule string, now time.Time) bool {
	nowET := now.In(marketcal.NewYork)

	switch a.Frequency {
	case FrequencyScheduledRun:
		if !marketcal.StrategyFiresOn(strategySchedule, nowET) {
			return false
		}
	case FrequencyDaily:
		if !marketcal.IsTradingDay(nowET) {
			return false
		}
	case FrequencyWeekly:
		if !marketcal.IsLastTradingDayOfWeek(nowET) {
			return false
		}
	case FrequencyMonthly:
		if !marketcal.IsLastTradingDayOfMonth(nowET) {
			return false
		}
	default:
		return false
	}

	if a.LastSentAt == nil {
		return true
	}
	today := time.Date(nowET.Year(), nowET.Month(), nowET.Day(), 0, 0, 0, 0, marketcal.NewYork)
	last := a.LastSentAt.In(marketcal.NewYork)
	lastDay := time.Date(last.Year(), last.Month(), last.Day(), 0, 0, 0, 0, marketcal.NewYork)
	return today.After(lastDay)
}
