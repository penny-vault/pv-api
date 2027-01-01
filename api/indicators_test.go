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
	"io"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/openapi"
)

// fakeIndicatorReader stands in for the whole economic_indicators view. When
// release is set, each read waits for it to close.
type fakeIndicatorReader struct {
	mu           sync.Mutex
	observations map[string][]api.IndicatorObservation
	err          error
	calls        []indicatorCall
	release      chan struct{}
}

func (f *fakeIndicatorReader) IndicatorSeries(_ context.Context, series string, from time.Time) ([]api.IndicatorObservation, error) {
	f.mu.Lock()
	f.calls = append(f.calls, indicatorCall{series: series, from: from})
	release := f.release
	f.mu.Unlock()
	if release != nil {
		<-release
	}
	return f.observations[series], f.err
}

func (f *fakeIndicatorReader) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func observed(date string, value float64) api.IndicatorObservation {
	return api.IndicatorObservation{Date: marketDate(date), Value: value}
}

var testIndicators = []api.Indicator{
	{Series: "FOOD", Name: "Food", Units: "Index 2000=100", Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "GAPPED", Name: "Gapped", Units: "Index 2000=100", Frequency: openapi.IndicatorMonthly, SeasonallyAdjusted: true, PriceIndex: true},
	{Series: "YOUNG", Name: "Young", Units: "Index 2000=100", Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "YIELD", Name: "Yield", Units: "Percent", Frequency: openapi.IndicatorDaily},
	{Series: "PRICES", Name: "Prices", Units: "Index 2000=100", Frequency: openapi.IndicatorQuarterly, PriceIndex: true},
	{Series: "EMPTY", Name: "Empty", Units: "Index 2000=100", Frequency: openapi.IndicatorMonthly, PriceIndex: true},
}

func testIndicatorObservations() map[string][]api.IndicatorObservation {
	return map[string][]api.IndicatorObservation{
		// (133.1 / 100) ^ (1/3) = 1.1, and 133.1 / 110 = 1.21. The rows on
		// either side of each comparison month must not be used.
		"FOOD": {
			observed("1950-01-01", 10),
			observed("2022-12-01", 90),
			observed("2023-01-01", 100),
			observed("2023-02-01", 95),
			observed("2024-12-01", 105),
			observed("2025-01-01", 110),
			observed("2025-02-01", 115),
			observed("2026-01-01", 133.1),
		},
		// No 2025-01, and 12 rows back from the latest is 2024-12.
		"GAPPED": {
			observed("2023-01-01", 100),
			observed("2024-12-01", 120),
			observed("2025-02-01", 121),
			observed("2025-03-01", 122),
			observed("2025-04-01", 123),
			observed("2025-05-01", 124),
			observed("2025-06-01", 125),
			observed("2025-07-01", 126),
			observed("2025-08-01", 127),
			observed("2025-09-01", 128),
			observed("2025-10-01", 129),
			observed("2025-11-01", 130),
			observed("2025-12-01", 131),
			observed("2026-01-01", 133.1),
		},
		"YOUNG": {
			observed("2025-01-01", 200),
			observed("2026-01-01", 210),
		},
		"YIELD": {
			observed("2025-03-09", 4.18),
			observed("2026-03-09", 4.84),
		},
		"PRICES": {
			observed("1947-01-01", 20),
			observed("2024-10-01", 100),
			observed("2025-10-01", 103),
		},
		"UNLISTED": {observed("2026-01-01", 1)},
	}
}

