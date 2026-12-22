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
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
)

// fakePriceReader serves rows, which must be in the order the database
// returns them, and records what it was asked for.
type fakePriceReader struct {
	rows       []api.PriceRow
	known      map[string]bool
	pricesErr  error
	knownErr   error
	figis      []string
	from, to   string
	knownCalls [][]string
}

func (f *fakePriceReader) DailyPrices(_ context.Context, figis []string, from, to time.Time, limit int) ([]api.PriceRow, error) {
	f.figis = figis
	f.from, f.to = from.Format(time.DateOnly), to.Format(time.DateOnly)
	return f.rows[:min(limit, len(f.rows))], f.pricesErr
}

func (f *fakePriceReader) KnownFigis(_ context.Context, figis []string) (map[string]bool, error) {
	f.knownCalls = append(f.knownCalls, figis)
	return f.known, f.knownErr
}

func priceRow(figi, date string, closePrice float64) api.PriceRow {
	return api.PriceRow{
		CompositeFigi: figi, Date: marketDate(date),
		Open: closePrice - 1, High: closePrice + 2, Low: closePrice - 2, Close: closePrice,
		AdjClose: closePrice / 2, Volume: 1000, Dividend: 0, SplitFactor: 1,
	}
}

var _ = Describe("Daily prices", func() {
	// 2024-03-15 03:00 UTC is still 2024-03-14 in New York.
	now := func() time.Time { return time.Date(2024, 3, 15, 3, 0, 0, 0, time.UTC) }

	send := func(reader api.PriceReader, method, path, body string) (int, string) {
		app := fiber.New()
		api.RegisterPriceRoutes(app, reader, now)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 30 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		responseBody, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(responseBody)
	}

	var reader *fakePriceReader
	BeforeEach(func() {
		reader = &fakePriceReader{
			rows: []api.PriceRow{
				priceRow("STOCK0000001", "2024-03-12", 100),
				priceRow("STOCK0000001", "2024-03-14", 102),
				priceRow("STOCK0000002", "2024-03-14", 50),
			},
			known: map[string]bool{"NOROWS000001": true},
		}
	})

	Describe("GET /security/{compositeFigi}/prices", func() {
		BeforeEach(func() { reader.rows = reader.rows[:2] })

		It("returns the close and adjusted close of the last year by default", func() {
			status, body := send(reader, "GET", "/security/STOCK0000001/prices", "")
			Expect(status).To(Equal(fiber.StatusOK))
			Expect(body).To(MatchJSON(`{
				"compositeFigi": "STOCK0000001",
				"status": "prices",
				"prices": [
					{"date": "2024-03-12", "close": 100, "adjClose": 50},
					{"date": "2024-03-14", "close": 102, "adjClose": 51}
				]
			}`))
			Expect(reader.figis).To(Equal([]string{"STOCK0000001"}))
			Expect(reader.from).To(Equal("2023-03-14"))
			Expect(reader.to).To(Equal("2024-03-14"))
		})

		It("returns every requested field, zeros included", func() {
			reader.rows = reader.rows[:1]
			_, body := send(reader, "GET",
				"/security/STOCK0000001/prices?fields=open,high,low,close,adjClose,volume,dividend,splitFactor", "")
			Expect(body).To(MatchJSON(`{
				"compositeFigi": "STOCK0000001",
				"status": "prices",
				"prices": [{"date": "2024-03-12", "open": 99, "high": 102, "low": 98, "close": 100,
					"adjClose": 50, "volume": 1000, "dividend": 0, "splitFactor": 1}]
			}`))
		})

		It("uses the requested range", func() {
			send(reader, "GET", "/security/STOCK0000001/prices?from=2020-01-01&to=2020-12-31", "")
			Expect(reader.from).To(Equal("2020-01-01"))
			Expect(reader.to).To(Equal("2020-12-31"))
		})

		It("starts a year before to when only to is given", func() {
			send(reader, "GET", "/security/STOCK0000001/prices?to=2020-12-31", "")
			Expect(reader.from).To(Equal("2019-12-31"))
		})

		DescribeTable("reports a security without prices through status",
			func(figi, wantStatus string) {
				reader.rows = nil
				status, body := send(reader, "GET", "/security/"+figi+"/prices", "")
				Expect(status).To(Equal(fiber.StatusOK))
				Expect(body).To(MatchJSON(fmt.Sprintf(`{"compositeFigi": %q, "status": %q, "prices": []}`, figi, wantStatus)))
			},
			Entry("known to pv-data", "NOROWS000001", "noData"),
			Entry("not known to pv-data", "UNKNOWN00001", "unknown"),
		)

		DescribeTable("rejects an invalid request with 422",
			func(query string) {
				status, _ := send(reader, "GET", "/security/STOCK0000001/prices?"+query, "")
				Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
				Expect(reader.figis).To(BeNil())
			},
			Entry("malformed from", "from=03/15/2024"),
			Entry("malformed to", "to=2024-13-01"),
			Entry("from after to", "from=2024-02-01&to=2024-01-01"),
			Entry("from after today", "from=2024-03-15"),
			Entry("unknown field", "fields=close,vwap"),
		)
	})

	Describe("POST /security/prices", func() {
		entries := func(body string) []openapi.SecurityPrices {
			status, responseBody := send(reader, "POST", "/security/prices", body)
			Expect(status).To(Equal(fiber.StatusOK), responseBody)
			var decoded []openapi.SecurityPrices
			Expect(json.Unmarshal([]byte(responseBody), &decoded)).To(Succeed())
			return decoded
		}

		It("returns one entry per distinct FIGI in request order", func() {
			found := entries(`{"figis":["STOCK0000002","UNKNOWN00001"," STOCK0000001 ","NOROWS000001","STOCK0000002"]}`)
			Expect(found).To(HaveLen(4))
			Expect(found[0].CompositeFigi).To(Equal("STOCK0000002"))
			Expect(found[0].Prices).To(HaveLen(1))
			Expect(found[1].Status).To(Equal(openapi.SecurityPricesUnknown))
			Expect(found[2].CompositeFigi).To(Equal("STOCK0000001"))
			Expect(found[2].Prices).To(HaveLen(2))
			Expect(found[3].Status).To(Equal(openapi.SecurityPricesNoData))
			Expect(reader.knownCalls).To(Equal([][]string{{"UNKNOWN00001", "NOROWS000001"}}))
		})

		It("uses the requested range and fields", func() {
			found := entries(`{"figis":["STOCK0000001","STOCK0000002"],"from":"2024-01-01","to":"2024-03-14","fields":["volume"]}`)
			Expect(reader.from).To(Equal("2024-01-01"))
			Expect(reader.to).To(Equal("2024-03-14"))
			Expect(found[0].Prices[0].Volume).To(HaveValue(Equal(int64(1000))))
			Expect(found[0].Prices[0].Close).To(BeNil())
			Expect(reader.knownCalls).To(BeEmpty())
		})

		figiList := func(count int) string {
			figis := make([]string, count)
			for i := range figis {
				figis[i] = fmt.Sprintf(`"FIGI%08d"`, i)
			}
			return `{"figis":[` + strings.Join(figis, ",") + `]}`
		}

		It("accepts exactly 100 FIGIs", func() {
			Expect(entries(figiList(100))).To(HaveLen(100))
		})

		DescribeTable("rejects an invalid request with 422",
			func(body string) {
				status, _ := send(reader, "POST", "/security/prices", body)
				Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
				Expect(reader.figis).To(BeNil())
			},
			Entry("malformed JSON", `{"figis":`),
			Entry("missing figis", `{}`),
			Entry("blank FIGI", `{"figis":[" "]}`),
			Entry("more than 100 FIGIs", figiList(101)),
			Entry("malformed from", `{"figis":["STOCK0000001"],"from":"03/15/2024"}`),
			Entry("from after to", `{"figis":["STOCK0000001"],"from":"2024-02-01","to":"2024-01-01"}`),
			Entry("unknown field", `{"figis":["STOCK0000001"],"fields":["vwap"]}`),
		)

		It("accepts 100,000 rows and rejects one more", func() {
			reader.rows = make([]api.PriceRow, 100_000)
			for i := range reader.rows {
				reader.rows[i] = priceRow("STOCK0000001", "2024-03-14", 100)
			}
			Expect(entries(`{"figis":["STOCK0000001"]}`)[0].Prices).To(HaveLen(100_000))

			reader.rows = append(reader.rows, reader.rows[0])
			status, body := send(reader, "POST", "/security/prices", `{"figis":["STOCK0000001"]}`)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(body).To(ContainSubstring("100000"))
		})
	})

	DescribeTable("returns 500 when reading fails",
		func(failing *fakePriceReader) {
			status, _ := send(failing, "GET", "/security/STOCK0000001/prices", "")
			Expect(status).To(Equal(fiber.StatusInternalServerError))
		},
		Entry("prices", &fakePriceReader{pricesErr: errors.New("boom")}),
		Entry("assets", &fakePriceReader{knownErr: errors.New("boom")}),
	)

	It("returns 501 when no reader is configured", func() {
		status, _ := send(nil, "GET", "/security/STOCK0000001/prices", "")
		Expect(status).To(Equal(fiber.StatusNotImplemented))
		status, _ = send(nil, "POST", "/security/prices", `{"figis":["STOCK0000001"]}`)
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})
})
