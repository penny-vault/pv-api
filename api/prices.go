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
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/penny-vault/pv-api/openapi"
)

const (
	// maxPriceFigis caps the FIGIs in one prices request.
	maxPriceFigis = 100
	// maxPriceRows caps the daily rows one prices request returns, over all
	// its securities.
	maxPriceRows = 100_000
)

// PriceRow is one security's end-of-day row. Date is a UTC midnight.
type PriceRow struct {
	CompositeFigi string
	Date          time.Time
	Open          float64
	High          float64
	Low           float64
	Close         float64
	AdjClose      float64
	Volume        int64
	Dividend      float64
	SplitFactor   float64
}

// PriceReader loads daily prices.
type PriceReader interface {
	// DailyPrices returns the rows of figis dated from from to to, both
	// inclusive, each security's oldest first. When more than limit rows
	// match, it returns limit of them, in no particular selection.
	DailyPrices(ctx context.Context, figis []string, from, to time.Time, limit int) ([]PriceRow, error)
	// KnownFigis returns the members of figis that have an asset record,
	// active or not.
	KnownFigis(ctx context.Context, figis []string) (map[string]bool, error)
}

// PVDataPrices reads the eod and assets views of a pv-data database.
type PVDataPrices struct {
	Pool *pgxpool.Pool
}

// The limit applies before the sort, so a request over it stops reading there
// instead of reading and sorting every matching row first.
const dailyPricesSQL = `
SELECT composite_figi::text, event_date, open::float8, high::float8, low::float8, close::float8,
       adj_close::float8, volume::bigint, dividend::float8, split_factor::float8
  FROM (SELECT *
          FROM eod
         WHERE composite_figi = ANY($1) AND event_date BETWEEN $2 AND $3
         LIMIT $4) AS matching
 ORDER BY composite_figi, event_date`

const knownFigisSQL = `
SELECT DISTINCT composite_figi::text FROM assets WHERE composite_figi = ANY($1)`

// DailyPrices implements PriceReader.
func (p PVDataPrices) DailyPrices(ctx context.Context, figis []string, from, to time.Time, limit int) ([]PriceRow, error) {
	rows, err := p.Pool.Query(ctx, dailyPricesSQL, figis, from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("daily prices: %w", err)
	}
	prices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PriceRow, error) {
		var price PriceRow
		err := row.Scan(&price.CompositeFigi, &price.Date, &price.Open, &price.High, &price.Low, &price.Close,
			&price.AdjClose, &price.Volume, &price.Dividend, &price.SplitFactor)
		return price, err
	})
	if err != nil {
		return nil, fmt.Errorf("daily prices: %w", err)
	}
	return prices, nil
}

// KnownFigis implements PriceReader.
func (p PVDataPrices) KnownFigis(ctx context.Context, figis []string) (map[string]bool, error) {
	rows, err := p.Pool.Query(ctx, knownFigisSQL, figis)
	if err != nil {
		return nil, fmt.Errorf("known figis: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("known figis: %w", err)
	}
	known := make(map[string]bool, len(found))
	for _, figi := range found {
		known[figi] = true
	}
	return known, nil
}

var (
	errPriceRange      = errors.New("from must not be after to")
	errPriceField      = errors.New("fields must be among open, high, low, close, adjClose, volume, dividend, splitFactor")
	errTooManyPriceRow = fmt.Errorf("the request matches more than %d daily rows; ask for fewer securities or a shorter range", maxPriceRows)
)

// priceQuery is a validated prices request.
type priceQuery struct {
	figis    []string
	from, to time.Time
	fields   []openapi.PriceField
}

// newPriceQuery applies the defaults: to is today in New York, from is a
// year before to, and fields are the close and the adjusted close.
func newPriceQuery(figis []string, from, to *time.Time, fields []openapi.PriceField, now time.Time) (priceQuery, error) {
	query := priceQuery{figis: figis, fields: fields}
	if to != nil {
		query.to = *to
	} else {
		local := now.In(secTimezone)
		query.to = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	}
	if from != nil {
		query.from = *from
	} else {
		query.from = query.to.AddDate(-1, 0, 0)
	}
	if query.from.After(query.to) {
		return priceQuery{}, errPriceRange
	}
	if len(query.fields) == 0 {
		query.fields = []openapi.PriceField{openapi.PriceFieldClose, openapi.PriceFieldAdjClose}
	}
	for _, field := range query.fields {
		if !field.Valid() {
			return priceQuery{}, errPriceField
		}
	}
	return query, nil
}

// RegisterPriceRoutes mounts the daily price endpoints: a batch POST and a
// single-security GET that answer the same way. A nil reader responds 501.
// now returns the current time; it is a parameter so tests can fix it.
func RegisterPriceRoutes(r fiber.Router, reader PriceReader, now func() time.Time) {
	r.Post("/security/prices", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		query, err := parsePricesBody(c.Body(), now())
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		entries, err := lookupPrices(c.Context(), reader, query)
		if err != nil {
			return writePricesError(c, err)
		}
		return c.JSON(entries)
	})

	r.Get("/security/:figi/prices", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		query, err := parsePricesParams(c, now())
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		entries, err := lookupPrices(c.Context(), reader, query)
		if err != nil {
			return writePricesError(c, err)
		}
		return c.JSON(entries[0])
	})
}

