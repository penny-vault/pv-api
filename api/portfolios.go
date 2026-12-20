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
	"github.com/gofiber/fiber/v3"

	"github.com/penny-vault/pv-api/alert"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/push"
)

// RegisterPortfolioRoutes mounts every portfolio endpoint as stubs (501).
// Kept for test harnesses that do not supply a pool.
func RegisterPortfolioRoutes(r fiber.Router) {
	r.Get("/portfolios", stubPortfolio)
	r.Post("/portfolios", stubPortfolio)
	r.Get("/portfolios/:slug", stubPortfolio)
	r.Patch("/portfolios/:slug", stubPortfolio)
	r.Delete("/portfolios/:slug", stubPortfolio)
	r.Get("/portfolios/:slug/summary", stubPortfolio)
	r.Get("/portfolios/:slug/drawdowns", stubPortfolio)
	r.Get("/portfolios/:slug/statistics", stubPortfolio)
	r.Get("/portfolios/:slug/metrics", stubPortfolio)
	r.Get("/portfolios/:slug/performance", stubPortfolio)
	r.Get("/portfolios/:slug/transactions", stubPortfolio)
	r.Get("/portfolios/:slug/trailing-returns", stubPortfolio)
	r.Get("/portfolios/:slug/holdings", stubPortfolio)
	r.Get("/portfolios/:slug/holdings/history", stubPortfolio)
	r.Get("/portfolios/:slug/holdings-impact", stubPortfolio)
	r.Get("/portfolios/:slug/securities", stubPortfolio)
	r.Get("/portfolios/:slug/securities/returns", stubPortfolio)
	r.Get("/portfolios/:slug/style", stubPortfolio)
	r.Get("/portfolios/:slug/style/history", stubPortfolio)
	r.Get("/portfolios/:slug/holdings/:date", stubPortfolio)
	r.Get("/portfolios/:slug/prediction", stubPortfolio)
	r.Get("/portfolios/:slug/target-allocation", stubPortfolio)
	r.Post("/portfolios/:slug/upgrade", stubPortfolio)
	r.Post("/portfolios/:slug/run", stubPortfolio)
	r.Post("/portfolios/:slug/email-summary", stubPortfolio) // real path: RegisterAlertRoutesWith
	r.Get("/portfolios/:slug/runs", stubPortfolio)
	r.Get("/portfolios/:slug/runs/:runId", stubPortfolio)
	r.Get("/portfolios/:slug/runs/:runId/progress", stubPortfolio)
	r.Get("/portfolios/:slug/notification-preferences", stubPortfolio)
	r.Patch("/portfolios/:slug/notification-preferences", stubPortfolio)
	r.Get("/devices", stubPortfolio)
	r.Post("/devices", stubPortfolio)
	r.Delete("/devices/:token", stubPortfolio)
}

// RegisterPortfolioRoutesWith mounts all portfolio endpoints backed by h.
func RegisterPortfolioRoutesWith(r fiber.Router, h *portfolio.Handler) {
	r.Get("/portfolios", h.List)
	r.Post("/portfolios", h.Create)
	r.Get("/portfolios/:slug", h.Get)
	r.Patch("/portfolios/:slug", h.Patch)
	r.Delete("/portfolios/:slug", h.Delete)
	r.Get("/portfolios/:slug/summary", h.Summary)
	r.Get("/portfolios/:slug/drawdowns", h.Drawdowns)
	r.Get("/portfolios/:slug/statistics", h.Statistics)
	r.Get("/portfolios/:slug/metrics", h.Metrics)
	r.Get("/portfolios/:slug/trailing-returns", h.TrailingReturns)
	r.Get("/portfolios/:slug/holdings", h.Holdings)
	r.Get("/portfolios/:slug/holdings/history", h.HoldingsHistory) // MUST precede :date
	r.Get("/portfolios/:slug/holdings/:date", h.HoldingsAsOf)
	r.Get("/portfolios/:slug/holdings-impact", h.HoldingsImpact)
	r.Get("/portfolios/:slug/securities", h.Securities)
	r.Get("/portfolios/:slug/securities/returns", h.SecurityReturns)
	r.Get("/portfolios/:slug/style", h.Style)
	r.Get("/portfolios/:slug/style/history", h.StyleHistory)
	r.Get("/portfolios/:slug/prediction", h.Prediction)
	r.Get("/portfolios/:slug/target-allocation", h.TargetAllocation)
	r.Get("/portfolios/:slug/performance", h.Performance)
	r.Get("/portfolios/:slug/transactions", h.Transactions)
	r.Post("/portfolios/:slug/upgrade", h.Upgrade)
	r.Post("/portfolios/:slug/run", h.CreateRun)
	r.Get("/portfolios/:slug/runs", h.ListRuns)
	r.Get("/portfolios/:slug/runs/:runId", h.GetRun)
	r.Get("/portfolios/:slug/runs/:runId/progress", h.StreamRunProgress)
}

// RegisterPushRoutesWith mounts device registration and notification
// preference endpoints backed by h.
func RegisterPushRoutesWith(r fiber.Router, h *push.Handler) {
	r.Get("/devices", h.ListDevices)
	r.Post("/devices", h.RegisterDevice)
	r.Delete("/devices/:token", h.DeleteDevice)
	r.Get("/portfolios/:slug/notification-preferences", h.GetPreferences)
	r.Patch("/portfolios/:slug/notification-preferences", h.PatchPreferences)
}

// RegisterAlertRoutesWith mounts alert CRUD endpoints backed by h.
func RegisterAlertRoutesWith(r fiber.Router, h *alert.AlertHandler) {
	r.Post("/portfolios/:slug/alerts", h.Create)
	r.Get("/portfolios/:slug/alerts", h.List)
	r.Patch("/portfolios/:slug/alerts/:alertId", h.Update)
	r.Delete("/portfolios/:slug/alerts/:alertId", h.Delete)
	r.Post("/portfolios/:slug/email-summary", h.SendSummary)
}

// RegisterPublicAlertRoutesWith mounts unauthenticated alert endpoints on the
// root router. These routes must be registered before the auth middleware group.
func RegisterPublicAlertRoutesWith(r fiber.Router, h *alert.AlertHandler) {
	r.Get("/api/alerts/unsubscribe", h.Unsubscribe)
}

func stubPortfolio(c fiber.Ctx) error { return WriteProblem(c, ErrNotImplemented) }
