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
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/sync/singleflight"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

const (
	// defaultMarketYears is how many complete calendar years a group
	// returns when the request does not say.
	defaultMarketYears = 9
	// maxMarketYears caps the complete calendar years one request returns.
	// The cache always holds this many.
	maxMarketYears = 30
	// marketRefreshHour is the New York hour by which pv-data has reliably
	// loaded a trading day's closes.
	marketRefreshHour = 21
	// lateMarketDataRetry is how long figures are cached when the day's
	// closes should have been loaded but are not there yet.
	lateMarketDataRetry = 15 * time.Minute
	// marketLoadTimeout bounds one load of a group's prices. The load is
	// shared by every request waiting on it, so it does not follow any one
	// request's context.
	marketLoadTimeout = 2 * time.Minute
	// treasury10YearSeries is FRED's 10-year Treasury constant-maturity yield.
	treasury10YearSeries = "DGS10"
	// marketCalendarProbe bounds the day-by-day search for a trading day.
	marketCalendarProbe = 15
)

// DailyClose is one end-of-day row for a security.
type DailyClose struct {
	Date        time.Time
	Close       float64
	Dividend    float64
	SplitFactor float64
}

// IndicatorObservation is one value of an economic indicator series.
type IndicatorObservation struct {
	Date  time.Time
	Value float64
}

// MarketDataReader loads what the Markets endpoints compute from.
type MarketDataReader interface {
	// DailyCloses returns, for each FIGI with rows, every row dated on or
	// after from, oldest first.
	DailyCloses(ctx context.Context, figis []string, from time.Time) (map[string][]DailyClose, error)
	// IndicatorSeries returns every observation of series dated on or after
	// from, oldest first.
	IndicatorSeries(ctx context.Context, series string, from time.Time) ([]IndicatorObservation, error)
}

// PVDataMarkets reads the eod and economic_indicators views of a pv-data
// database.
type PVDataMarkets struct {
	Pool *pgxpool.Pool
}

const marketDailyClosesSQL = `
SELECT composite_figi::text, event_date, close::float8, dividend::float8, split_factor::float8
  FROM eod
 WHERE composite_figi = ANY($1) AND event_date >= $2
 ORDER BY composite_figi, event_date`

// FRED values are stored as REAL; going through numeric keeps 4.84 from
// becoming 4.840000152587891.
const marketIndicatorSQL = `
SELECT event_date, value::numeric::float8
  FROM economic_indicators
 WHERE series = $1 AND event_date >= $2
 ORDER BY event_date`

// DailyCloses implements MarketDataReader.
func (m PVDataMarkets) DailyCloses(ctx context.Context, figis []string, from time.Time) (map[string][]DailyClose, error) {
	rows, err := m.Pool.Query(ctx, marketDailyClosesSQL, figis, from)
	if err != nil {
		return nil, fmt.Errorf("market daily closes: %w", err)
	}
	defer rows.Close()
	closesByFigi := make(map[string][]DailyClose, len(figis))
	for rows.Next() {
		var (
			figi       string
			dailyClose DailyClose
		)
		if err := rows.Scan(&figi, &dailyClose.Date, &dailyClose.Close, &dailyClose.Dividend, &dailyClose.SplitFactor); err != nil {
			return nil, fmt.Errorf("market daily closes scan: %w", err)
		}
		closesByFigi[figi] = append(closesByFigi[figi], dailyClose)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("market daily closes: %w", err)
	}
	return closesByFigi, nil
}

// IndicatorSeries implements MarketDataReader.
func (m PVDataMarkets) IndicatorSeries(ctx context.Context, series string, from time.Time) ([]IndicatorObservation, error) {
	rows, err := m.Pool.Query(ctx, marketIndicatorSQL, series, from)
	if err != nil {
		return nil, fmt.Errorf("market indicator %s: %w", series, err)
	}
	observations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (IndicatorObservation, error) {
		var observation IndicatorObservation
		err := row.Scan(&observation.Date, &observation.Value)
		return observation, err
	})
	if err != nil {
		return nil, fmt.Errorf("market indicator %s: %w", series, err)
	}
	return observations, nil
}

