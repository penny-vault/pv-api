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
	"sort"
	"time"

	"github.com/gofiber/fiber/v3"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

// ErrAnalyticsUnavailable is returned when pv-data does not publish its
// analytics view.
var ErrAnalyticsUnavailable = errors.New("pv-data does not publish analytics")

// Style scores that separate value, blend and growth. A fund averages many
// stocks, which pulls it to the middle, so its boundaries are closer together.
const (
	stockValueBelow  = 100
	stockGrowthAbove = 200
	fundValueBelow   = 125
	fundGrowthAbove  = 175
)

// Size scores that separate small, mid and large.
const (
	smallBelow = 100
	largeAbove = 200
)

// AnalyticScore is one score and the share of the security it is based on.
type AnalyticScore struct {
	Value    float64
	Coverage float64
}

// SecurityStyleScores holds a security's scores; one it does not have is nil.
type SecurityStyleScores struct {
	Style   *AnalyticScore
	Size    *AnalyticScore
	IsStock bool
}

// StyleScores holds the scores of one month-end by composite FIGI. Securities
// without a score are absent.
type StyleScores struct {
	Date       time.Time
	Securities map[string]SecurityStyleScores
}

// StyleScoreReader loads the style and size scores of securities.
type StyleScoreReader interface {
	// LatestStyleScores returns the scores of the latest month-end that has
	// any, whether or not figis are among them, or nil when there is none.
	LatestStyleScores(ctx context.Context, figis []string) (*StyleScores, error)
	// MonthlyStyleScores returns the scores of each month from the month of
	// from through the month of to, oldest first. A month is absent only when
	// no security at all was scored in it.
	MonthlyStyleScores(ctx context.Context, figis []string, from, to time.Time) ([]StyleScores, error)
}

// Position is the market value of one holding, $CASH included.
type Position struct {
	Ticker      string
	Figi        string // empty for $CASH
	MarketValue float64
}

// DayPositions is everything a portfolio held on one day.
type DayPositions struct {
	Date      time.Time
	Positions []Position
}

// total is the portfolio's value that day.
func (day DayPositions) total() float64 {
	total := 0.0
	for _, position := range day.Positions {
		total += position.MarketValue
	}
	return total
}

// Style implements GET /portfolios/{slug}/style.
func (h *Handler) Style(c fiber.Ctx) error {
	slug := string([]byte(c.Params("slug")))
	return h.readStyle(c, func(months []DayPositions) (any, error) {
		return h.portfolioStyle(c.Context(), slug, months[len(months)-1])
	})
}

// StyleHistory implements GET /portfolios/{slug}/style/history.
func (h *Handler) StyleHistory(c fiber.Ctx) error {
	slug := string([]byte(c.Params("slug")))
	return h.readStyle(c, func(months []DayPositions) (any, error) {
		return h.portfolioStyleHistory(c.Context(), slug, months)
	})
}

// readStyle answers with what respond makes of the portfolio's month-end
// positions, which are never empty.
func (h *Handler) readStyle(c fiber.Ctx, respond func([]DayPositions) (any, error)) error {
	if h.styleScores == nil {
		return writeProblem(c, fiber.StatusNotImplemented, "Not Implemented", "style scores not configured")
	}
	return h.readSnapshot(c, func(r SnapshotReader) (any, error) {
		months, err := r.MonthEndPositions(c.Context())
		if errors.Is(err, ErrSnapshotNotFound) {
			return nil, errNotFoundSentinel
		}
		if err != nil {
			return nil, err
		}
		return respond(months)
	})
}

func (h *Handler) portfolioStyle(ctx context.Context, slug string, held DayPositions) (*openapi.PortfolioStyleResponse, error) {
	figis := heldFigis(held)
	scores, err := h.styleScores.LatestStyleScores(ctx, figis)
	if err != nil {
		return nil, err
	}

	resp := &openapi.PortfolioStyleResponse{
		PortfolioSlug: slug,
		HoldingsDate:  openapi_types.Date{Time: held.Date},
		Securities:    make([]openapi.SecurityStyle, 0, len(held.Positions)),
	}
	var byFigi map[string]SecurityStyleScores
	if scores != nil {
		resp.ScoresDate = &openapi_types.Date{Time: scores.Date}
		byFigi = scores.Securities
	}
	resp.Centroid = styleCentroid(held, byFigi)

	names := h.lookupSecurityNames(ctx, figis)
	total := held.total()
	for _, position := range held.Positions {
		placed := styleBoxPosition(byFigi[position.Figi])
		security := openapi.SecurityStyle{
			Ticker:        position.Ticker,
			StyleScore:    placed.StyleScore,
			SizeScore:     placed.SizeScore,
			Style:         placed.Style,
			Size:          placed.Size,
			StyleCoverage: placed.StyleCoverage,
			SizeCoverage:  placed.SizeCoverage,
		}
		if total > 0 {
			security.Weight = position.MarketValue / total
		}
		if position.Figi != "" {
			security.Figi = &position.Figi
		}
		if name := names[position.Figi]; name != "" {
			security.Name = &name
		}
		resp.Securities = append(resp.Securities, security)
	}
	sort.SliceStable(resp.Securities, func(i, j int) bool {
		if resp.Securities[i].Weight != resp.Securities[j].Weight {
			return resp.Securities[i].Weight > resp.Securities[j].Weight
		}
		return resp.Securities[i].Ticker < resp.Securities[j].Ticker
	})
	return resp, nil
}

