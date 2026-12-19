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

package portfolio

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"

	"github.com/penny-vault/pv-api/eod"
	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

const (
	defaultReturnSecurities = 12
	maxReturnSecurities     = 50

	// cashTicker is the snapshot's cash bucket.
	cashTicker = "$CASH"
)

// ErrTradingCalendarUnavailable is returned when month-ends cannot be
// determined because the trading calendar is not loaded.
var ErrTradingCalendarUnavailable = errors.New("trading calendar is not loaded")

// SecurityReturns implements GET /portfolios/{slug}/securities/returns.
func (h *Handler) SecurityReturns(c fiber.Ctx) error {
	if h.securityPrices == nil {
		return writeProblem(c, fiber.StatusNotImplemented, "Not Implemented", "security prices not configured")
	}
	slug := string([]byte(c.Params("slug")))
	top := parseReturnSecurities(c.Query("top"))
	return h.readSnapshot(c, func(r SnapshotReader) (any, error) {
		held, err := r.Securities(c.Context(), slug)
		if errors.Is(err, ErrSnapshotNotFound) {
			return nil, errNotFoundSentinel
		}
		if err != nil {
			return nil, err
		}
		return h.securityReturns(c.Context(), held, top)
	})
}

// parseReturnSecurities clamps raw to [1, maxReturnSecurities]; empty or
// non-numeric input yields the default.
func parseReturnSecurities(raw string) int {
	top, err := strconv.Atoi(raw)
	// Atoi saturates a number too large for an int, so it still clamps.
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return defaultReturnSecurities
	}
	return min(max(top, 1), maxReturnSecurities)
}

// securityReturns builds the response for the top securities of held, which
// is in ranked order.
func (h *Handler) securityReturns(ctx context.Context, held *openapi.PortfolioSecuritiesResponse, top int) (*openapi.PortfolioSecurityReturnsResponse, error) {
	securities := distinctSecurities(held.Securities)
	resp := &openapi.PortfolioSecurityReturnsResponse{
		PortfolioSlug:   held.PortfolioSlug,
		TotalSecurities: len(securities),
		Securities:      make([]openapi.SecurityMonthlyReturns, 0, min(top, len(securities))),
	}
	securities = securities[:min(top, len(securities))]

	months, err := completedMonths(portfolioStart(held), held.AsOf.Time)
	if err != nil {
		return nil, err
	}
	if len(months) > 0 {
		resp.AsOf = &openapi_types.Date{Time: months[len(months)-1].calendarEnd}
	}

	figis := make([]string, 0, len(securities))
	for _, security := range securities {
		if security.Figi != nil {
			figis = append(figis, *security.Figi)
		}
	}
	var closesByFigi map[string][]eod.DailyClose
	if len(figis) > 0 && len(months) > 0 {
		if closesByFigi, err = h.securityPrices.DailyCloses(ctx, figis, months[0].priorClose); err != nil {
			return nil, err
		}
	}
	names := h.lookupSecurityNames(ctx, figis)

	for _, security := range securities {
		entry := openapi.SecurityMonthlyReturns{
			Id:      security.Id,
			Ticker:  security.Ticker,
			Returns: monthlyReturns(closesByFigi[security.Id], months),
		}
		if name := names[security.Id]; name != "" {
			entry.Name = &name
		}
		resp.Securities = append(resp.Securities, entry)
	}
	return resp, nil
}

// lookupSecurityNames returns the names of figis. Names are best-effort: a
// missing namer or a lookup failure yields none.
func (h *Handler) lookupSecurityNames(ctx context.Context, figis []string) map[string]string {
	if h.securityNames == nil || len(figis) == 0 {
		return nil
	}
	names, err := h.securityNames.SecurityNames(ctx, figis)
	if err != nil {
		log.Warn().Err(err).Msg("security name lookup failed")
		return nil
	}
	return names
}

// distinctSecurities drops $CASH and keeps the highest-ranked entry of each
// id: a security whose ticker changed is listed once per ticker, and would
// otherwise be returned twice with identical returns.
func distinctSecurities(ranked []openapi.PortfolioSecurity) []openapi.PortfolioSecurity {
	seen := make(map[string]bool, len(ranked))
	distinct := make([]openapi.PortfolioSecurity, 0, len(ranked))
	for _, security := range ranked {
		if security.Ticker == cashTicker || seen[security.Id] {
			continue
		}
		seen[security.Id] = true
		distinct = append(distinct, security)
	}
	return distinct
}

// portfolioStart is the first day the portfolio held anything, cash included.
func portfolioStart(held *openapi.PortfolioSecuritiesResponse) time.Time {
	start := held.AsOf.Time
	for _, security := range held.Securities {
		if security.FirstHeld.Before(start) {
			start = security.FirstHeld.Time
		}
	}
	return start
}

// returnMonth is one calendar month and the closes its return is measured
// between. All dates are UTC midnights, like the dates of eod.DailyClose.
type returnMonth struct {
	calendarEnd time.Time
	priorClose  time.Time
	close       time.Time
}

// completedMonths lists the calendar months that a portfolio running from
// start through end covers in full, oldest first. A month is covered when the
// portfolio started by its first trading day and lasted to its last one.
func completedMonths(start, end time.Time) ([]returnMonth, error) {
	var months []returnMonth
	priorClose, ok := marketcal.LastTradingDayOfMonth(start.Year(), start.Month()-1)
	if !ok {
		return nil, ErrTradingCalendarUnavailable
	}
	for offset := 0; ; offset++ {
		calendarEnd := time.Date(start.Year(), start.Month()+time.Month(offset)+1, 0, 0, 0, 0, 0, time.UTC)
		monthClose, closeKnown := marketcal.LastTradingDayOfMonth(calendarEnd.Year(), calendarEnd.Month())
		firstTradingDay, firstKnown := marketcal.NextTradingDay(priorClose)
		if !closeKnown || !firstKnown {
			return nil, ErrTradingCalendarUnavailable
		}
		if utcDate(monthClose).After(end) {
			return months, nil
		}
		if !start.After(utcDate(firstTradingDay)) {
			months = append(months, returnMonth{
				calendarEnd: calendarEnd,
				priorClose:  utcDate(priorClose),
				close:       utcDate(monthClose),
			})
		}
		priorClose = monthClose
	}
}

// utcDate is the UTC midnight of t's calendar day in its own location.
func utcDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// monthlyReturns computes a security's total return for each of months,
// omitting any month that lacks either of its closes.
func monthlyReturns(closes []eod.DailyClose, months []returnMonth) []openapi.MonthlyReturn {
	returns := make([]openapi.MonthlyReturn, 0, len(months))
	indexByDate := eod.IndexByDate(closes)
	for _, month := range months {
		totalReturn := eod.TotalReturn(closes, indexByDate, month.priorClose, month.close)
		if totalReturn == nil {
			continue
		}
		returns = append(returns, openapi.MonthlyReturn{
			Month:       month.calendarEnd.Format("2006-01"),
			TotalReturn: *totalReturn,
		})
	}
	return returns
}
