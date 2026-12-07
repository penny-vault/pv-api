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

package push_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/push"
	"github.com/penny-vault/pv-api/types"
)

type ownedPortfolios struct {
	rows []portfolio.Portfolio
}

func (o ownedPortfolios) Get(_ context.Context, ownerSub, slug string) (portfolio.Portfolio, error) {
	for _, p := range o.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			return p, nil
		}
	}
	return portfolio.Portfolio{}, portfolio.ErrNotFound
}

var _ = Describe("Handler", func() {
	var (
		store       *memoryStore
		app         *fiber.App
		caller      string
		portfolioID uuid.UUID
		validToken  = strings.Repeat("ab", 32)
	)

	request := func(method, path string, body any) (*http.Response, []byte) {
		var reader io.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			Expect(err).NotTo(HaveOccurred())
			reader = bytes.NewReader(encoded)
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		responseBody, _ := io.ReadAll(resp.Body)
		return resp, responseBody
	}

	registration := func(token string) map[string]any {
		return map[string]any{
			"token": token, "platform": "ios", "environment": "production",
			"appVersion": "1.0 (42)", "locale": "en_US",
		}
	}

	BeforeEach(func() {
		store = newMemoryStore()
		caller = "auth0|alice"
		portfolioID = uuid.New()
		portfolios := ownedPortfolios{rows: []portfolio.Portfolio{{ID: portfolioID, OwnerSub: "auth0|alice", Slug: "adm"}}}
		handler := push.NewHandler(portfolios, store, store)

		app = fiber.New()
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, caller)
			return c.Next()
		})
		app.Get("/devices", handler.ListDevices)
		app.Post("/devices", handler.RegisterDevice)
		app.Delete("/devices/:token", handler.DeleteDevice)
		app.Get("/portfolios/:slug/notification-preferences", handler.GetPreferences)
		app.Patch("/portfolios/:slug/notification-preferences", handler.PatchPreferences)
	})

	Describe("POST /devices", func() {
		It("registers a device, storing the token in lowercase", func() {
			resp, body := request("POST", "/devices", registration(strings.ToUpper(validToken)))
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

			var device openapi.Device
			Expect(json.Unmarshal(body, &device)).To(Succeed())
			Expect(device.Token).To(Equal(validToken))
			Expect(device.Platform).To(Equal(openapi.Ios))
			Expect(device.Environment).To(Equal(openapi.Production))
			Expect(device.AppVersion).To(Equal("1.0 (42)"))
			Expect(device.Locale).To(Equal("en_US"))
			Expect(device.CreatedAt.IsZero()).To(BeFalse())
		})

		It("moves a token registered by another user to the caller", func() {
			caller = "auth0|bob"
			resp, _ := request("POST", "/devices", registration(validToken))
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

			caller = "auth0|alice"
			resp, _ = request("POST", "/devices", registration(validToken))
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

			bobs, _ := store.ListDevices(context.Background(), "auth0|bob")
			alices, _ := store.ListDevices(context.Background(), "auth0|alice")
			Expect(bobs).To(BeEmpty())
			Expect(alices).To(HaveLen(1))
		})

		DescribeTable("rejects an invalid registration with 422",
			func(field string, value any) {
				body := registration(validToken)
				body[field] = value
				resp, _ := request("POST", "/devices", body)
				Expect(resp.StatusCode).To(Equal(fiber.StatusUnprocessableEntity))
			},
			Entry("short token", "token", "abcd"),
			Entry("non-hex token", "token", strings.Repeat("zz", 32)),
			Entry("unknown platform", "platform", "android"),
			Entry("unknown environment", "environment", "staging"),
			Entry("empty app version", "appVersion", ""),
			Entry("empty locale", "locale", ""),
		)

		It("rejects malformed JSON with 400", func() {
			req := httptest.NewRequest("POST", "/devices", strings.NewReader("{"))
			resp, err := app.Test(req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.StatusCode).To(Equal(fiber.StatusBadRequest))
		})
	})

	Describe("GET /devices", func() {
		It("lists only the caller's devices", func() {
			request("POST", "/devices", registration(validToken))
			caller = "auth0|bob"
			request("POST", "/devices", registration(strings.Repeat("cd", 32)))

			caller = "auth0|alice"
			resp, body := request("GET", "/devices", nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))
			var devices []openapi.Device
			Expect(json.Unmarshal(body, &devices)).To(Succeed())
			Expect(devices).To(HaveLen(1))
			Expect(devices[0].Token).To(Equal(validToken))
		})

		It("returns an empty array, not null, when there are none", func() {
			_, body := request("GET", "/devices", nil)
			Expect(string(body)).To(Equal("[]"))
		})
	})

	Describe("DELETE /devices/{token}", func() {
		It("removes the caller's device", func() {
			request("POST", "/devices", registration(validToken))
			resp, _ := request("DELETE", "/devices/"+validToken, nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusNoContent))
			devices, _ := store.ListDevices(context.Background(), "auth0|alice")
			Expect(devices).To(BeEmpty())
		})

		It("returns 404 for another user's device and leaves it", func() {
			caller = "auth0|bob"
			request("POST", "/devices", registration(validToken))

			caller = "auth0|alice"
			resp, _ := request("DELETE", "/devices/"+validToken, nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
			bobs, _ := store.ListDevices(context.Background(), "auth0|bob")
			Expect(bobs).To(HaveLen(1))
		})

		It("returns 404 for a token that is not hex", func() {
			resp, _ := request("DELETE", "/devices/not-a-token", nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
		})
	})

	Describe("notification preferences", func() {
		It("defaults every kind to on", func() {
			resp, body := request("GET", "/portfolios/adm/notification-preferences", nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))
			var prefs openapi.NotificationPreferences
			Expect(json.Unmarshal(body, &prefs)).To(Succeed())
			Expect(prefs).To(Equal(openapi.NotificationPreferences{AllocationChanged: true, RunFailed: true, UpcomingTrades: true}))
		})

		It("changes only the fields present in the PATCH body", func() {
			resp, body := request("PATCH", "/portfolios/adm/notification-preferences", map[string]any{"runFailed": false})
			Expect(resp.StatusCode).To(Equal(fiber.StatusOK))
			var prefs openapi.NotificationPreferences
			Expect(json.Unmarshal(body, &prefs)).To(Succeed())
			Expect(prefs).To(Equal(openapi.NotificationPreferences{AllocationChanged: true, RunFailed: false, UpcomingTrades: true}))

			_, body = request("PATCH", "/portfolios/adm/notification-preferences", map[string]any{"upcomingTrades": false})
			Expect(json.Unmarshal(body, &prefs)).To(Succeed())
			Expect(prefs).To(Equal(openapi.NotificationPreferences{AllocationChanged: true, RunFailed: false, UpcomingTrades: false}))

			stored, _ := store.GetPreferences(context.Background(), portfolioID)
			Expect(stored.RunFailed).To(BeFalse())
		})

		It("returns 404 for a portfolio the caller does not own", func() {
			caller = "auth0|bob"
			resp, _ := request("GET", "/portfolios/adm/notification-preferences", nil)
			Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
			resp, _ = request("PATCH", "/portfolios/adm/notification-preferences", map[string]any{"runFailed": false})
			Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
		})
	})
})
