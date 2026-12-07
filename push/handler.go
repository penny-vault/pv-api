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

package push

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/types"
)

const (
	maxAppVersionLength = 64
	maxLocaleLength     = 35
)

// deviceTokenPattern matches an APNs token as hex. Tokens are 32 bytes
// today, but Apple documents them as variable length.
var deviceTokenPattern = regexp.MustCompile(`^[0-9a-fA-F]{64,200}$`)

// PortfolioReader looks up one of the caller's portfolios.
type PortfolioReader interface {
	Get(ctx context.Context, ownerSub, slug string) (portfolio.Portfolio, error)
}

// Handler serves /devices and /portfolios/{slug}/notification-preferences.
type Handler struct {
	portfolios PortfolioReader
	devices    DeviceStore
	prefs      PreferenceStore
}

// NewHandler builds a Handler.
func NewHandler(portfolios PortfolioReader, devices DeviceStore, prefs PreferenceStore) *Handler {
	return &Handler{portfolios: portfolios, devices: devices, prefs: prefs}
}

// ListDevices implements GET /devices.
func (h *Handler) ListDevices(c fiber.Ctx) error {
	ownerSub, ok := subject(c)
	if !ok {
		return writeProblem(c, fiber.StatusUnauthorized, "Unauthorized", "missing subject")
	}
	devices, err := h.devices.ListDevices(c.Context(), ownerSub)
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	out := make([]openapi.Device, 0, len(devices))
	for _, d := range devices {
		out = append(out, deviceView(d))
	}
	return writeJSON(c, fiber.StatusOK, out)
}