// MarketRoutesConfig configures the Markets endpoints.
type MarketRoutesConfig struct {
	// Groups are the groups served, in display order.
	Groups []MarketGroup
	// Reader loads prices; a nil Reader makes GET /markets/{group} respond 501.
	Reader MarketDataReader
	// Now returns the current time; it is a field so tests can fix it.
	Now func() time.Time
}

// RegisterMarketRoutes mounts GET /markets and GET /markets/:group.
func RegisterMarketRoutes(r fiber.Router, conf MarketRoutesConfig) {
	groupsByID := make(map[string]MarketGroup, len(conf.Groups))
	for _, group := range conf.Groups {
		groupsByID[group.ID] = group
	}
	summaries := marketGroupSummaries(conf.Groups)
	cache := &marketReturnsCache{
		reader:  conf.Reader,
		now:     conf.Now,
		entries: make(map[string]cachedMarketReturns, len(conf.Groups)),
	}

	r.Get("/markets", func(c fiber.Ctx) error {
		return c.JSON(summaries)
	})

	r.Get("/markets/:group", func(c fiber.Ctx) error {
		if conf.Reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		// Copy off the fiber buffer: it is reused once the handler returns.
		groupID := strings.Clone(c.Params("group"))
		group, known := groupsByID[groupID]
		if !known {
			return WriteProblemWithDetail(c, ErrNotFound, fmt.Sprintf("no market group %q", groupID))
		}
		years := defaultMarketYears
		if yearsParam := c.Query("years"); yearsParam != "" {
			parsed, err := strconv.Atoi(yearsParam)
			if err != nil || parsed < 1 || parsed > maxMarketYears {
				return WriteProblemWithDetail(c, ErrInvalidParams,
					fmt.Sprintf("years must be a whole number from 1 to %d", maxMarketYears))
			}
			years = parsed
		}

		cached, err := cache.get(c.Context(), group)
		if err != nil {
			return WriteProblem(c, err)
		}
		maxAge := max(int(math.Ceil(cached.expires.Sub(conf.Now()).Seconds())), 0)
		c.Set(fiber.HeaderCacheControl, fmt.Sprintf("private, max-age=%d", maxAge))
		return c.JSON(lastMarketYears(cached.returns, years))
	})
}

// marketGroupSummaries lists the groups with the member that opens each.
func marketGroupSummaries(groups []MarketGroup) []openapi.MarketGroupSummary {
	summaries := make([]openapi.MarketGroupSummary, 0, len(groups))
	for _, group := range groups {
		summary := openapi.MarketGroupSummary{Id: group.ID, Name: group.Name}
		for _, parent := range groups {
			for _, member := range parent.Members {
				if member.Opens == group.ID {
					summary.OpenedFrom = &struct {
						Group  string `json:"group"`
						Member string `json:"member"`
					}{Group: parent.ID, Member: member.ID}
				}
			}
		}
		summaries = append(summaries, summary)
	}
	return summaries
}

// lastMarketYears keeps the last years complete calendar years and the year
// to date. The cached value is shared, so its slices are not modified.
func lastMarketYears(returns openapi.MarketGroupReturns, years int) openapi.MarketGroupReturns {
	if drop := len(returns.Periods) - (years + 1); drop > 0 {
		returns.Periods = returns.Periods[drop:]
	}
	return returns
}

// cachedMarketReturns is a group's figures and when they may change.
type cachedMarketReturns struct {
	returns openapi.MarketGroupReturns
	expires time.Time
}

// marketReturnsCache holds each group's figures, for the maximum history,
// until pv-data's next daily load. Concurrent misses share one load.
type marketReturnsCache struct {
	reader  MarketDataReader
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]cachedMarketReturns
	loads   singleflight.Group
}