var _ = Describe("Indicators endpoints", func() {
	var (
		reader *fakeIndicatorReader
		now    time.Time
		app    *fiber.App
	)

	BeforeEach(func() {
		reader = &fakeIndicatorReader{observations: testIndicatorObservations()}
		// Tuesday 2026-03-10, an hour after the daily refresh.
		now = time.Date(2026, time.March, 10, 22, 0, 0, 0, marketcal.NewYork)
		app = fiber.New()
		api.RegisterIndicatorRoutes(app, api.IndicatorRoutesConfig{
			Indicators: testIndicators,
			Reader:     reader,
			Now:        func() time.Time { return now },
		})
	})

	get := func(path string) (int, string, string) {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil), fiber.TestConfig{Timeout: 10 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body), resp.Header.Get("Cache-Control")
	}

	list := func() map[string]openapi.Indicator {
		status, body, _ := get("/indicators")
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded []openapi.Indicator
		Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
		bySeries := make(map[string]openapi.Indicator, len(decoded))
		for index, indicator := range decoded {
			Expect(indicator.Series).To(Equal(testIndicators[index].Series))
			bySeries[indicator.Series] = indicator
		}
		Expect(bySeries).To(HaveLen(len(testIndicators)))
		return bySeries
	}

	history := func(path string) openapi.IndicatorHistory {
		status, body, _ := get(path)
		Expect(status).To(Equal(fiber.StatusOK), body)
		var decoded openapi.IndicatorHistory
		Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
		return decoded
	}

	dates := func(history openapi.IndicatorHistory) []string {
		observationDates := make([]string, 0, len(history.Observations))
		for _, observation := range history.Observations {
			observationDates = append(observationDates, observation.Date.String())
		}
		return observationDates
	}

	Describe("GET /indicators", func() {
		It("describes each series and its latest value", func() {
			gapped := list()["GAPPED"]
			Expect(gapped.Name).To(Equal("Gapped"))
			Expect(gapped.Units).To(Equal("Index 2000=100"))
			Expect(gapped.Frequency).To(Equal(openapi.IndicatorMonthly))
			Expect(gapped.SeasonallyAdjusted).To(BeTrue())
			Expect(gapped.LatestValue).To(HaveValue(Equal(133.1)))
			Expect(gapped.LatestDate.String()).To(Equal("2026-01-01"))
		})

		It("computes the 12-month change and the annualized 3-year change", func() {
			changes := list()["FOOD"].Changes
			Expect(changes.TwelveMonth).To(HaveValue(BeNumerically("~", 0.21, 1e-12)))
			Expect(changes.ThreeYearAverage).To(HaveValue(BeNumerically("~", 0.1, 1e-12)))
		})

		It("gives null, not a neighboring month's change, when the comparison month is missing", func() {
			changes := list()["GAPPED"].Changes
			Expect(changes.TwelveMonth).To(BeNil())
			Expect(changes.ThreeYearAverage).To(HaveValue(BeNumerically("~", 0.1, 1e-12)))

			reader.observations["GAPPED"] = reader.observations["GAPPED"][1:]
			now = now.Add(24 * time.Hour)
			Expect(list()["GAPPED"].Changes.ThreeYearAverage).To(BeNil())
		})

		It("gives a null 3-year change to a series with too little history", func() {
			changes := list()["YOUNG"].Changes
			Expect(changes.TwelveMonth).To(HaveValue(BeNumerically("~", 0.05, 1e-12)))
			Expect(changes.ThreeYearAverage).To(BeNil())
		})

		It("leaves the changes out for a rate, whose values stay as published", func() {
			yield := list()["YIELD"]
			Expect(yield.Changes).To(BeNil())
			Expect(yield.LatestValue).To(HaveValue(Equal(4.84)))
		})

		It("lists a series with no rows with nulls", func() {
			_, body, _ := get("/indicators")
			var decoded []json.RawMessage
			Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed())
			Expect(decoded[len(decoded)-1]).To(MatchJSON(`{
				"series": "EMPTY", "name": "Empty", "units": "Index 2000=100",
				"frequency": "monthly", "seasonallyAdjusted": false,
				"latestValue": null, "latestDate": null,
				"changes": {"twelveMonth": null, "threeYearAverage": null}
			}`))
		})

		It("leaves out a series that is in the database but not listed", func() {
			_, body, _ := get("/indicators")
			Expect(body).NotTo(ContainSubstring("UNLISTED"))
		})
	})

	Describe("GET /indicators/{series}", func() {
		It("returns the summary and the last 10 years, oldest first, by default", func() {
			food := history("/indicators/FOOD")
			Expect(food.Name).To(Equal("Food"))
			Expect(food.LatestValue).To(HaveValue(Equal(133.1)))
			Expect(food.Changes.TwelveMonth).To(HaveValue(BeNumerically("~", 0.21, 1e-12)))
			Expect(dates(food)).To(Equal([]string{
				"2022-12-01", "2023-01-01", "2023-02-01", "2024-12-01", "2025-01-01", "2025-02-01", "2026-01-01",
			}))
			Expect(food.Observations[0].Value).To(Equal(90.0))
		})

		It("limits the observations to from and to, inclusive, and nothing else", func() {
			food := history("/indicators/FOOD?from=2023-01-01&to=2024-12-01")
			Expect(dates(food)).To(Equal([]string{"2023-01-01", "2023-02-01", "2024-12-01"}))
			Expect(food.LatestDate.String()).To(Equal("2026-01-01"))
			Expect(food.Changes.ThreeYearAverage).To(HaveValue(BeNumerically("~", 0.1, 1e-12)))
		})

		It("starts 10 years before to when only to is given", func() {
			Expect(dates(history("/indicators/FOOD?to=1960-01-01"))).To(Equal([]string{"1950-01-01"}))
			Expect(dates(history("/indicators/FOOD?to=1960-01-02"))).To(BeEmpty())
		})

		It("returns the full history of a monthly or quarterly series", func() {
			Expect(dates(history("/indicators/FOOD?from=1900-01-01"))).To(HaveLen(8))
			Expect(dates(history("/indicators/PRICES?from=1900-01-01"))).To(HaveLen(3))
		})

		It("caps a daily series at 30 years", func() {
			status, _, _ := get("/indicators/YIELD?from=1996-03-10")
			Expect(status).To(Equal(fiber.StatusOK))
			status, body, _ := get("/indicators/YIELD?from=1996-03-09")
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(body).To(ContainSubstring("30 years"))
		})

		DescribeTable("rejects a bad range",
			func(query string) {
				status, body, _ := get("/indicators/FOOD?" + query)
				Expect(status).To(Equal(fiber.StatusUnprocessableEntity), body)
			},
			Entry("from after to", "from=2025-02-01&to=2025-01-01"),
			Entry("from is not a date", "from=January"),
			Entry("to is not a date", "to=2025-13-01"),
		)

		It("returns an empty list, not null, for a series with no rows", func() {
			_, body, _ := get("/indicators/EMPTY")
			Expect(body).To(ContainSubstring(`"observations":[]`))
			Expect(body).To(ContainSubstring(`"latestValue":null`))
		})

		It("answers 404, without reading, for a series that is in the database but not listed", func() {
			status, _, _ := get("/indicators/UNLISTED")
			Expect(status).To(Equal(fiber.StatusNotFound))
			Expect(reader.calls).To(BeEmpty())
		})
	})

	Describe("caching", func() {
		It("serves both endpoints from one load until the next daily refresh", func() {
			_, _, cacheControl := get("/indicators/FOOD?from=2025-01-01")
			// Wednesday 21:00 is 23 hours away.
			Expect(cacheControl).To(Equal("private, max-age=82800"))
			list()
			Expect(reader.calls).To(HaveLen(len(testIndicators)))

			now = now.Add(22 * time.Hour)
			_, _, cacheControl = get("/indicators/FOOD")
			Expect(cacheControl).To(Equal("private, max-age=3600"))

			now = now.Add(time.Hour)
			calls := reader.callCount()
			get("/indicators/FOOD")
			Expect(reader.callCount()).To(Equal(calls + 1))
		})

		It("retries a series with no rows soon, without reloading the others", func() {
			_, _, cacheControl := get("/indicators")
			Expect(cacheControl).To(Equal("private, max-age=900"))

			reader.observations["EMPTY"] = []api.IndicatorObservation{observed("2026-01-01", 50)}
			now = now.Add(15 * time.Minute)
			Expect(list()["EMPTY"].LatestValue).To(HaveValue(Equal(50.0)))
			Expect(reader.calls).To(HaveLen(len(testIndicators) + 1))
		})

		It("shares one load among concurrent requests", func() {
			reader.release = make(chan struct{})
			const requests = 5
			statuses := make(chan int, requests)
			for range requests {
				go func() {
					defer GinkgoRecover()
					status, _, _ := get("/indicators/FOOD")
					statuses <- status
				}()
			}
			Eventually(reader.callCount).Should(Equal(1))
			Consistently(reader.callCount, 200*time.Millisecond).Should(Equal(1))
			close(reader.release)
			for range requests {
				Eventually(statuses, 5*time.Second).Should(Receive(Equal(fiber.StatusOK)))
			}
			Expect(reader.callCount()).To(Equal(1))
		})

		It("does not cache an error", func() {
			reader.err = errors.New("database unavailable")
			for _, path := range []string{"/indicators", "/indicators/FOOD"} {
				status, _, _ := get(path)
				Expect(status).To(Equal(fiber.StatusInternalServerError), path)
			}
			reader.err = nil
			for _, path := range []string{"/indicators", "/indicators/FOOD"} {
				status, _, _ := get(path)
				Expect(status).To(Equal(fiber.StatusOK), path)
			}
		})
	})

	It("answers 501 without a pv-data database", func() {
		app = fiber.New()
		api.RegisterIndicatorRoutes(app, api.IndicatorRoutesConfig{Indicators: testIndicators, Now: time.Now})
		for _, path := range []string{"/indicators", "/indicators/FOOD"} {
			status, _, _ := get(path)
			Expect(status).To(Equal(fiber.StatusNotImplemented), path)
		}
	})
})

