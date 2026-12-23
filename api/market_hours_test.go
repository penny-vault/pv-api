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
	"errors"
	"io"
	"net/http/httptest"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/openapi"
)

type fakeMarketHolidayReader struct {
	holidays []api.MarketHoliday
	err      error
}

func (f fakeMarketHolidayReader) MarketHolidays(context.Context) ([]api.MarketHoliday, error) {
	return f.holidays, f.err
}

var _ = Describe("GET /market-hours", func() {
	calendar := fakeMarketHolidayReader{holidays: []api.MarketHoliday{
		{Name: "Independence Day", Date: time.Date(2025, 7, 4, 0, 0, 0, 0, time.UTC), CloseMinute: 16 * 60},
		{Name: "Thanksgiving Day", Date: time.Date(2025, 11, 27, 0, 0, 0, 0, time.UTC), CloseMinute: 16 * 60},
		{Name: "Day After Thanksgiving", Date: time.Date(2025, 11, 28, 0, 0, 0, 0, time.UTC), EarlyClose: true, CloseMinute: 13 * 60},
		{Name: "Christmas Day", Date: time.Date(2025, 12, 25, 0, 0, 0, 0, time.UTC), CloseMinute: 16 * 60},
	}}

	get := func(reader api.MarketHolidayReader, now, query string) (int, string) {
		instant, err := time.Parse(time.RFC3339, now)
		Expect(err).NotTo(HaveOccurred())
		app := fiber.New()
		api.RegisterMarketHoursRoutes(app, reader, func() time.Time { return instant })
		resp, err := app.Test(httptest.NewRequest("GET", "/market-hours"+query, nil),
			fiber.TestConfig{Timeout: 30 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(body)
	}

	hoursAt := func(now, query string) openapi.MarketHours {
		status, body := get(calendar, now, query)
		Expect(status).To(Equal(fiber.StatusOK), body)
		var hours openapi.MarketHours
		Expect(sonic.UnmarshalString(body, &hours)).To(Succeed())
		return hours
	}

	It("describes full, holiday, early-close and weekend days", func() {
		status, body := get(calendar, "2025-11-26T10:00:00-05:00", "?to=2025-11-29")
		Expect(status).To(Equal(fiber.StatusOK))
		Expect(body).To(MatchJSON(`{
			"asOf": "2025-11-26T15:00:00Z",
			"isOpen": true,
			"nextOpen": "2025-11-28T14:30:00Z",
			"nextClose": "2025-11-26T21:00:00Z",
			"timezone": "America/New_York",
			"holidaysKnown": {"from": "2025-07-04", "to": "2025-12-25"},
			"days": [
				{"date": "2025-11-26", "status": "open", "open": "2025-11-26T14:30:00Z", "close": "2025-11-26T21:00:00Z", "holiday": null},
				{"date": "2025-11-27", "status": "closed", "open": null, "close": null, "holiday": "Thanksgiving Day"},
				{"date": "2025-11-28", "status": "earlyClose", "open": "2025-11-28T14:30:00Z", "close": "2025-11-28T18:00:00Z", "holiday": "Day After Thanksgiving"},
				{"date": "2025-11-29", "status": "closed", "open": null, "close": null, "holiday": null}
			]
		}`))
	})

	DescribeTable("reports the state of the market at an instant",
		func(now string, isOpen bool, nextOpen, nextClose string) {
			hours := hoursAt(now, "")
			Expect(hours.IsOpen).To(Equal(isOpen))
			Expect(hours.NextOpen.Format(time.RFC3339)).To(Equal(nextOpen))
			Expect(hours.NextClose.Format(time.RFC3339)).To(Equal(nextClose))
		},
		Entry("before the open", "2025-11-25T09:29:59-05:00", false, "2025-11-25T14:30:00Z", "2025-11-25T21:00:00Z"),
		Entry("at the open", "2025-11-25T09:30:00-05:00", true, "2025-11-26T14:30:00Z", "2025-11-25T21:00:00Z"),
		Entry("just before the close", "2025-11-25T15:59:59-05:00", true, "2025-11-26T14:30:00Z", "2025-11-25T21:00:00Z"),
		Entry("at the close", "2025-11-25T16:00:00-05:00", false, "2025-11-26T14:30:00Z", "2025-11-26T21:00:00Z"),
		Entry("on a holiday", "2025-11-27T12:00:00-05:00", false, "2025-11-28T14:30:00Z", "2025-11-28T18:00:00Z"),
		Entry("after an early close", "2025-11-28T13:00:00-05:00", false, "2025-12-01T14:30:00Z", "2025-12-01T21:00:00Z"),
		Entry("over a daylight saving change", "2025-10-31T17:00:00-04:00", false, "2025-11-03T14:30:00Z", "2025-11-03T21:00:00Z"),
	)

	It("returns a week from today in New York by default", func() {
		// 02:00 UTC on the 26th is still the 25th in New York.
		days := hoursAt("2025-11-26T02:00:00Z", "").Days
		Expect(days).To(HaveLen(7))
		Expect(days[0].Date.Format(time.DateOnly)).To(Equal("2025-11-25"))
		Expect(days[6].Date.Format(time.DateOnly)).To(Equal("2025-12-01"))
	})

	It("follows New York through daylight saving time", func() {
		day := hoursAt("2025-11-26T15:00:00Z", "?from=2025-07-03&to=2025-07-03").Days[0]
		Expect(day.Open.Format(time.RFC3339)).To(Equal("2025-07-03T13:30:00Z"))
	})

	It("accepts a range of 366 days", func() {
		Expect(hoursAt("2025-11-26T15:00:00Z", "?from=2024-01-01&to=2024-12-31").Days).To(HaveLen(366))
	})

	DescribeTable("rejects a bad range",
		func(query, detail string) {
			status, body := get(calendar, "2025-11-26T15:00:00Z", query)
			Expect(status).To(Equal(fiber.StatusUnprocessableEntity))
			Expect(body).To(ContainSubstring(detail))
		},
		Entry("an unparseable date", "?from=tomorrow", "from"),
		Entry("from after to", "?from=2025-11-27&to=2025-11-26", "from must not be after to"),
		Entry("to before today without from", "?to=2025-11-25", "from must not be after to"),
		Entry("too many days", "?from=2024-01-01&to=2025-01-01", "366 days"),
	)

	It("fails rather than report holidays as trading days when the calendar is empty", func() {
		status, _ := get(fakeMarketHolidayReader{}, "2025-11-26T15:00:00Z", "")
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})

	It("responds 500 when the calendar cannot be read", func() {
		status, _ := get(fakeMarketHolidayReader{err: errors.New("connection refused")}, "2025-11-26T15:00:00Z", "")
		Expect(status).To(Equal(fiber.StatusInternalServerError))
	})

	It("responds 501 without a pv-data database", func() {
		status, _ := get(nil, "2025-11-26T15:00:00Z", "")
		Expect(status).To(Equal(fiber.StatusNotImplemented))
	})
})
