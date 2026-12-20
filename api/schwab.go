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
	"net/url"
	"path"
	"strings"

	"github.com/gofiber/fiber/v3"
)

const (
	// schwabCallbackPath is the path of the redirect URI registered with Schwab.
	schwabCallbackPath = "/schwab/callback"

	// schwabAppCallback is where a sign-in is passed on to. It is a constant so
	// that no request can redirect anywhere but the Penny Vault app.
	schwabAppCallback = "com.pennyvault.app://api.pennyvault.com" + schwabCallbackPath

	redacted = "REDACTED"
)

// SchwabCallback sends a Schwab sign-in back to the Penny Vault app. iOS
// catches the redirect from Schwab before it loads only when it has verified
// this host's associated domain; otherwise the redirect loads from here.
//
// The query holds a one-time authorization code. It is copied as received,
// because decoding and re-encoding could change the code, and it must not be
// logged or stored.
func SchwabCallback(c fiber.Ctx) error {
	target := schwabAppCallback
	if query := string(c.Request().URI().QueryString()); query != "" {
		target += "?" + query
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderReferrerPolicy, "no-referrer")
	c.Set(fiber.HeaderLocation, target)
	c.Status(fiber.StatusFound)
	return nil
}

// loggableQuery returns the query to log for a request to requestPath: masked
// under /schwab/, unchanged anywhere else.
func loggableQuery(requestPath, query string) string {
	if query == "" || !isSchwabPath(requestPath) {
		return query
	}
	return maskQuery(query)
}

// loggableReferer returns the Referer header to log. The query of a URL under
// /schwab/ is masked and its fragment dropped.
func loggableReferer(referer string) string {
	end := strings.IndexAny(referer, "?#")
	if end < 0 {
		return referer
	}
	address := referer[:end]
	if parsed, err := url.Parse(address); err == nil {
		if !isSchwabPath(parsed.Path) {
			return referer
		}
	} else if !strings.Contains(strings.ToLower(address), "/schwab") {
		return referer
	}

	if referer[end] == '#' {
		return address
	}
	query, _, _ := strings.Cut(referer[end+1:], "#")
	return address + "?" + maskQuery(query)
}

// isSchwabPath reports whether requestPath is /schwab or under it, in any
// letter case and however it is escaped.
func isSchwabPath(requestPath string) bool {
	if decoded, err := url.PathUnescape(requestPath); err == nil {
		requestPath = decoded
	}
	requestPath = strings.ToLower(requestPath)
	for _, candidate := range []string{requestPath, path.Clean("/" + requestPath)} {
		if candidate == "/schwab" || strings.HasPrefix(candidate, "/schwab/") {
			return true
		}
	}
	return false
}

// maskQuery keeps the parameter names of a query and replaces their values.
// Only the value of error stays, to diagnose a refused sign-in. A parameter
// without a value is masked whole, as it could be a piece of the code. A query
// that can't be parsed is masked altogether.
func maskQuery(query string) string {
	if query == "" {
		return ""
	}
	if _, err := url.ParseQuery(query); err != nil {
		return redacted
	}
	params := strings.Split(query, "&")
	for i, param := range params {
		name, _, hasValue := strings.Cut(param, "=")
		switch {
		case param == "", name == "error" && hasValue:
		case !hasValue:
			params[i] = redacted
		default:
			params[i] = name + "=" + redacted
		}
	}
	return strings.Join(params, "&")
}
