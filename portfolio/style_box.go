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
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/rs/zerolog/log"

	"github.com/penny-vault/pv-api/openapi"
)

const (
	// maxStyleSecurities caps the top parameter of a style box.
	maxStyleSecurities = 50

	defaultConstituents = 10
)

// ErrBadExpand is returned for an expand parameter that is not a boolean.
var ErrBadExpand = errors.New("expand must be true or false")

// ParseExpand reads the expand query parameter. Empty means false.
func ParseExpand(raw string) (bool, error) {
	if raw == "" {
		return false, nil
	}
	expand, err := strconv.ParseBool(raw)
	if err != nil {
		return false, ErrBadExpand
	}
	return expand, nil
}

// parseTop reads a top query parameter, clamped to [1, maxStyleSecurities].
// It is fallback when raw is not a number.
func parseTop(raw string, fallback int) int {
	top, err := strconv.Atoi(raw)
	// Atoi saturates a number too large for an int, so it still clamps.
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return fallback
	}
	return min(max(top, 1), maxStyleSecurities)
}

func parseStyleTop(raw string) int {
	return parseTop(raw, 0)
}

// ParseConstituentsTop reads the top query parameter of a fund's holdings.
func ParseConstituentsTop(raw string) int {
	return parseTop(raw, defaultConstituents)
}

// StyleOptions choose what a style box lists. They do not change the centroid
// or the ellipse.
type StyleOptions struct {
	// Expand lists what funds hold instead of the funds.
	Expand bool
	// Top is how many securities to list, at most maxStyleSecurities. Zero
	// lists them all, or the most allowed with Expand.
	Top int
}

// PlaceOnStyleBox scores positions as one portfolio.
func PlaceOnStyleBox(ctx context.Context, reader StyleScoreReader, positions []Position, options StyleOptions) (*openapi.StyleResponse, error) {
	held := DayPositions{Positions: positions}
	figis := heldFigis(held)
	scores, err := reader.LatestStyleScores(ctx, figis, nil)
	if err != nil {
		return nil, err
	}

	box := &openapi.StyleResponse{}
	asOf := time.Now()
	byFigi := map[string]SecurityStyleScores{}
	if scores != nil {
		box.ScoresDate = &openapi_types.Date{Time: scores.Date}
		asOf = scores.Date
		byFigi = scores.Securities
	}
	box.Centroid = styleCentroid(held, byFigi)

	total := held.total()
	funds, err := loadFunds(ctx, reader, longFigis(positions, total), asOf)
	if err != nil {
		return nil, err
	}
	opened, through := openPositions(funds, positions, total)
	if scores != nil {
		byFigi, err = withScoresOf(ctx, reader, byFigi, figis, opened, scores.Date)
		if err != nil {
			return nil, err
		}
		box.Ellipse = styleEllipse(box.Centroid, stylePoints(opened, byFigi))
	}

	listed := opened
	if !options.Expand {
		listed, _ = openPositions(&fundOpener{}, positions, total)
		through = nil
	}
	top := options.Top
	if top > 0 {
		top = min(top, maxStyleSecurities)
	} else if options.Expand {
		top = maxStyleSecurities
	}
	listed = largest(listed, top)

	identities := lookupIdentities(ctx, reader, listed)
	box.Securities = make([]openapi.SecurityStyle, 0, len(listed))
	for _, security := range listed {
		box.Securities = append(box.Securities, securityStyle(security, byFigi, identities, through[security.key]))
	}
	return box, nil
}

// Constituents is what a fund holds once the funds it holds are opened.
type Constituents struct {
	HoldingsDate time.Time
	ScoresDate   time.Time
	Ellipse      *openapi.StyleEllipse
	// Largest are the largest holdings, without their analytics.
	Largest []openapi.ConstituentAnalytics
}

// FundConstituents opens the fund figi as of the latest scored month-end on or
// before a non-nil asOf, and lists its top holdings. It returns nil when figi
// is not a fund with a report, or nothing has been scored.
func FundConstituents(ctx context.Context, reader StyleScoreReader, figi string, asOf *time.Time, top int) (*Constituents, error) {
	scores, err := reader.LatestStyleScores(ctx, []string{figi}, asOf)
	if err != nil || scores == nil {
		return nil, err
	}
	funds, err := loadFunds(ctx, reader, []string{figi}, scores.Date)
	if err != nil {
		return nil, err
	}
	held, ok := funds.open(figi)
	if !ok {
		return nil, nil
	}
	byFigi, err := withScoresOf(ctx, reader, scores.Securities, []string{figi}, held, scores.Date)
	if err != nil {
		return nil, err
	}

	constituents := &Constituents{
		HoldingsDate: funds.reports[figi].Date,
		ScoresDate:   scores.Date,
		Ellipse:      styleEllipse(styleBoxPosition(scores.Securities[figi]), stylePoints(held, byFigi)),
		Largest:      []openapi.ConstituentAnalytics{},
	}
	if top <= 0 {
		return constituents, nil
	}
	listed := largest(held, min(top, maxStyleSecurities))
	identities := lookupIdentities(ctx, reader, listed)
	for _, security := range listed {
		ticker, name := identify(security, identities)
		constituents.Largest = append(constituents.Largest, openapi.ConstituentAnalytics{
			Ticker:       ticker,
			Figi:         security.key.figi,
			Name:         name,
			Weight:       security.weight,
			Unidentified: unidentifiedFlag(security.key),
			Series:       []openapi.AnalyticSeries{},
		})
	}
	return constituents, nil
}

