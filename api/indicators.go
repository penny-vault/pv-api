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
	"math"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

const (
	// defaultIndicatorYears is how many years of observations a request
	// without from returns.
	defaultIndicatorYears = 10
	// maxFrequentIndicatorYears caps the years of observations one request
	// returns for a daily or weekly series. Others have no cap.
	maxFrequentIndicatorYears = 30
	// emptyIndicatorRetry is how long a series without rows is cached, so its
	// first rows are served soon after pv-data loads them.
	emptyIndicatorRetry = 15 * time.Minute
)

var (
	errIndicatorRange = errors.New("from must not be after to")
	errIndicatorYears = fmt.Errorf("the range must not exceed %d years for a daily or weekly series", maxFrequentIndicatorYears)
)

// IndicatorObservation is one value of an economic indicator series.
type IndicatorObservation struct {
	Date  time.Time
	Value float64
}

// IndicatorReader loads economic indicators.
type IndicatorReader interface {
	// IndicatorSeries returns every observation of series dated on or after
	// from, oldest first.
	IndicatorSeries(ctx context.Context, series string, from time.Time) ([]IndicatorObservation, error)
}

// IndicatorRoutesConfig configures the indicator endpoints.
type IndicatorRoutesConfig struct {
	// Indicators are the indicators served, in display order.
	Indicators []Indicator
	// Reader loads observations; a nil Reader makes the endpoints respond 501.
	Reader IndicatorReader
	// Now returns the current time; it is a field so tests can fix it.
	Now func() time.Time
}

// RegisterIndicatorRoutes mounts GET /indicators and GET /indicators/:series.
func RegisterIndicatorRoutes(r fiber.Router, conf IndicatorRoutesConfig) {
	indicatorBySeries := make(map[string]Indicator, len(conf.Indicators))
	for _, indicator := range conf.Indicators {
		indicatorBySeries[indicator.Series] = indicator
	}
	// Each series is cached with its full history, which serves both routes.
	cache := newRefreshCache[[]IndicatorObservation](conf.Now)
	observationsOf := func(ctx context.Context, series string) (cachedValue[[]IndicatorObservation], error) {
		return cache.get(ctx, series, func(ctx context.Context, now time.Time) (cachedValue[[]IndicatorObservation], error) {
			observations, err := conf.Reader.IndicatorSeries(ctx, series, time.Time{})
			if err != nil {
				return cachedValue[[]IndicatorObservation]{}, err
			}
			return cachedValue[[]IndicatorObservation]{
				value:   observations,
				expires: indicatorCacheExpiry(now, len(observations) == 0),
			}, nil
		})
	}

	r.Get("/indicators", func(c fiber.Ctx) error {
		if conf.Reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		summaries := make([]openapi.Indicator, 0, len(conf.Indicators))
		expires := nextMarketRefresh(conf.Now())
		for _, indicator := range conf.Indicators {
			cached, err := observationsOf(c.Context(), indicator.Series)
			if err != nil {
				return WriteProblem(c, err)
			}
			if cached.expires.Before(expires) {
				expires = cached.expires
			}
			summaries = append(summaries, summarizeIndicator(indicator, cached.value))
		}
		setCacheUntil(c, expires, conf.Now())
		return c.JSON(summaries)
	})

	r.Get("/indicators/:series", func(c fiber.Ctx) error {
		if conf.Reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		// Copy off the fiber buffer: it is reused once the handler returns.
		series := strings.Clone(c.Params("series"))
		indicator, listed := indicatorBySeries[series]
		if !listed {
			return WriteProblemWithDetail(c, ErrNotFound, fmt.Sprintf("no indicator %q", series))
		}
		from, to, err := parseIndicatorRange(c, indicator.Frequency, conf.Now())
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		cached, err := observationsOf(c.Context(), series)
		if err != nil {
			return WriteProblem(c, err)
		}
		setCacheUntil(c, cached.expires, conf.Now())
		return c.JSON(indicatorHistory(indicator, cached.value, from, to))
	})
}

