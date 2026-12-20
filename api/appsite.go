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
)

// appleAppSiteAssociation associates this host with the Penny Vault Apple app
// (team MBF983NJY2) for web credentials. The app needs it to open a broker's
// sign-in page in the system sign-in window with a callback on this host,
// such as https://api.pennyvault.com/schwab/callback. The window catches that
// callback before it loads once iOS has verified this host. Until then the
// callback loads from this server, broker's authorization code included, and
// SchwabCallback passes it on to the app.
const appleAppSiteAssociation = `{"webcredentials":{"apps":["MBF983NJY2.com.pennyvault.app"]}}`

// AppleAppSiteAssociation serves the apple-app-site-association file. Apple
// requires it unauthenticated, at /.well-known/, as application/json.
func AppleAppSiteAssociation(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.SendString(appleAppSiteAssociation)
}