// writePricesError reports a request matching too many rows as the client's
// error and anything else as the server's.
func writePricesError(c fiber.Ctx, err error) error {
	if errors.Is(err, errTooManyPriceRow) {
		return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
	}
	return WriteProblem(c, err)
}

// parsePricesBody reads the batch request.
func parsePricesBody(body []byte, now time.Time) (priceQuery, error) {
	var request openapi.SecurityPricesRequest
	if err := sonic.Unmarshal(body, &request); err != nil {
		return priceQuery{}, fmt.Errorf("body is not valid JSON: %w", err)
	}
	figis, err := distinctFigis(request.Figis, maxPriceFigis)
	if err != nil {
		return priceQuery{}, err
	}
	var from, to *time.Time
	if request.From != nil {
		from = &request.From.Time
	}
	if request.To != nil {
		to = &request.To.Time
	}
	var fields []openapi.PriceField
	if request.Fields != nil {
		fields = *request.Fields
	}
	return newPriceQuery(figis, from, to, fields, now)
}

// parsePricesParams reads the single-security request.
func parsePricesParams(c fiber.Ctx, now time.Time) (priceQuery, error) {
	// Copy off the fiber buffer: it is reused once the handler returns.
	figi := strings.Clone(strings.TrimSpace(c.Params("figi")))
	if figi == "" {
		return priceQuery{}, errEmptyFigi
	}
	from, err := parseDateParam(c, "from")
	if err != nil {
		return priceQuery{}, err
	}
	to, err := parseDateParam(c, "to")
	if err != nil {
		return priceQuery{}, err
	}
	var fields []openapi.PriceField
	for name := range strings.SplitSeq(c.Query("fields"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			fields = append(fields, openapi.PriceField(strings.Clone(name)))
		}
	}
	return newPriceQuery([]string{figi}, from, to, fields, now)
}

// lookupPrices reads the prices query asks for and builds one entry per
// FIGI, in query order.
func lookupPrices(ctx context.Context, reader PriceReader, query priceQuery) ([]openapi.SecurityPrices, error) {
	// One row over the cap tells a full response from a cut-off one.
	rows, err := reader.DailyPrices(ctx, query.figis, query.from, query.to, maxPriceRows+1)
	if err != nil {
		return nil, err
	}
	if len(rows) > maxPriceRows {
		return nil, errTooManyPriceRow
	}
	pricesByFigi := make(map[string][]openapi.DailyPrice, len(query.figis))
	for index := range rows {
		figi := rows[index].CompositeFigi
		pricesByFigi[figi] = append(pricesByFigi[figi], dailyPrice(&rows[index], query.fields))
	}

	var withoutPrices []string
	for _, figi := range query.figis {
		if len(pricesByFigi[figi]) == 0 {
			withoutPrices = append(withoutPrices, figi)
		}
	}
	var known map[string]bool
	if len(withoutPrices) > 0 {
		if known, err = reader.KnownFigis(ctx, withoutPrices); err != nil {
			return nil, err
		}
	}

	entries := make([]openapi.SecurityPrices, 0, len(query.figis))
	for _, figi := range query.figis {
		entry := openapi.SecurityPrices{CompositeFigi: figi, Prices: pricesByFigi[figi]}
		switch {
		case len(entry.Prices) > 0:
			entry.Status = openapi.SecurityPricesFound
		case known[figi]:
			entry.Status = openapi.SecurityPricesNoData
		default:
			entry.Status = openapi.SecurityPricesUnknown
		}
		if entry.Prices == nil {
			entry.Prices = []openapi.DailyPrice{}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// dailyPrice holds the requested fields of row. It points into row rather
// than copying each value.
func dailyPrice(row *PriceRow, fields []openapi.PriceField) openapi.DailyPrice {
	price := openapi.DailyPrice{Date: openapi_types.Date{Time: row.Date}}
	for _, field := range fields {
		switch field {
		case openapi.PriceFieldOpen:
			price.Open = &row.Open
		case openapi.PriceFieldHigh:
			price.High = &row.High
		case openapi.PriceFieldLow:
			price.Low = &row.Low
		case openapi.PriceFieldClose:
			price.Close = &row.Close
		case openapi.PriceFieldAdjClose:
			price.AdjClose = &row.AdjClose
		case openapi.PriceFieldVolume:
			price.Volume = &row.Volume
		case openapi.PriceFieldDividend:
			price.Dividend = &row.Dividend
		case openapi.PriceFieldSplitFactor:
			price.SplitFactor = &row.SplitFactor
		}
	}
	return price
}