// indicatorCacheExpiry is when a series loaded at now may change: at the same
// daily refresh as the Markets figures, or sooner if it has no rows yet.
func indicatorCacheExpiry(now time.Time, empty bool) time.Time {
	nextRefresh := nextMarketRefresh(now)
	if retry := now.Add(emptyIndicatorRetry); empty && retry.Before(nextRefresh) {
		return retry
	}
	return nextRefresh
}

// parseIndicatorRange reads the requested dates, as UTC midnights.
func parseIndicatorRange(c fiber.Ctx, frequency openapi.IndicatorFrequency, now time.Time) (from, to time.Time, err error) {
	fromParam, err := parseDateParam(c, "from")
	if err != nil {
		return from, to, err
	}
	toParam, err := parseDateParam(c, "to")
	if err != nil {
		return from, to, err
	}
	to = newYorkDate(now)
	if toParam != nil {
		to = *toParam
	}
	from = to.AddDate(-defaultIndicatorYears, 0, 0)
	if fromParam != nil {
		from = *fromParam
	}
	if from.After(to) {
		return from, to, errIndicatorRange
	}
	frequent := frequency == openapi.IndicatorDaily || frequency == openapi.IndicatorWeekly
	if frequent && from.Before(to.AddDate(-maxFrequentIndicatorYears, 0, 0)) {
		return from, to, errIndicatorYears
	}
	return from, to, nil
}

// summarizeIndicator describes indicator and its latest value. observations
// must be its full history, oldest first.
func summarizeIndicator(indicator Indicator, observations []IndicatorObservation) openapi.Indicator {
	summary := openapi.Indicator{
		Series:             indicator.Series,
		Name:               indicator.Name,
		Units:              indicator.Units,
		Frequency:          indicator.Frequency,
		SeasonallyAdjusted: indicator.SeasonallyAdjusted,
	}
	if len(observations) > 0 {
		latest := observations[len(observations)-1]
		summary.LatestValue = &latest.Value
		summary.LatestDate = &openapi_types.Date{Time: latest.Date}
	}
	if indicator.PriceIndex {
		summary.Changes = &openapi.IndicatorChanges{
			TwelveMonth:      annualizedChange(observations, 1),
			ThreeYearAverage: annualizedChange(observations, 3),
		}
	}
	return summary
}

// annualizedChange is the yearly change to the latest observation from the
// one for the same calendar month years earlier, as a fraction. It is nil
// when that month has no observation.
func annualizedChange(observations []IndicatorObservation, years int) *float64 {
	if len(observations) == 0 {
		return nil
	}
	latest := observations[len(observations)-1]
	for _, earlier := range observations {
		if earlier.Date.Year() == latest.Date.Year()-years && earlier.Date.Month() == latest.Date.Month() {
			if earlier.Value <= 0 {
				return nil
			}
			change := math.Pow(latest.Value/earlier.Value, 1/float64(years)) - 1
			return &change
		}
	}
	return nil
}

// indicatorHistory is indicator's summary with its observations dated from
// from to to, both inclusive.
func indicatorHistory(indicator Indicator, observations []IndicatorObservation, from, to time.Time) openapi.IndicatorHistory {
	summary := summarizeIndicator(indicator, observations)
	history := openapi.IndicatorHistory{
		Series:             summary.Series,
		Name:               summary.Name,
		Units:              summary.Units,
		Frequency:          summary.Frequency,
		SeasonallyAdjusted: summary.SeasonallyAdjusted,
		LatestValue:        summary.LatestValue,
		LatestDate:         summary.LatestDate,
		Changes:            summary.Changes,
		Observations:       []openapi.IndicatorObservation{},
	}
	for _, observation := range observations {
		if observation.Date.Before(from) || observation.Date.After(to) {
			continue
		}
		history.Observations = append(history.Observations, openapi.IndicatorObservation{
			Date:  openapi_types.Date{Time: observation.Date},
			Value: observation.Value,
		})
	}
	return history
}
