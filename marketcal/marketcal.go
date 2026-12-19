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

// Package marketcal answers trading-calendar questions -- is a day a trading
// day, when does a strategy's rebalance schedule next fire -- on top of
// pvbt's tradecron and the NYSE holiday calendar loaded into it at startup.
// Every answer is "unknown" (false / ok=false) until that calendar is loaded,
// so callers never act on a day whose trading status cannot be verified.
package marketcal

import (
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/penny-vault/pvbt/tradecron"
)

// NewYork is the exchange timezone all calendar arithmetic is anchored to.
var NewYork = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		return time.UTC
	}
	return loc
}()

// maxCalendarProbe bounds the day-by-day search for the next trading day.
// The longest NYSE closure on record is far shorter than this.
const maxCalendarProbe = 14

var (
	calendarOnce sync.Once
	weekEnd      *tradecron.TradeCron
	monthEnd     *tradecron.TradeCron
	market       *tradecron.MarketStatus

	// strategySchedules caches parsed strategy rebalance specs. A nil value
	// records a spec that failed to parse, so the warning is logged once.
	strategySchedules sync.Map // map[string]*tradecron.TradeCron
)

func buildCalendar() {
	calendarOnce.Do(func() {
		var err error
		if weekEnd, err = tradecron.New("@weekend", tradecron.RegularHours); err != nil {
			log.Error().Err(err).Msg("marketcal: build @weekend schedule")
			return
		}
		if monthEnd, err = tradecron.New("@monthend", tradecron.RegularHours); err != nil {
			log.Error().Err(err).Msg("marketcal: build @monthend schedule")
			return
		}
		market = tradecron.NewMarketStatus(&tradecron.RegularHours)
	})
}

// Ready reports whether the trading calendar can answer questions.
func Ready() bool {
	if !tradecron.HolidaysInitialized() {
		return false
	}
	buildCalendar()
	return market != nil && weekEnd != nil && monthEnd != nil
}

// IsTradingDay reports whether t falls on a trading day.
func IsTradingDay(t time.Time) bool { return Ready() && market.IsMarketDay(t) }

// IsLastTradingDayOfWeek reports whether t is the last trading day of its week.
func IsLastTradingDayOfWeek(t time.Time) bool { return Ready() && weekEnd.IsTradeDay(t) }

// IsLastTradingDayOfMonth reports whether t is the last trading day of its month.
func IsLastTradingDayOfMonth(t time.Time) bool { return Ready() && monthEnd.IsTradeDay(t) }

// NextTradingDay returns midnight (New York) of the first trading day strictly
// after t's New York calendar day.
func NextTradingDay(t time.Time) (time.Time, bool) {
	if !Ready() {
		return time.Time{}, false
	}
	local := t.In(NewYork)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, NewYork)
	for range maxCalendarProbe {
		day = day.AddDate(0, 0, 1)
		// Probe at noon so the market-day check is not confused by the
		// session boundaries at midnight.
		if market.IsMarketDay(day.Add(12 * time.Hour)) {
			return day, true
		}
	}
	return time.Time{}, false
}

// LastTradingDayOfMonth returns midnight (New York) of the last trading day of
// the given month. Like time.Date, it normalizes an out-of-range month.
func LastTradingDayOfMonth(year int, month time.Month) (time.Time, bool) {
	if !Ready() {
		return time.Time{}, false
	}
	day := time.Date(year, month+1, 0, 0, 0, 0, 0, NewYork)
	for range maxCalendarProbe {
		if market.IsMarketDay(day.Add(12 * time.Hour)) {
			return day, true
		}
		day = day.AddDate(0, 0, -1)
	}
	return time.Time{}, false
}

// strategySchedule returns the parsed tradecron for spec, or nil when spec is
// empty or does not parse.
func strategySchedule(spec string) *tradecron.TradeCron {
	if spec == "" {
		return nil
	}
	if cached, ok := strategySchedules.Load(spec); ok {
		parsed, _ := cached.(*tradecron.TradeCron)
		return parsed
	}
	parsed, err := tradecron.New(spec, tradecron.RegularHours)
	if err != nil {
		log.Warn().Err(err).Str("schedule", spec).Msg("marketcal: unparseable strategy schedule")
		parsed = nil
	}
	strategySchedules.Store(spec, parsed)
	return parsed
}

// StrategyFiresOn reports whether a strategy whose rebalance schedule is spec
// rebalances on day t. An empty or unparseable schedule is treated as firing
// every trading day.
func StrategyFiresOn(spec string, t time.Time) bool {
	if !Ready() {
		return false
	}
	parsed := strategySchedule(spec)
	if parsed == nil {
		return market.IsMarketDay(t)
	}
	return parsed.IsTradeDay(t)
}

// NextStrategyTrade returns the next time after now that the strategy's
// rebalance schedule fires. ok is false when the calendar is not loaded or
// the schedule is empty or unparseable.
func NextStrategyTrade(spec string, now time.Time) (time.Time, bool) {
	if !Ready() {
		return time.Time{}, false
	}
	parsed := strategySchedule(spec)
	if parsed == nil {
		return time.Time{}, false
	}
	return parsed.Next(now), true
}
