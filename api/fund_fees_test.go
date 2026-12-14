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

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
)

type fakeFundFeeReader struct {
	requested [][]string
	feeData   api.FundFeeData
	err       error
}

func (f *fakeFundFeeReader) FundFees(_ context.Context, figis []string) (api.FundFeeData, error) {
	f.requested = append(f.requested, figis)
	return f.feeData, f.err
}

func fundFeeDate(value string) openapi_types.Date {
	parsed, err := time.Parse(time.DateOnly, value)
	Expect(err).NotTo(HaveOccurred())
	return openapi_types.Date{Time: parsed}
}

func fraction(value float64) *float64 { return &value }

func text(value string) *string { return &value }

// trustFee builds a fully populated row; tests clear fields they need null.
func trustFee(figi, effectiveDate, filed string, net float64) openapi.FundFees {
	return openapi.FundFees{
		CompositeFigi:        figi,
		Ticker:               "GLD",
		EffectiveDate:        fundFeeDate(effectiveDate),
		Filed:                fundFeeDate(filed),
		NetExpenseRatio:      net,
		GrossExpenseRatio:    fraction(net),
		InterestExpenseRatio: fraction(0.001),
		MaxFrontLoad:         fraction(0.0525),
		MaxDeferredLoad:      fraction(0.01),
		RedemptionFee:        fraction(0.02),
		Method:               openapi.Computed,
		SourceForm:           "10-K",
		SourceAccession:      "0000000000-00-000000",
		SeriesId:             text("S000000001"),
		ClassId:              text("C000000001"),
	}
}

