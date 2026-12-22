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

// maxFundFeesFigis caps the FIGIs in one fund fees request.
const maxFundFeesFigis = 500

// FundFeeData is what pv-data knows about a set of securities' fees.
type FundFeeData struct {
	// AssetTypes maps each FIGI that has an asset record to its pv-data
	// asset type.
	AssetTypes map[string]string
	// Fees maps each FIGI that has fee rows to all of them, oldest
	// effective date first.
	Fees map[string][]openapi.FundFees
}

// FundFeeReader loads asset types and every fee row for a set of FIGIs.
type FundFeeReader interface {
	FundFees(ctx context.Context, figis []string) (FundFeeData, error)
}

// PVDataFundFees reads the assets and fund_fees views of a pv-data database.
type PVDataFundFees struct {
	Pool *pgxpool.Pool
}

// An asset may have several rows (one per ticker it has traded under); the
// active one is preferred.
const fundFeeAssetTypesSQL = `
SELECT DISTINCT ON (composite_figi) composite_figi, coalesce(asset_type::text, '')
  FROM assets
 WHERE composite_figi = ANY($1)
 ORDER BY composite_figi, active DESC`

const fundFeeRowsSQL = `
SELECT composite_figi::text, ticker, effective_date, filed,
       net_expense_ratio::float8, gross_expense_ratio::float8, interest_expense_ratio::float8,
       max_front_load::float8, max_deferred_load::float8, redemption_fee::float8,
       method, source_form, source_accession, series_id, class_id
  FROM fund_fees
 WHERE composite_figi = ANY($1)
 ORDER BY composite_figi, effective_date`

// FundFees implements FundFeeReader.
func (f PVDataFundFees) FundFees(ctx context.Context, figis []string) (FundFeeData, error) {
	feeData := FundFeeData{
		AssetTypes: make(map[string]string, len(figis)),
		Fees:       make(map[string][]openapi.FundFees, len(figis)),
	}

	assetRows, err := f.Pool.Query(ctx, fundFeeAssetTypesSQL, figis)
	if err != nil {
		return FundFeeData{}, fmt.Errorf("fund fee asset types: %w", err)
	}
	defer assetRows.Close()
	for assetRows.Next() {
		var figi, assetType string
		if err := assetRows.Scan(&figi, &assetType); err != nil {
			return FundFeeData{}, fmt.Errorf("fund fee asset types scan: %w", err)
		}
		feeData.AssetTypes[figi] = assetType
	}
	if err := assetRows.Err(); err != nil {
		return FundFeeData{}, fmt.Errorf("fund fee asset types: %w", err)
	}

	feeRows, err := f.Pool.Query(ctx, fundFeeRowsSQL, figis)
	if err != nil {
		return FundFeeData{}, fmt.Errorf("fund fee rows: %w", err)
	}
	fees, err := pgx.CollectRows(feeRows, func(row pgx.CollectableRow) (openapi.FundFees, error) {
		var (
			fee                  openapi.FundFees
			effectiveDate, filed time.Time
			method               string
		)
		err := row.Scan(&fee.CompositeFigi, &fee.Ticker, &effectiveDate, &filed,
			&fee.NetExpenseRatio, &fee.GrossExpenseRatio, &fee.InterestExpenseRatio,
			&fee.MaxFrontLoad, &fee.MaxDeferredLoad, &fee.RedemptionFee,
			&method, &fee.SourceForm, &fee.SourceAccession, &fee.SeriesId, &fee.ClassId)
		fee.EffectiveDate = openapi_types.Date{Time: effectiveDate}
		fee.Filed = openapi_types.Date{Time: filed}
		fee.Method = openapi.FundFeesMethod(method)
		return fee, err
	})
	if err != nil {
		return FundFeeData{}, fmt.Errorf("fund fee rows: %w", err)
	}
	for _, fee := range fees {
		feeData.Fees[fee.CompositeFigi] = append(feeData.Fees[fee.CompositeFigi], fee)
	}
	return feeData, nil
}

// nonFundAssetTypes are pv-data asset types that never carry fund fees. Any
// other type, including UNK and a missing type, may be a fund.
var nonFundAssetTypes = map[string]bool{
	"CS":    true,
	"PS":    true,
	"ADRC":  true,
	"FRED":  true,
	"SYNTH": true,
}

// secTimezone is where EDGAR dates its filings; "today" is today there.
var secTimezone = mustLoadLocation("America/New_York")

func mustLoadLocation(name string) *time.Location {
	location, err := time.LoadLocation(name)
	if err != nil {
		panic(fmt.Sprintf("load time zone %s: %v", name, err))
	}
	return location
}

