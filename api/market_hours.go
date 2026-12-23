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

package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

const (
	// defaultMarketHoursDays is how many days a request without to returns.
	defaultMarketHoursDays = 7
	// maxMarketHoursDays caps the days one request returns.
	maxMarketHoursDays = 366
	// marketOpenMinute and marketCloseMinute bound the regular session, in
	// minutes after midnight in New York.
	marketOpenMinute  = 9*60 + 30
	marketCloseMinute = 16 * 60
)

var (
	errMarketHoursRange = errors.New("from must not be after to")
	errMarketHoursDays  = fmt.Errorf("the range must not hold more than %d days", maxMarketHoursDays)
	errNoMarketHolidays = errors.New("pv-data has no market holidays")
	errNoNextSession    = errors.New("no upcoming market session found")
)

// MarketHoliday is a day the market is closed or closes early.
type MarketHoliday struct {
	Name       string
	Date       time.Time
	EarlyClose bool
	// CloseMinute is when an early close happens, in minutes after midnight
	// in New York. It means nothing for a full closure.
	CloseMinute int
}

// MarketHolidayReader loads the market's holiday calendar.
type MarketHolidayReader interface {
	// MarketHolidays returns every holiday on record, oldest first.
	MarketHolidays(ctx context.Context) ([]MarketHoliday, error)
}

// PVDataMarketHolidays reads the market_holidays view of a pv-data database.
type PVDataMarketHolidays struct {
	Pool *pgxpool.Pool
}

const marketHolidaysSQL = `
SELECT holiday, event_date, early_close, (EXTRACT(EPOCH FROM close_time) / 60)::int
  FROM market_holidays
 WHERE market = 'us'
 ORDER BY event_date`

// MarketHolidays implements MarketHolidayReader.
func (p PVDataMarketHolidays) MarketHolidays(ctx context.Context) ([]MarketHoliday, error) {
	rows, err := p.Pool.Query(ctx, marketHolidaysSQL)
	if err != nil {
		return nil, fmt.Errorf("market holidays: %w", err)
	}
	holidays, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MarketHoliday, error) {
		var holiday MarketHoliday
		err := row.Scan(&holiday.Name, &holiday.Date, &holiday.EarlyClose, &holiday.CloseMinute)
		return holiday, err
	})
	if err != nil {
		return nil, fmt.Errorf("market holidays: %w", err)
	}
	return holidays, nil
}

// RegisterMarketHoursRoutes mounts GET /market-hours. A nil reader responds
// 501. now returns the current time; it is a parameter so tests can fix it.
func RegisterMarketHoursRoutes(r fiber.Router, reader MarketHolidayReader, now func() time.Time) {
	r.Get("/market-hours", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		requestTime := now()
		from, to, err := parseMarketHoursRange(c, requestTime)
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		holidays, err := reader.MarketHolidays(c.Context())
		if err != nil {
			return WriteProblem(c, err)
		}
		hours, err := computeMarketHours(holidays, from, to, requestTime)
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(hours)
	})
}

// parseMarketHoursRange reads the requested dates, as UTC midnights.
func parseMarketHoursRange(c fiber.Ctx, now time.Time) (from, to time.Time, err error) {
	fromParam, err := parseDateParam(c, "from")
	if err != nil {
		return from, to, err
	}
	toParam, err := parseDateParam(c, "to")
	if err != nil {
		return from, to, err
	}
	from = newYorkDate(now)
	if fromParam != nil {
		from = *fromParam
	}
	to = from.AddDate(0, 0, defaultMarketHoursDays-1)
	if toParam != nil {
		to = *toParam
	}
	if from.After(to) {
		return from, to, errMarketHoursRange
	}
	if to.After(from.AddDate(0, 0, maxMarketHoursDays-1)) {
		return from, to, errMarketHoursDays
	}
	return from, to, nil
}

// newYorkDate is the calendar date of instant in New York, as a UTC midnight.
func newYorkDate(instant time.Time) time.Time {
	local := instant.In(marketcal.NewYork)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

// computeMarketHours builds the response. holidays must be oldest first.
//
// An empty calendar is an error: without it, every holiday would be reported
// as a trading day.
func computeMarketHours(holidays []MarketHoliday, from, to, now time.Time) (openapi.MarketHours, error) {
	if len(holidays) == 0 {
		return openapi.MarketHours{}, errNoMarketHolidays
	}
	holidayByDate := make(map[string]MarketHoliday, len(holidays))
	for _, holiday := range holidays {
		holidayByDate[holiday.Date.Format(time.DateOnly)] = holiday
	}

	hours := openapi.MarketHours{
		AsOf:     now.UTC(),
		Timezone: marketcal.NewYork.String(),
		Days:     []openapi.MarketDay{},
	}
	hours.HolidaysKnown.From = openapi_types.Date{Time: holidays[0].Date}
	hours.HolidaysKnown.To = openapi_types.Date{Time: holidays[len(holidays)-1].Date}
	for date := from; !date.After(to); date = date.AddDate(0, 0, 1) {
		hours.Days = append(hours.Days, marketDay(date, holidayByDate))
	}

	today := newYorkDate(now)
	for offset := range marketCalendarProbe {
		day := marketDay(today.AddDate(0, 0, offset), holidayByDate)
		if day.Open == nil || day.Close == nil {
			continue
		}
		if hours.NextClose.IsZero() && day.Close.After(now) {
			hours.NextClose = *day.Close
			hours.IsOpen = !day.Open.After(now)
		}
		if day.Open.After(now) {
			hours.NextOpen = *day.Open
			return hours, nil
		}
	}
	return openapi.MarketHours{}, errNoNextSession
}

// marketDay is the regular session of date, a UTC midnight.
func marketDay(date time.Time, holidayByDate map[string]MarketHoliday) openapi.MarketDay {
	day := openapi.MarketDay{Date: openapi_types.Date{Time: date}, Status: openapi.MarketDayOpen}
	closeMinute := marketCloseMinute
	holiday, isHoliday := holidayByDate[date.Format(time.DateOnly)]
	if isHoliday {
		day.Holiday = &holiday.Name
	}
	switch {
	case date.Weekday() == time.Saturday, date.Weekday() == time.Sunday, isHoliday && !holiday.EarlyClose:
		day.Status = openapi.MarketDayClosed
		return day
	case isHoliday:
		day.Status = openapi.MarketDayEarlyClose
		closeMinute = holiday.CloseMinute
	}
	opens, closes := newYorkMinute(date, marketOpenMinute), newYorkMinute(date, closeMinute)
	day.Open, day.Close = &opens, &closes
	return day
}

// newYorkMinute is the instant New York clocks show minute minutes after
// midnight on date.
func newYorkMinute(date time.Time, minute int) time.Time {
	return time.Date(date.Year(), date.Month(), date.Day(), 0, minute, 0, 0, marketcal.NewYork).UTC()
}