func (h *Handler) portfolioStyleHistory(ctx context.Context, slug string, months []DayPositions) (*openapi.PortfolioStyleHistoryResponse, error) {
	lastDay := months[len(months)-1].Date
	scored, err := h.styleScores.MonthlyStyleScores(ctx, heldFigis(months...), months[0].Date, lastDay)
	if err != nil {
		return nil, err
	}
	heldByMonth := make(map[string]DayPositions, len(months))
	for _, month := range months {
		heldByMonth[calendarMonth(month.Date)] = month
	}

	resp := &openapi.PortfolioStyleHistoryResponse{
		PortfolioSlug: slug,
		Points:        make([]openapi.StyleHistoryPoint, 0, len(scored)),
	}
	for _, scores := range scored {
		held, ok := heldByMonth[calendarMonth(scores.Date)]
		// A snapshot that stops before the month-end does not know what was
		// held then.
		if !ok || scores.Date.After(lastDay) {
			continue
		}
		centroid := styleCentroid(held, scores.Securities)
		resp.Points = append(resp.Points, openapi.StyleHistoryPoint{
			Date:          openapi_types.Date{Time: scores.Date},
			StyleScore:    centroid.StyleScore,
			SizeScore:     centroid.SizeScore,
			Style:         centroid.Style,
			Size:          centroid.Size,
			StyleCoverage: centroid.StyleCoverage,
			SizeCoverage:  centroid.SizeCoverage,
		})
	}
	return resp, nil
}

func calendarMonth(date time.Time) string {
	return date.Format("2006-01")
}

// heldFigis lists the distinct FIGIs held on any of days.
func heldFigis(days ...DayPositions) []string {
	seen := make(map[string]bool)
	figis := []string{}
	for _, held := range days {
		for _, position := range held.Positions {
			if position.Figi == "" || seen[position.Figi] {
				continue
			}
			seen[position.Figi] = true
			figis = append(figis, position.Figi)
		}
	}
	return figis
}

// styleCentroid averages the scores of the long positions in held, each
// weighted by its portfolio weight times its coverage. The coverage of the
// result is the sum of those weights.
func styleCentroid(held DayPositions, byFigi map[string]SecurityStyleScores) openapi.StyleBoxPosition {
	total := held.total()
	if total <= 0 {
		return openapi.StyleBoxPosition{}
	}
	var style, size scoreAverage
	for _, position := range held.Positions {
		if position.MarketValue <= 0 {
			continue
		}
		scores := byFigi[position.Figi]
		weight := position.MarketValue / total
		style.add(weight, scores.Style)
		size.add(weight, scores.Size)
	}
	return styleBoxPosition(SecurityStyleScores{Style: style.result(), Size: size.result()})
}

// scoreAverage accumulates a coverage-weighted average.
type scoreAverage struct {
	sum    float64
	weight float64
}

func (average *scoreAverage) add(weight float64, score *AnalyticScore) {
	if score == nil {
		return
	}
	average.sum += weight * score.Coverage * score.Value
	average.weight += weight * score.Coverage
}

// result is nil when nothing with coverage was added.
func (average *scoreAverage) result() *AnalyticScore {
	if average.weight <= 0 {
		return nil
	}
	return &AnalyticScore{Value: average.sum / average.weight, Coverage: average.weight}
}

// styleBoxPosition labels scores and puts them in response form.
func styleBoxPosition(scores SecurityStyleScores) openapi.StyleBoxPosition {
	var placed openapi.StyleBoxPosition
	if scores.Style != nil {
		label := styleLabel(scores.Style.Value, scores.IsStock)
		placed.StyleScore = &scores.Style.Value
		placed.StyleCoverage = scores.Style.Coverage
		placed.Style = &label
	}
	if scores.Size != nil {
		label := sizeLabel(scores.Size.Value)
		placed.SizeScore = &scores.Size.Value
		placed.SizeCoverage = scores.Size.Coverage
		placed.Size = &label
	}
	return placed
}

func styleLabel(score float64, isStock bool) openapi.StyleLabel {
	valueBelow, growthAbove := float64(fundValueBelow), float64(fundGrowthAbove)
	if isStock {
		valueBelow, growthAbove = stockValueBelow, stockGrowthAbove
	}
	switch {
	case score < valueBelow:
		return openapi.StyleValue
	case score > growthAbove:
		return openapi.StyleGrowth
	default:
		return openapi.StyleBlend
	}
}

func sizeLabel(score float64) openapi.SizeLabel {
	switch {
	case score < smallBelow:
		return openapi.SizeSmall
	case score > largeAbove:
		return openapi.SizeLarge
	default:
		return openapi.SizeMid
	}
}