var _ = Describe("POST /security/fees", func() {
	// 2024-03-15 03:00 UTC is still 2024-03-14 in New York.
	today := func() time.Time { return time.Date(2024, 3, 15, 3, 0, 0, 0, time.UTC) }

	post := func(reader api.FundFeeReader, body string) (int, string) {
		app := fiber.New()
		api.RegisterFundFeeRoutes(app, reader, today)
		req := httptest.NewRequest("POST", "/security/fees", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		responseBody, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(responseBody)
	}

	entries := func(reader api.FundFeeReader, body string) []openapi.FundFeesEntry {
		status, responseBody := post(reader, body)
		Expect(status).To(Equal(fiber.StatusOK), responseBody)
		var decoded []openapi.FundFeesEntry
		Expect(json.Unmarshal([]byte(responseBody), &decoded)).To(Succeed())
		return decoded
	}

	effectiveDates := func(entry openapi.FundFeesEntry) []string {
		dates := make([]string, 0, len(entry.Fees))
		for _, fee := range entry.Fees {
			dates = append(dates, fee.EffectiveDate.String())
		}
		return dates
	}

	// The trust's fiscal-2024 ratio takes effect on Jan 1 but is filed on
	// Mar 15, so before Mar 15 only the fiscal-2023 ratio was knowable.
	var trustReader *fakeFundFeeReader
	BeforeEach(func() {
		trustReader = &fakeFundFeeReader{feeData: api.FundFeeData{
			AssetTypes: map[string]string{"TRUST0000001": "ETF"},
			Fees: map[string][]openapi.FundFees{"TRUST0000001": {
				trustFee("TRUST0000001", "2022-01-01", "2022-03-10", 0.0040),
				trustFee("TRUST0000001", "2023-01-01", "2023-03-10", 0.0041),
				trustFee("TRUST0000001", "2024-01-01", "2024-03-15", 0.0042),
			}},
		}}
	})

	Describe("point in time", func() {
		It("does not return a row filed after asOf, even when it took effect before", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"],"asOf":"2024-02-01"}`)
			Expect(found).To(HaveLen(1))
			Expect(found[0].Status).To(Equal(openapi.Fees))
			Expect(effectiveDates(found[0])).To(Equal([]string{"2023-01-01"}))
		})

		It("returns a row filed on asOf", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"],"asOf":"2024-03-15"}`)
			Expect(effectiveDates(found[0])).To(Equal([]string{"2024-01-01"}))
		})

		It("uses today in New York when asOf is omitted", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"]}`)
			Expect(effectiveDates(found[0])).To(Equal([]string{"2023-01-01"}))
		})

		It("returns a row filed by asOf that takes effect after it", func() {
			reader := &fakeFundFeeReader{feeData: api.FundFeeData{
				AssetTypes: map[string]string{"FUND00000001": "MF"},
				Fees: map[string][]openapi.FundFees{"FUND00000001": {
					trustFee("FUND00000001", "2024-05-01", "2024-01-10", 0.0060),
					trustFee("FUND00000001", "2025-05-01", "2025-04-20", 0.0055),
				}},
			}}
			found := entries(reader, `{"figis":["FUND00000001"],"asOf":"2025-04-25"}`)
			Expect(effectiveDates(found[0])).To(Equal([]string{"2025-05-01"}))
		})

		It("reports noData when every row was filed after asOf", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"],"asOf":"2021-12-31"}`)
			Expect(found[0].Status).To(Equal(openapi.NoData))
			Expect(found[0].Fees).To(BeEmpty())
		})
	})

	Describe("history", func() {
		It("returns every row ordered by effective date", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"],"history":true}`)
			Expect(found[0].Status).To(Equal(openapi.Fees))
			Expect(effectiveDates(found[0])).To(Equal([]string{"2022-01-01", "2023-01-01", "2024-01-01"}))
		})

		It("drops rows filed after asOf", func() {
			found := entries(trustReader, `{"figis":["TRUST0000001"],"history":true,"asOf":"2024-03-14"}`)
			Expect(effectiveDates(found[0])).To(Equal([]string{"2022-01-01", "2023-01-01"}))
		})
	})

	It("returns null for fields the source did not state", func() {
		fee := trustFee("FUND00000002", "2024-01-01", "2023-12-01", 0.0009)
		fee.Ticker = "SPY"
		fee.Method = openapi.Prospectus
		fee.SourceForm = "485BPOS"
		fee.GrossExpenseRatio = nil
		fee.InterestExpenseRatio = nil
		fee.MaxFrontLoad = nil
		fee.MaxDeferredLoad = nil
		fee.RedemptionFee = nil
		fee.SeriesId = nil
		fee.ClassId = nil
		reader := &fakeFundFeeReader{feeData: api.FundFeeData{
			AssetTypes: map[string]string{"FUND00000002": "ETF"},
			Fees:       map[string][]openapi.FundFees{"FUND00000002": {fee}},
		}}
		status, body := post(reader, `{"figis":["FUND00000002"],"asOf":"2024-06-01"}`)
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`[{
			"compositeFigi": "FUND00000002",
			"assetType": "ETF",
			"status": "fees",
			"fees": [{
				"compositeFigi": "FUND00000002",
				"ticker": "SPY",
				"effectiveDate": "2024-01-01",
				"filed": "2023-12-01",
				"netExpenseRatio": 0.0009,
				"grossExpenseRatio": null,
				"interestExpenseRatio": null,
				"maxFrontLoad": null,
				"maxDeferredLoad": null,
				"redemptionFee": null,
				"method": "prospectus",
				"sourceForm": "485BPOS",
				"sourceAccession": "0000000000-00-000000",
				"seriesId": null,
				"classId": null
			}]
		}]`))
	})

	DescribeTable("reports why a security has no fees",
		func(assetTypes map[string]string, wantAssetType *string, wantStatus openapi.FundFeesStatus) {
			reader := &fakeFundFeeReader{feeData: api.FundFeeData{AssetTypes: assetTypes}}
			found := entries(reader, `{"figis":["NOROWS000001"]}`)
			Expect(found).To(HaveLen(1))
			Expect(found[0].CompositeFigi).To(Equal("NOROWS000001"))
			Expect(found[0].AssetType).To(Equal(wantAssetType))
			Expect(found[0].Status).To(Equal(wantStatus))
			Expect(found[0].Fees).NotTo(BeNil())
			Expect(found[0].Fees).To(BeEmpty())
		},
		Entry("common stock is not a fund", map[string]string{"NOROWS000001": "CS"}, text("CS"), openapi.NotAFund),
		Entry("preferred stock is not a fund", map[string]string{"NOROWS000001": "PS"}, text("PS"), openapi.NotAFund),
		Entry("an ADR is not a fund", map[string]string{"NOROWS000001": "ADRC"}, text("ADRC"), openapi.NotAFund),
		Entry("an ETF without rows has no data", map[string]string{"NOROWS000001": "ETF"}, text("ETF"), openapi.NoData),
		Entry("a mutual fund without rows has no data", map[string]string{"NOROWS000001": "MF"}, text("MF"), openapi.NoData),
		Entry("an ETN has no data", map[string]string{"NOROWS000001": "ETN"}, text("ETN"), openapi.NoData),
		Entry("an unclassified asset has no data", map[string]string{"NOROWS000001": "UNK"}, text("UNK"), openapi.NoData),
		Entry("a FIGI pv-data does not know is unknown", map[string]string{}, nil, openapi.Unknown),
	)

	It("returns one entry per distinct FIGI in request order", func() {
		reader := &fakeFundFeeReader{feeData: api.FundFeeData{
			AssetTypes: map[string]string{"STOCK0000001": "CS"},
		}}
		found := entries(reader, `{"figis":["STOCK0000001"," UNKNOWN00001 ","STOCK0000001","UNKNOWN00001"]}`)
		Expect(reader.requested).To(Equal([][]string{{"STOCK0000001", "UNKNOWN00001"}}))
		Expect(found).To(HaveLen(2))
		Expect(found[0].CompositeFigi).To(Equal("STOCK0000001"))
		Expect(found[1].CompositeFigi).To(Equal("UNKNOWN00001"))
	})

	tooManyFigis := func() string {
		figis := make([]string, 501)
		for i := range figis {
			figis[i] = fmt.Sprintf("%q", fmt.Sprintf("FIGI%08d", i))
		}
		return `{"figis":[` + strings.Join(figis, ",") + `]}`
	}

	DescribeTable("rejects an invalid request with 422",
		func(body string) {
			reader := &fakeFundFeeReader{}
			status, _ := post(reader, body)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(reader.requested).To(BeEmpty())
		},
		Entry("malformed JSON", `{"figis":`),
		Entry("missing figis", `{}`),
		Entry("empty figis", `{"figis":[]}`),
		Entry("blank FIGI", `{"figis":["  "]}`),
		Entry("malformed asOf", `{"figis":["FUND00000001"],"asOf":"03/15/2024"}`),
		Entry("more than 500 FIGIs", tooManyFigis()),
	)

	It("accepts exactly 500 FIGIs", func() {
		figis := make([]string, 500)
		for i := range figis {
			figis[i] = fmt.Sprintf("%q", fmt.Sprintf("FIGI%08d", i))
		}
		reader := &fakeFundFeeReader{}
		found := entries(reader, `{"figis":[`+strings.Join(figis, ",")+`]}`)
		Expect(found).To(HaveLen(500))
	})

	It("returns 500 when reading fees fails", func() {
		status, _ := post(&fakeFundFeeReader{err: errors.New("boom")}, `{"figis":["FUND00000001"]}`)
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})

	It("returns 501 when no reader is configured", func() {
		status, _ := post(nil, `{"figis":["FUND00000001"]}`)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})
})