// RegisterDevice implements POST /devices.
func (h *Handler) RegisterDevice(c fiber.Ctx) error {
	ownerSub, ok := subject(c)
	if !ok {
		return writeProblem(c, fiber.StatusUnauthorized, "Unauthorized", "missing subject")
	}
	var body openapi.DeviceRegistration
	if err := sonic.Unmarshal(c.Body(), &body); err != nil {
		return writeProblem(c, fiber.StatusBadRequest, "Bad Request", "invalid JSON body")
	}
	if detail := validateRegistration(body); detail != "" {
		return writeProblem(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity", detail)
	}

	stored, err := h.devices.UpsertDevice(c.Context(), Device{
		Token:       strings.ToLower(body.Token),
		OwnerSub:    ownerSub,
		Platform:    Platform(body.Platform),
		Environment: Environment(body.Environment),
		AppVersion:  body.AppVersion,
		Locale:      body.Locale,
	})
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	return writeJSON(c, fiber.StatusOK, deviceView(stored))
}

// validateRegistration returns a problem detail, or "" when body is valid.
func validateRegistration(body openapi.DeviceRegistration) string {
	switch {
	case !deviceTokenPattern.MatchString(body.Token):
		return "token must be 64 to 200 hex characters"
	case !body.Platform.Valid():
		return "platform must be one of: ios, ipados, macos"
	case !body.Environment.Valid():
		return "environment must be one of: sandbox, production"
	case body.AppVersion == "" || len(body.AppVersion) > maxAppVersionLength:
		return "appVersion must be 1 to 64 characters"
	case body.Locale == "" || len(body.Locale) > maxLocaleLength:
		return "locale must be 1 to 35 characters"
	}
	return ""
}

// DeleteDevice implements DELETE /devices/{token}.
func (h *Handler) DeleteDevice(c fiber.Ctx) error {
	ownerSub, ok := subject(c)
	if !ok {
		return writeProblem(c, fiber.StatusUnauthorized, "Unauthorized", "missing subject")
	}
	token := strings.ToLower(c.Params("token"))
	if !deviceTokenPattern.MatchString(token) {
		return writeProblem(c, fiber.StatusNotFound, "Not Found", "device not found")
	}
	removed, err := h.devices.DeleteDevice(c.Context(), ownerSub, token)
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	if !removed {
		return writeProblem(c, fiber.StatusNotFound, "Not Found", "device not found")
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// GetPreferences implements GET /portfolios/{slug}/notification-preferences.
func (h *Handler) GetPreferences(c fiber.Ctx) error {
	p, err := h.resolvePortfolio(c)
	if err != nil {
		return writeResolveProblem(c, err)
	}
	prefs, err := h.prefs.GetPreferences(c.Context(), p.ID)
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	return writeJSON(c, fiber.StatusOK, preferencesView(prefs))
}

// PatchPreferences implements PATCH /portfolios/{slug}/notification-preferences.
func (h *Handler) PatchPreferences(c fiber.Ctx) error {
	p, err := h.resolvePortfolio(c)
	if err != nil {
		return writeResolveProblem(c, err)
	}
	var body openapi.NotificationPreferencesPatch
	if err := sonic.Unmarshal(c.Body(), &body); err != nil {
		return writeProblem(c, fiber.StatusBadRequest, "Bad Request", "invalid JSON body")
	}
	prefs, err := h.prefs.PatchPreferences(c.Context(), p.ID, PreferencesPatch{
		AllocationChanged: body.AllocationChanged,
		RunFailed:         body.RunFailed,
		UpcomingTrades:    body.UpcomingTrades,
	})
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	return writeJSON(c, fiber.StatusOK, preferencesView(prefs))
}

var errNoSubject = errors.New("missing subject")

// resolvePortfolio returns the caller's portfolio named by the slug param.
func (h *Handler) resolvePortfolio(c fiber.Ctx) (portfolio.Portfolio, error) {
	ownerSub, ok := subject(c)
	if !ok {
		return portfolio.Portfolio{}, errNoSubject
	}
	slug := string([]byte(c.Params("slug")))
	return h.portfolios.Get(c.Context(), ownerSub, slug)
}

func writeResolveProblem(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, errNoSubject):
		return writeProblem(c, fiber.StatusUnauthorized, "Unauthorized", err.Error())
	case errors.Is(err, portfolio.ErrNotFound):
		return writeProblem(c, fiber.StatusNotFound, "Not Found", "portfolio not found")
	default:
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
}

// subject returns the authenticated Auth0 subject, copied off Fiber's
// reused request buffer.
func subject(c fiber.Ctx) (string, bool) {
	sub, ok := c.Locals(types.AuthSubjectKey{}).(string)
	if !ok || sub == "" {
		return "", false
	}
	return string([]byte(sub)), true
}

func deviceView(d Device) openapi.Device {
	return openapi.Device{
		Token:       d.Token,
		Platform:    openapi.DevicePlatform(d.Platform),
		Environment: openapi.DeviceEnvironment(d.Environment),
		AppVersion:  d.AppVersion,
		Locale:      d.Locale,
		CreatedAt:   d.CreatedAt.UTC(),
		LastSeenAt:  d.LastSeenAt.UTC(),
	}
}

func preferencesView(prefs Preferences) openapi.NotificationPreferences {
	return openapi.NotificationPreferences{
		AllocationChanged: prefs.AllocationChanged,
		RunFailed:         prefs.RunFailed,
		UpcomingTrades:    prefs.UpcomingTrades,
	}
}

func writeJSON(c fiber.Ctx, status int, v any) error {
	body, err := sonic.Marshal(v)
	if err != nil {
		return writeProblem(c, fiber.StatusInternalServerError, "Internal Server Error", err.Error())
	}
	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Status(status).Send(body)
}

func writeProblem(c fiber.Ctx, status int, title, detail string) error {
	body, _ := sonic.Marshal(struct {
		Type     string `json:"type"`
		Title    string `json:"title"`
		Status   int    `json:"status"`
		Detail   string `json:"detail,omitempty"`
		Instance string `json:"instance,omitempty"`
	}{Type: "about:blank", Title: title, Status: status, Detail: detail, Instance: c.Path()})
	c.Set(fiber.HeaderContentType, "application/problem+json")
	return c.Status(status).Send(body)
}