// fundFeesEntry builds the response entry for one FIGI. Rows filed after
// filedBy are dropped (a nil filedBy keeps every row); with history every
// remaining row is returned, otherwise only the one with the latest
// effective date.
func fundFeesEntry(figi string, feeData FundFeeData, filedBy *time.Time, history bool) openapi.FundFeesEntry {
	entry := openapi.FundFeesEntry{CompositeFigi: figi, Fees: []openapi.FundFees{}}
	assetType, hasAsset := feeData.AssetTypes[figi]
	if hasAsset {
		entry.AssetType = &assetType
	}

	allFees, hasFees := feeData.Fees[figi]
	for _, fee := range allFees {
		if filedBy == nil || !fee.Filed.After(*filedBy) {
			entry.Fees = append(entry.Fees, fee)
		}
	}
	if !history && len(entry.Fees) > 1 {
		entry.Fees = entry.Fees[len(entry.Fees)-1:]
	}

	switch {
	case len(entry.Fees) > 0:
		entry.Status = openapi.Fees
	case hasFees:
		entry.Status = openapi.NoData
	case !hasAsset:
		entry.Status = openapi.Unknown
	case nonFundAssetTypes[assetType]:
		entry.Status = openapi.NotAFund
	default:
		entry.Status = openapi.NoData
	}
	return entry
}

// RegisterFundFeeRoutes mounts the fund fees endpoints: a batch POST and a
// single-security GET that answer the same way. A nil reader responds 501.
// today returns the current time; it is a parameter so tests can fix it.
func RegisterFundFeeRoutes(r fiber.Router, reader FundFeeReader, today func() time.Time) {
	r.Post("/security/fees", func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}

		var request openapi.FundFeesRequest
		if err := sonic.Unmarshal(c.Body(), &request); err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, fmt.Sprintf("body is not valid JSON: %v", err))
		}
		figis, err := distinctFigis(request.Figis, maxFundFeesFigis)
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
		}
		var asOf *time.Time
		if request.AsOf != nil {
			asOf = &request.AsOf.Time
		}
		history := request.History != nil && *request.History

		entries, err := lookupFundFees(c.Context(), reader, figis, asOf, history, today)
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(entries)
	})

	r.Get("/security/:figi/fees", singleFundFeesHandler(reader, false, today))
	r.Get("/security/:figi/fees/history", singleFundFeesHandler(reader, true, today))
}

// singleFundFeesHandler answers the GET endpoints for one FIGI with the
// entry the batch POST would give for it.
func singleFundFeesHandler(reader FundFeeReader, history bool, today func() time.Time) fiber.Handler {
	return func(c fiber.Ctx) error {
		if reader == nil {
			return WriteProblem(c, ErrNotImplemented)
		}

		// Copy off the fiber buffer: it is reused once the handler returns.
		figi := strings.Clone(strings.TrimSpace(c.Params("figi")))
		if figi == "" {
			return WriteProblemWithDetail(c, ErrInvalidParams, errEmptyFigi.Error())
		}
		var asOf *time.Time
		if asOfParam := c.Query("asOf"); asOfParam != "" {
			parsed, err := time.Parse(time.DateOnly, asOfParam)
			if err != nil {
				return WriteProblemWithDetail(c, ErrInvalidParams, errBadAsOf.Error())
			}
			asOf = &parsed
		}

		entries, err := lookupFundFees(c.Context(), reader, []string{figi}, asOf, history, today)
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(entries[0])
	}
}

// lookupFundFees reads the fees for figis and builds one entry per FIGI.
// Only rows filed on or before asOf are used; when asOf is nil, that is
// today in New York without history and every row with it.
func lookupFundFees(ctx context.Context, reader FundFeeReader, figis []string, asOf *time.Time, history bool, today func() time.Time) ([]openapi.FundFeesEntry, error) {
	filedBy := asOf
	if filedBy == nil && !history {
		now := today().In(secTimezone)
		startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		filedBy = &startOfDay
	}

	feeData, err := reader.FundFees(ctx, figis)
	if err != nil {
		return nil, err
	}
	entries := make([]openapi.FundFeesEntry, 0, len(figis))
	for _, figi := range figis {
		entries = append(entries, fundFeesEntry(figi, feeData, filedBy, history))
	}
	return entries, nil
}

var (
	errNoFigis      = errors.New("figis must hold at least one FIGI")
	errTooManyFigis = errors.New("figis holds too many FIGIs")
	errEmptyFigi    = errors.New("figis must not contain an empty FIGI")
	errBadAsOf      = errors.New("asOf must be a date in YYYY-MM-DD form")
)

// distinctFigis trims the requested FIGIs and drops repeats, keeping the
// first occurrence's position. More than limit FIGIs, repeats included, is an
// error.
func distinctFigis(requested []string, limit int) ([]string, error) {
	if len(requested) == 0 {
		return nil, errNoFigis
	}
	if len(requested) > limit {
		return nil, fmt.Errorf("%w: at most %d are allowed", errTooManyFigis, limit)
	}
	seen := make(map[string]bool, len(requested))
	figis := make([]string, 0, len(requested))
	for _, figi := range requested {
		figi = strings.TrimSpace(figi)
		if figi == "" {
			return nil, errEmptyFigi
		}
		if !seen[figi] {
			seen[figi] = true
			figis = append(figis, figi)
		}
	}
	return figis, nil
}