func (cache *marketReturnsCache) get(ctx context.Context, group MarketGroup) (cachedMarketReturns, error) {
	cache.mu.Lock()
	entry, found := cache.entries[group.ID]
	cache.mu.Unlock()
	if found && cache.now().Before(entry.expires) {
		return entry, nil
	}

	loaded, err, _ := cache.loads.Do(group.ID, func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), marketLoadTimeout)
		defer cancel()
		now := cache.now()
		returns, err := loadMarketReturns(loadCtx, cache.reader, group, now)
		if err != nil {
			return cachedMarketReturns{}, err
		}
		var asOf *time.Time
		if returns.AsOf != nil {
			asOf = &returns.AsOf.Time
		}
		fresh := cachedMarketReturns{returns: returns, expires: marketCacheExpiry(now, asOf)}
		cache.mu.Lock()
		cache.entries[group.ID] = fresh
		cache.mu.Unlock()
		return fresh, nil
	})
	if err != nil {
		return cachedMarketReturns{}, err
	}
	return loaded.(cachedMarketReturns), nil
}

// loadMarketReturns reads a group's prices, and the 10-year Treasury yield
// if the group carries it, and computes its periods for the maximum history.
func loadMarketReturns(ctx context.Context, reader MarketDataReader, group MarketGroup, now time.Time) (openapi.MarketGroupReturns, error) {
	currentYear := now.In(marketcal.NewYork).Year()
	firstYear := currentYear - maxMarketYears
	// The first year's return starts from the year before's last close.
	from := time.Date(firstYear-1, time.January, 1, 0, 0, 0, 0, time.UTC)

	figis := make([]string, 0, len(group.Members))
	for _, member := range group.Members {
		figis = append(figis, member.CompositeFigi)
	}
	closesByFigi, err := reader.DailyCloses(ctx, figis, from)
	if err != nil {
		return openapi.MarketGroupReturns{}, err
	}
	returns := computeMarketReturns(group, closesByFigi, currentYear, maxMarketYears)

	if group.Treasury10Year {
		yieldsFrom := time.Date(currentYear-1, time.January, 1, 0, 0, 0, 0, time.UTC)
		observations, err := reader.IndicatorSeries(ctx, treasury10YearSeries, yieldsFrom)
		if err != nil {
			return openapi.MarketGroupReturns{}, err
		}
		returns.Treasury10Year = treasuryYield(observations, currentYear)
	}
	return returns, nil
}

// computeMarketReturns builds a group's response: years complete calendar
// years before currentYear, oldest first, then currentYear's year to date.
//
// A period runs from the group's last close of the prior year to its last
// close in the period: "the group's last close" is the latest date any
// member has a row, so no trading calendar is needed. A member's return is
// null unless it has a close on both of those dates.
func computeMarketReturns(group MarketGroup, closesByFigi map[string][]DailyClose, currentYear, years int) openapi.MarketGroupReturns {
	prices := indexGroupCloses(group, closesByFigi, currentYear)
	returns := openapi.MarketGroupReturns{
		Id:      group.ID,
		Name:    group.Name,
		AsOf:    prices.latestClose(currentYear, years),
		Members: apiMarketMembers(group),
		Periods: make([]openapi.MarketPeriod, 0, years+1),
	}
	for year := currentYear - years; year <= currentYear; year++ {
		returns.Periods = append(returns.Periods, prices.period(group, year, year == currentYear))
	}
	return returns
}

// apiMarketMembers lists a group's members in the response's form.
func apiMarketMembers(group MarketGroup) []openapi.MarketMember {
	members := make([]openapi.MarketMember, 0, len(group.Members))
	for _, member := range group.Members {
		apiMember := openapi.MarketMember{
			Id:            member.ID,
			Name:          member.Name,
			Ticker:        member.Ticker,
			CompositeFigi: member.CompositeFigi,
		}
		if member.Opens != "" {
			opens := member.Opens
			apiMember.Opens = &opens
		}
		members = append(members, apiMember)
	}
	return members
}