var _ = Describe("GET /security/{compositeFigi}/fees and /fees/history", func() {
	// 2024-03-15 03:00 UTC is still 2024-03-14 in New York.
	today := func() time.Time { return time.Date(2024, 3, 15, 3, 0, 0, 0, time.UTC) }

	get := func(reader api.FundFeeReader, path string) (int, string) {
		app := fiber.New()
		api.RegisterFundFeeRoutes(app, reader, today)
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}

	entry := func(reader api.FundFeeReader, path string) openapi.FundFeesEntry {
		status, body := get(reader, path)
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.FundFeesEntry
		Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}

	effectiveDates := func(found openapi.FundFeesEntry) []string {
		dates := make([]string, 0, len(found.Fees))
		for _, fee := range found.Fees {
			dates = append(dates, fee.EffectiveDate.String())
		}
		return dates
	}

	var trustReader *fakeFundFeeReader
	BeforeEach(func() {
		trustReader = &fakeFundFeeReader{feeData: api.FundFeeData{
			AssetTypes: map[string]string{"TRUST0000001": "ETF", "STOCK0000001": "CS"},
			Fees: map[string][]openapi.FundFees{"TRUST0000001": {
				trustFee("TRUST0000001", "2022-01-01", "2022-03-10", 0.0040),
				trustFee("TRUST0000001", "2023-01-01", "2023-03-10", 0.0041),
				trustFee("TRUST0000001", "2024-01-01", "2024-03-15", 0.0042),
			}},
		}}
	})

	Describe("/fees", func() {
		It("does not return a row filed after asOf", func() {
			found := entry(trustReader, "/security/TRUST0000001/fees?asOf=2024-02-01")
			Expect(trustReader.requested).To(Equal([][]string{{"TRUST0000001"}}))
			Expect(found.CompositeFigi).To(Equal("TRUST0000001"))
			Expect(found.Status).To(Equal(openapi.Fees))
			Expect(effectiveDates(found)).To(Equal([]string{"2023-01-01"}))
		})

		It("uses today in New York when asOf is omitted", func() {
			found := entry(trustReader, "/security/TRUST0000001/fees")
			Expect(effectiveDates(found)).To(Equal([]string{"2023-01-01"}))
		})

		It("reports a stock as not a fund rather than 404", func() {
			found := entry(trustReader, "/security/STOCK0000001/fees")
			Expect(found.Status).To(Equal(openapi.NotAFund))
			Expect(found.Fees).To(BeEmpty())
		})

		It("reports an unknown FIGI rather than 404", func() {
			found := entry(trustReader, "/security/UNKNOWN00001/fees")
			Expect(found.Status).To(Equal(openapi.Unknown))
			Expect(found.AssetType).To(BeNil())
		})
	})

	Describe("/fees/history", func() {
		It("returns every row ordered by effective date", func() {
			found := entry(trustReader, "/security/TRUST0000001/fees/history")
			Expect(found.Status).To(Equal(openapi.Fees))
			Expect(effectiveDates(found)).To(Equal([]string{"2022-01-01", "2023-01-01", "2024-01-01"}))
		})

		It("drops rows filed after asOf", func() {
			found := entry(trustReader, "/security/TRUST0000001/fees/history?asOf=2024-03-14")
			Expect(effectiveDates(found)).To(Equal([]string{"2022-01-01", "2023-01-01"}))
		})

		It("reports noData when every row was filed after asOf", func() {
			found := entry(trustReader, "/security/TRUST0000001/fees/history?asOf=2021-01-01")
			Expect(found.Status).To(Equal(openapi.NoData))
			Expect(found.Fees).To(BeEmpty())
		})
	})

	DescribeTable("rejects a malformed asOf with 422",
		func(path string) {
			reader := &fakeFundFeeReader{}
			status, _ := get(reader, path)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(reader.requested).To(BeEmpty())
		},
		Entry("current", "/security/TRUST0000001/fees?asOf=03/15/2024"),
		Entry("history", "/security/TRUST0000001/fees/history?asOf=2024-13-01"),
	)

	DescribeTable("returns 500 when reading fees fails",
		func(path string) {
			status, _ := get(&fakeFundFeeReader{err: errors.New("boom")}, path)
			Expect(status).To(Equal(fiber.StatusInternalServerError))
		},
		Entry("current", "/security/TRUST0000001/fees"),
		Entry("history", "/security/TRUST0000001/fees/history"),
	)

	DescribeTable("returns 501 when no reader is configured",
		func(path string) {
			status, _ := get(nil, path)
			Expect(status).To(Equal(fiber.StatusNotImplemented))
		},
		Entry("current", "/security/TRUST0000001/fees"),
		Entry("history", "/security/TRUST0000001/fees/history"),
	)
})