// longFigis lists the securities held long, as fractions of total.
func longFigis(positions []Position, total float64) []string {
	figis := []string{}
	if total <= 0 {
		return figis
	}
	for _, position := range positions {
		if position.Figi != "" && position.MarketValue > 0 {
			figis = append(figis, position.Figi)
		}
	}
	return figis
}

// openPositions merges positions by security, as fractions of total, with
// funds opened. through tells which of the positions each security that was
// found in a fund came from.
func openPositions(funds *fundOpener, positions []Position, total float64) (opened []heldSecurity, through map[heldKey][]openapi.HeldThrough) {
	var direct, list heldList
	for _, position := range positions {
		key := heldKey{figi: position.Figi}
		if position.Figi == "" {
			key.ticker = position.Ticker
		}
		weight := 0.0
		if total > 0 {
			weight = position.MarketValue / total
		}
		direct.add(heldSecurity{key: key, ticker: position.Ticker, weight: weight, long: max(weight, 0), direct: true})
	}

	through = make(map[heldKey][]openapi.HeldThrough)
	// Positions that stay closed go first, so that a security also held
	// directly keeps the ticker the portfolio has for it.
	funded := make([]heldSecurity, 0, len(direct.securities))
	for _, security := range direct.securities {
		if _, isFund := funds.open(security.key.figi); isFund && security.weight > 0 {
			funded = append(funded, security)
			continue
		}
		list.add(security)
	}
	for _, fund := range funded {
		holdings, _ := funds.open(fund.key.figi)
		for _, holding := range holdings {
			holding.weight *= fund.weight
			holding.long *= fund.weight
			list.add(holding)
			through[holding.key] = append(through[holding.key], openapi.HeldThrough{
				Ticker: fund.ticker, Figi: fund.key.figi, Weight: holding.weight,
			})
		}
	}
	return list.securities, through
}

// withScoresOf adds to known, which was read for asked, the scores on date of
// the other securities in held.
func withScoresOf(ctx context.Context, reader StyleScoreReader, known map[string]SecurityStyleScores, asked []string, held []heldSecurity, date time.Time) (map[string]SecurityStyleScores, error) {
	wasAsked := make(map[string]bool, len(asked))
	for _, figi := range asked {
		wasAsked[figi] = true
	}
	missing := make([]string, 0, len(held))
	for _, security := range held {
		if security.key.figi == "" || security.key.unidentified {
			continue
		}
		if !wasAsked[security.key.figi] {
			missing = append(missing, security.key.figi)
		}
	}
	if len(missing) == 0 {
		return known, nil
	}
	scores, err := reader.LatestStyleScores(ctx, missing, &date)
	if err != nil {
		return nil, err
	}
	all := make(map[string]SecurityStyleScores, len(known)+len(missing))
	for figi, security := range known {
		all[figi] = security
	}
	if scores != nil {
		for figi, security := range scores.Securities {
			all[figi] = security
		}
	}
	return all, nil
}

// largest returns held by weight descending: all of it when top is zero, and
// otherwise at most top securities without $CASH.
func largest(held []heldSecurity, top int) []heldSecurity {
	ranked := make([]heldSecurity, 0, len(held))
	for _, security := range held {
		if top > 0 && security.key.figi == "" && security.key.ticker == cashTicker {
			continue
		}
		ranked = append(ranked, security)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].weight != ranked[j].weight {
			return ranked[i].weight > ranked[j].weight
		}
		return ranked[i].ticker < ranked[j].ticker
	})
	if top > 0 {
		ranked = ranked[:min(top, len(ranked))]
	}
	return ranked
}

// lookupIdentities looks up tickers and names by FIGI. They only make the
// response easier to read, so it goes without them when that fails.
func lookupIdentities(ctx context.Context, reader StyleScoreReader, securities []heldSecurity) map[string]SecurityIdentity {
	figis := make([]string, 0, len(securities))
	for _, security := range securities {
		if security.key.figi != "" {
			figis = append(figis, security.key.figi)
		}
	}
	if len(figis) == 0 {
		return nil
	}
	lookup, err := reader.LookupSecurities(ctx, figis, nil)
	if err != nil {
		log.Warn().Err(err).Msg("security lookup for style box failed")
		return nil
	}
	return lookup.ByFigi
}

// identify prefers the current ticker to the one a fund reported.
func identify(security heldSecurity, identities map[string]SecurityIdentity) (ticker string, name *string) {
	ticker = security.ticker
	identity := identities[security.key.figi]
	if identity.Ticker != "" && (!security.direct || ticker == "") {
		ticker = identity.Ticker
	}
	if identity.Name != "" {
		name = &identity.Name
	}
	return ticker, name
}

func unidentifiedFlag(key heldKey) *bool {
	if !key.unidentified {
		return nil
	}
	return &key.unidentified
}

func securityStyle(security heldSecurity, byFigi map[string]SecurityStyleScores, identities map[string]SecurityIdentity, through []openapi.HeldThrough) openapi.SecurityStyle {
	var placed openapi.StyleBoxPosition
	if !security.key.unidentified {
		placed = styleBoxPosition(byFigi[security.key.figi])
	}
	ticker, name := identify(security, identities)
	style := openapi.SecurityStyle{
		Ticker:        ticker,
		Name:          name,
		Weight:        security.weight,
		Unidentified:  unidentifiedFlag(security.key),
		StyleScore:    placed.StyleScore,
		SizeScore:     placed.SizeScore,
		Style:         placed.Style,
		Size:          placed.Size,
		StyleCoverage: placed.StyleCoverage,
		SizeCoverage:  placed.SizeCoverage,
	}
	if security.key.figi != "" {
		style.Figi = &security.key.figi
	}
	if len(through) > 0 {
		style.HeldThrough = &through
	}
	return style
}