// groupCloses is a group's daily closes with the lookups periods need.
type groupCloses struct {
	closesByFigi map[string][]DailyClose
	// rowIndexByDate maps each member's FIGI to its row index by date.
	rowIndexByDate map[string]map[time.Time]int
	// lastCloseOfYear is each year's latest close date across the group.
	lastCloseOfYear map[int]time.Time
}

// indexGroupCloses indexes the group's closes, ignoring rows after
// currentYear.
func indexGroupCloses(group MarketGroup, closesByFigi map[string][]DailyClose, currentYear int) groupCloses {
	prices := groupCloses{
		closesByFigi:    closesByFigi,
		rowIndexByDate:  make(map[string]map[time.Time]int, len(group.Members)),
		lastCloseOfYear: make(map[int]time.Time),
	}
	for _, member := range group.Members {
		closes := closesByFigi[member.CompositeFigi]
		indexByDate := make(map[time.Time]int, len(closes))
		for index, dailyClose := range closes {
			year := dailyClose.Date.Year()
			if year > currentYear {
				continue
			}
			indexByDate[dailyClose.Date] = index
			if dailyClose.Date.After(prices.lastCloseOfYear[year]) {
				prices.lastCloseOfYear[year] = dailyClose.Date
			}
		}
		prices.rowIndexByDate[member.CompositeFigi] = indexByDate
	}
	return prices
}

// latestClose is the group's most recent close: this year's last, or, when
// there is none yet (early January), the latest of an earlier year.
func (prices groupCloses) latestClose(currentYear, years int) *openapi_types.Date {
	for year := currentYear; year >= currentYear-years-1; year-- {
		if asOf, found := prices.lastCloseOfYear[year]; found {
			return &openapi_types.Date{Time: asOf}
		}
	}
	return nil
}

// period computes one calendar year, or the year to date, ranked.
func (prices groupCloses) period(group MarketGroup, year int, yearToDate bool) openapi.MarketPeriod {
	period := openapi.MarketPeriod{
		Label:   strconv.Itoa(year),
		Kind:    openapi.MarketPeriodCalendarYear,
		Returns: make([]openapi.MarketMemberReturn, 0, len(group.Members)),
	}
	if yearToDate {
		period.Label = "YTD"
		period.Kind = openapi.MarketPeriodYearToDate
	}
	startDate, hasStart := prices.lastCloseOfYear[year-1]
	endDate, hasEnd := prices.lastCloseOfYear[year]
	if hasStart {
		period.StartDate = &openapi_types.Date{Time: startDate}
	}
	if hasEnd {
		period.EndDate = &openapi_types.Date{Time: endDate}
	}
	for _, member := range group.Members {
		memberReturn := openapi.MarketMemberReturn{Member: member.ID}
		if hasStart && hasEnd {
			memberReturn.TotalReturn = memberTotalReturn(
				prices.closesByFigi[member.CompositeFigi], prices.rowIndexByDate[member.CompositeFigi], startDate, endDate)
		}
		period.Returns = append(period.Returns, memberReturn)
	}
	rankMarketReturns(period.Returns)
	return period
}

// memberTotalReturn compounds a member's daily growth from its close on
// startDate to its close on endDate. Each day grows by
// splitFactor * (close + dividend) / previous close: the dividend is
// reinvested at the ex-date's close and, like pvbt's simulated broker, is
// per post-split share. It is nil when either close is missing or a close
// is not positive.
func memberTotalReturn(closes []DailyClose, indexByDate map[time.Time]int, startDate, endDate time.Time) *float64 {
	startIndex, hasStart := indexByDate[startDate]
	endIndex, hasEnd := indexByDate[endDate]
	if !hasStart || !hasEnd {
		return nil
	}
	growth := 1.0
	for index := startIndex + 1; index <= endIndex; index++ {
		previousClose := closes[index-1].Close
		if previousClose <= 0 || closes[index].Close <= 0 {
			return nil
		}
		day := closes[index]
		growth *= day.SplitFactor * (day.Close + day.Dividend) / previousClose
	}
	totalReturn := growth - 1
	return &totalReturn
}