// Runs against temporary assets and fund_fees tables, so the database is
// left unchanged.
var _ = Describe("PVDataFundFees smoke", Ordered, func() {
	var reader api.PVDataFundFees

	BeforeAll(func(ctx SpecContext) {
		dbURL := os.Getenv("PVAPI_SMOKE_DB_URL")
		if dbURL == "" {
			Skip("PVAPI_SMOKE_DB_URL not set; skipping fund fees smoke test")
		}
		config, err := pgxpool.ParseConfig(dbURL)
		Expect(err).NotTo(HaveOccurred())
		// A temporary table is visible only to the connection that created it.
		config.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)

		_, err = pool.Exec(ctx, `CREATE TEMP TABLE assets (ticker text, composite_figi text, asset_type text, active boolean)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO assets VALUES
			('OLD',  'FUND00000001', 'UNK', false),
			('SPY',  'FUND00000001', 'ETF', true),
			('AAPL', 'STOCK0000001', 'CS',  true),
			('NOTA', 'NOTASKED0001', 'ETF', true)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `CREATE TEMP TABLE fund_fees (
			ticker text, composite_figi character(12), effective_date date, filed date,
			net_expense_ratio numeric, gross_expense_ratio numeric, interest_expense_ratio numeric,
			max_front_load numeric, max_deferred_load numeric, redemption_fee numeric,
			method text, source_form text, source_accession text, series_id text, class_id text,
			fetched_at timestamptz)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `INSERT INTO fund_fees VALUES
			('SPY', 'FUND00000001', '2024-01-01', '2023-12-01', 0.000945, NULL,   NULL, NULL,   NULL, NULL,
			 'prospectus', '485BPOS', '0000000001-24-000001', NULL, NULL, now()),
			('SPY', 'FUND00000001', '2023-01-01', '2022-12-01', 0.0009,   0.0010, NULL, 0.0525, 0.01, 0.02,
			 'prospectus', '485BPOS', '0000000001-23-000001', 'S000000001', 'C000000001', now()),
			('NOTA', 'NOTASKED0001', '2024-01-01', '2023-12-01', 0.005,   NULL,   NULL, NULL,   NULL, NULL,
			 'prospectus', '485BPOS', '0000000002-24-000001', NULL, NULL, now())`)
		Expect(err).NotTo(HaveOccurred())
		reader = api.PVDataFundFees{Pool: pool}
	})

	It("reads asset types and rows for the requested FIGIs only", func(ctx SpecContext) {
		feeData, err := reader.FundFees(ctx, []string{"FUND00000001", "STOCK0000001", "UNKNOWN00001"})
		Expect(err).NotTo(HaveOccurred())
		Expect(feeData.AssetTypes).To(Equal(map[string]string{"FUND00000001": "ETF", "STOCK0000001": "CS"}))
		Expect(feeData.Fees).To(HaveKey("FUND00000001"))
		Expect(feeData.Fees).NotTo(HaveKey("NOTASKED0001"))
	})

	It("orders rows by effective date and keeps nulls as nil", func(ctx SpecContext) {
		feeData, err := reader.FundFees(ctx, []string{"FUND00000001"})
		Expect(err).NotTo(HaveOccurred())
		fees := feeData.Fees["FUND00000001"]
		Expect(fees).To(HaveLen(2))

		older := fees[0]
		Expect(older.EffectiveDate.String()).To(Equal("2023-01-01"))
		Expect(older.Filed.String()).To(Equal("2022-12-01"))
		Expect(older.NetExpenseRatio).To(Equal(0.0009))
		Expect(older.GrossExpenseRatio).To(Equal(fraction(0.0010)))
		Expect(older.MaxFrontLoad).To(Equal(fraction(0.0525)))
		Expect(older.SeriesId).To(Equal(text("S000000001")))
		Expect(older.Method).To(Equal(openapi.Prospectus))

		newer := fees[1]
		Expect(newer.EffectiveDate.String()).To(Equal("2024-01-01"))
		Expect(newer.NetExpenseRatio).To(Equal(0.000945))
		Expect(newer.GrossExpenseRatio).To(BeNil())
		Expect(newer.InterestExpenseRatio).To(BeNil())
		Expect(newer.RedemptionFee).To(BeNil())
		Expect(newer.ClassId).To(BeNil())
	})
})
