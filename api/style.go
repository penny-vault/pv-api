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

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
)

const (
	// maxStyleRequestSecurities caps the securities in one style request.
	maxStyleRequestSecurities = 100

	cashTicker = "$CASH"
)

var (
	errNoSecurities      = errors.New("securities must hold at least one security")
	errTooManySecurities = fmt.Errorf("securities must hold at most %d securities", maxStyleRequestSecurities)
	errUnnamedSecurity   = errors.New("every security needs a compositeFigi or a ticker")
	errWeightTotal       = errors.New("weights must add up to more than 0")
)

// RegisterStyleRoutes mounts the endpoint that scores a list of securities. A
// nil reader responds 501.
func RegisterStyleRoutes(r fiber.Router, reader portfolio.StyleScoreReader) {
	r.Post("/style", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}

		var request openapi.StyleRequest
		if err := sonic.Unmarshal(c.Body(), &request); err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, fmt.Sprintf("body is not valid JSON: %v", err))
		}
		if err := checkStyleRequest(request.Securities); err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		options := portfolio.StyleOptions{Expand: request.Expand != nil && *request.Expand}
		if request.Top != nil {
			options.Top = max(*request.Top, 1)
		}

		positions, err := requestedPositions(c.Context(), reader, request.Securities)
		if err != nil {
			return WriteProblem(c, err)
		}
		box, err := portfolio.PlaceOnStyleBox(c.Context(), reader, positions, options)
		if errors.Is(err, portfolio.ErrAnalyticsUnavailable) {
			return WriteProblemWithDetail(c, ErrNotImplemented, portfolio.ErrAnalyticsUnavailable.Error())
		}
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(box)
	})
}

func checkStyleRequest(securities []openapi.StyleRequestSecurity) error {
	if len(securities) == 0 {
		return errNoSecurities
	}
	if len(securities) > maxStyleRequestSecurities {
		return errTooManySecurities
	}
	total := 0.0
	for _, security := range securities {
		if figi, ticker := requestedSecurity(security); figi == "" && ticker == "" {
			return errUnnamedSecurity
		}
		total += security.Weight
	}
	if !(total > 0) || math.IsInf(total, 0) {
		return errWeightTotal
	}
	return nil
}

// requestedSecurity returns what a security is named by: its FIGI, or its
// ticker when it has none. The strings do not share the request's memory,
// which is reused once the handler returns.
func requestedSecurity(security openapi.StyleRequestSecurity) (figi, ticker string) {
	if security.CompositeFigi != nil {
		figi = strings.Clone(strings.TrimSpace(*security.CompositeFigi))
	}
	if figi == "" && security.Ticker != nil {
		ticker = strings.Clone(strings.ToUpper(strings.TrimSpace(*security.Ticker)))
	}
	return figi, ticker
}

// requestedPositions looks up the requested securities. One pv-data does not
// know keeps the name it was requested by.
func requestedPositions(ctx context.Context, reader portfolio.StyleScoreReader, securities []openapi.StyleRequestSecurity) ([]portfolio.Position, error) {
	var figis, tickers []string
	for _, security := range securities {
		switch figi, ticker := requestedSecurity(security); {
		case figi != "":
			figis = append(figis, figi)
		case ticker != cashTicker:
			tickers = append(tickers, ticker)
		}
	}
	var known portfolio.SecurityLookup
	if len(figis)+len(tickers) > 0 {
		var err error
		if known, err = reader.LookupSecurities(ctx, figis, tickers); err != nil {
			return nil, err
		}
	}

	positions := make([]portfolio.Position, 0, len(securities))
	for _, security := range securities {
		figi, ticker := requestedSecurity(security)
		position := portfolio.Position{Figi: figi, Ticker: ticker, MarketValue: security.Weight}
		if figi != "" {
			position.Ticker = known.ByFigi[figi].Ticker
		} else if found, ok := known.ByTicker[ticker]; ok {
			position.Figi = found.Figi
		}
		positions = append(positions, position)
	}
	return positions, nil
}