// rankMarketReturns orders returns best first with nulls last; ties keep
// the members' display order.
func rankMarketReturns(returns []openapi.MarketMemberReturn) {
	sort.SliceStable(returns, func(left, right int) bool {
		leftReturn, rightReturn := returns[left].TotalReturn, returns[right].TotalReturn
		switch {
		case leftReturn == nil:
			return false
		case rightReturn == nil:
			return true
		default:
			return *leftReturn > *rightReturn
		}
	})
}

// treasuryYield reports the latest DGS10 value of currentYear and the last
// one before it. FRED quotes percents; the response uses fractions. It is
// nil unless both values exist.
func treasuryYield(observations []IndicatorObservation, currentYear int) *openapi.TreasuryYield {
	var latest, priorYearEnd *IndicatorObservation
	for index := range observations {
		observation := &observations[index]
		if observation.Date.Year() < currentYear {
			priorYearEnd = observation
		} else if observation.Date.Year() == currentYear {
			latest = observation
		}
	}
	if latest == nil || priorYearEnd == nil {
		return nil
	}
	percentToFraction := func(observation *IndicatorObservation) openapi.TreasuryYieldObservation {
		// Rounding to a hundredth of a basis point keeps 4.84 at 0.0484
		// rather than 0.048399999999999999.
		return openapi.TreasuryYieldObservation{
			Date:  openapi_types.Date{Time: observation.Date},
			Value: math.Round(observation.Value*10000) / 1000000,
		}
	}
	return &openapi.TreasuryYield{
		Latest:       percentToFraction(latest),
		PriorYearEnd: percentToFraction(priorYearEnd),
		ChangeBps:    int(math.Round((latest.Value - priorYearEnd.Value) * 100)),
	}
}

// marketCacheExpiry is when figures loaded at now may change: pv-data's
// next reliable load, at marketRefreshHour New York time on a trading day.
// If the latest close that should already be loaded is missing, the figures
// are retried after lateMarketDataRetry instead.
func marketCacheExpiry(now time.Time, asOf *time.Time) time.Time {
	nextRefresh := nextMarketRefresh(now)
	expectedClose, known := latestReliableClose(now)
	if known && (asOf == nil || asOf.Before(expectedClose)) {
		if retry := now.Add(lateMarketDataRetry); retry.Before(nextRefresh) {
			return retry
		}
	}
	return nextRefresh
}

// nextMarketRefresh is the first trading day's refresh time after now.
func nextMarketRefresh(now time.Time) time.Time {
	local := now.In(marketcal.NewYork)
	for offset := range marketCalendarProbe {
		day := time.Date(local.Year(), local.Month(), local.Day()+offset, 0, 0, 0, 0, marketcal.NewYork)
		refresh := time.Date(day.Year(), day.Month(), day.Day(), marketRefreshHour, 0, 0, 0, marketcal.NewYork)
		if isMarketDay(day) && refresh.After(now) {
			return refresh
		}
	}
	return now.Add(time.Hour)
}

// latestReliableClose is the date of the latest close pv-data should have
// loaded by now, as a UTC midnight like the dates read from pv-data.
func latestReliableClose(now time.Time) (time.Time, bool) {
	local := now.In(marketcal.NewYork)
	for offset := range marketCalendarProbe {
		day := time.Date(local.Year(), local.Month(), local.Day()-offset, 0, 0, 0, 0, marketcal.NewYork)
		refresh := time.Date(day.Year(), day.Month(), day.Day(), marketRefreshHour, 0, 0, 0, marketcal.NewYork)
		if isMarketDay(day) && !now.Before(refresh) {
			return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC), true
		}
	}
	return time.Time{}, false
}

// isMarketDay reports whether the New York day starting at midnight is a
// trading day. Until the trading calendar is loaded, weekdays count.
func isMarketDay(midnight time.Time) bool {
	if marketcal.Ready() {
		return marketcal.IsTradingDay(midnight.Add(12 * time.Hour))
	}
	weekday := midnight.Weekday()
	return weekday != time.Saturday && weekday != time.Sunday
}