var _ = Describe("Indicators", func() {
	It("lists the consumer price indexes in order, only the first seasonally adjusted", func() {
		series := make([]string, 0, len(api.Indicators))
		for index, indicator := range api.Indicators {
			series = append(series, indicator.Series)
			if index < 9 {
				Expect(indicator.SeasonallyAdjusted).To(Equal(indicator.Series == "CPIAUCSL"), indicator.Series)
				Expect(indicator.PriceIndex).To(BeTrue(), indicator.Series)
			}
		}
		Expect(series[:9]).To(Equal([]string{
			"CPIAUCSL", "CPIAUCNS", "CPIUFDNS", "CUUR0000SAF11", "CUUR0000SEFV",
			"CUUR0000SAH2", "CPITRNNS", "CPIMEDNS", "CPIRECNS",
		}))
	})

	It("describes every series completely, once", func() {
		seen := map[string]bool{}
		for _, indicator := range api.Indicators {
			Expect(seen).NotTo(HaveKey(indicator.Series))
			seen[indicator.Series] = true
			Expect(indicator.Name).NotTo(BeEmpty(), indicator.Series)
			Expect(indicator.Units).NotTo(BeEmpty(), indicator.Series)
			Expect(indicator.Frequency.Valid()).To(BeTrue(), indicator.Series)
			if indicator.PriceIndex {
				Expect(indicator.Frequency).To(
					BeElementOf(openapi.IndicatorMonthly, openapi.IndicatorQuarterly), indicator.Series)
			}
		}
	})
})
