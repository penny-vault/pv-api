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
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/gofiber/fiber/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/penny-vault/pv-api/api"
	"github.com/penny-vault/pv-api/api/apitesting"
)

var _ = Describe("Schwab callback", func() {
	const (
		appCallback = "com.pennyvault.app://api.pennyvault.com/schwab/callback"
		signIn      = "code=C0.FAKECODE%40&session=fake-session&state=fake-state"
		maskedQuery = "code=REDACTED&session=REDACTED&state=REDACTED"
	)

	var (
		app  *fiber.App
		logs *bytes.Buffer
	)

	BeforeEach(func() {
		previous := log.Logger
		DeferCleanup(func() { log.Logger = previous })
		logs = &bytes.Buffer{}
		log.Logger = zerolog.New(logs)

		var err error
		app, err = api.NewApp(context.Background(), api.Config{
			Auth: api.AuthConfig{
				JWKSURL:  testJWKS.URL,
				Audience: apitesting.Audience,
				Issuer:   apitesting.Issuer,
			},
		})
		Expect(err).NotTo(HaveOccurred())
	})

	send := func(method, target, referer string) *http.Response {
		GinkgoHelper()
		req := httptest.NewRequest(method, target, nil)
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Body.Close()).To(Succeed())
		return resp
	}

	// logged returns the one line logged for a request, after checking that no
	// made-up sign-in value is anywhere in the output.
	logged := func() map[string]any {
		GinkgoHelper()
		for _, secret := range []string{"FAKE", "fake", "com.pennyvault.app"} {
			Expect(logs.String()).NotTo(ContainSubstring(secret))
		}
		var line map[string]any
		Expect(json.Unmarshal(logs.Bytes(), &line)).To(Succeed())
		return line
	}

	It("redirects to the app without a JWT and masks the sign-in in the log", func() {
		resp := send("GET", "/schwab/callback?"+signIn, "")
		Expect(resp.StatusCode).To(Equal(302))
		Expect(resp.Header.Get("Location")).To(Equal(appCallback + "?" + signIn))
		Expect(resp.Header.Get("Cache-Control")).To(Equal("no-store"))
		Expect(resp.Header.Get("Referrer-Policy")).To(Equal("no-referrer"))

		line := logged()
		Expect(line).To(HaveKeyWithValue("query", maskedQuery))
		Expect(line).To(HaveKeyWithValue("method", "GET"))
		Expect(line).To(HaveKeyWithValue("path", "/schwab/callback"))
		Expect(line).To(HaveKeyWithValue("status", BeEquivalentTo(302)))
		Expect(line["request_id"]).To(Equal(resp.Header.Get("X-Request-Id")))
	})

	It("answers HEAD the same way", func() {
		resp := send("HEAD", "/schwab/callback?"+signIn, "")
		Expect(resp.StatusCode).To(Equal(302))
		Expect(resp.Header.Get("Location")).To(Equal(appCallback + "?" + signIn))
		Expect(logged()).To(HaveKeyWithValue("query", maskedQuery))
	})

	It("passes an error on unchanged, logging the error but not its description", func() {
		query := "error=access_denied&error_description=fake%20reason+here&state=fake-state"
		resp := send("GET", "/schwab/callback?"+query, "")
		Expect(resp.StatusCode).To(Equal(302))
		Expect(resp.Header.Get("Location")).To(Equal(appCallback + "?" + query))
		Expect(logged()).To(HaveKeyWithValue("query",
			"error=access_denied&error_description=REDACTED&state=REDACTED"))
	})

	DescribeTable("leaves out the question mark when there is no query",
		func(target string) {
			resp := send("GET", target, "")
			Expect(resp.StatusCode).To(Equal(302))
			Expect(resp.Header.Get("Location")).To(Equal(appCallback))
			Expect(logged()).NotTo(HaveKey("query"))
		},
		Entry("none", "/schwab/callback"),
		Entry("an empty one", "/schwab/callback?"),
	)

	It("does not let a parameter change where it redirects", func() {
		query := "redirect_uri=https://evil.example/x&next=//evil.example&code=C0.FAKECODE%40"
		resp := send("GET", "/schwab/callback?"+query, "")
		Expect(resp.Header.Get("Location")).To(Equal(appCallback + "?" + query))
		Expect(logged()).To(HaveKeyWithValue("query",
			"redirect_uri=REDACTED&next=REDACTED&code=REDACTED"))
	})

	DescribeTable("masks the query however the path or the query is written",
		func(target string, status int, masked string) {
			resp := send("GET", target, "")
			Expect(resp.StatusCode).To(Equal(status))
			line := logged()
			Expect(line).To(HaveKeyWithValue("query", masked))
			Expect(line).To(HaveKeyWithValue("status", BeEquivalentTo(status)))
		},
		Entry("trailing slash", "/schwab/callback/?"+signIn, 302, maskedQuery),
		Entry("letter case", "/Schwab/CALLBACK?"+signIn, 302, maskedQuery),
		Entry("unknown path", "/schwab/other?"+signIn, 404, maskedQuery),
		Entry("unknown path in capitals", "/SCHWAB/other/?"+signIn, 404, maskedQuery),
		Entry("no path below", "/schwab?"+signIn, 404, maskedQuery),
		Entry("escaped path", "/%73chwab/other?"+signIn, 404, maskedQuery),
		Entry("bad escape", "/schwab/callback?code=FAKECODE%zz&state=fake-state", 302, "REDACTED"),
		Entry("semicolon", "/schwab/callback?code=FAKECODE;state=fake-state", 302, "REDACTED"),
		Entry("parameter without a value", "/schwab/callback?code=C0.&FAKECODE", 302, "code=REDACTED&REDACTED"),
	)

	It("masks the query when the method is not allowed", func() {
		resp := send("POST", "/schwab/callback?"+signIn, "")
		Expect(resp.StatusCode).To(Equal(405))
		Expect(logged()).To(HaveKeyWithValue("query", maskedQuery))
	})

	DescribeTable("masks a callback URL in the Referer of another route",
		func(referer, masked string) {
			send("GET", "/healthz", referer)
			Expect(logged()).To(HaveKeyWithValue("referer", masked))
		},
		Entry("callback", "https://api.pennyvault.com/schwab/callback?"+signIn,
			"https://api.pennyvault.com/schwab/callback?"+maskedQuery),
		Entry("letter case and trailing slash", "https://api.pennyvault.com/SCHWAB/Callback/?"+signIn,
			"https://api.pennyvault.com/SCHWAB/Callback/?"+maskedQuery),
		Entry("bad escape in the query", "https://api.pennyvault.com/schwab/callback?code=FAKECODE%zz",
			"https://api.pennyvault.com/schwab/callback?REDACTED"),
		Entry("bad escape in the path", "https://api.pennyvault.com/schwab/%zz?"+signIn,
			"https://api.pennyvault.com/schwab/%zz?"+maskedQuery),
		Entry("fragment", "https://api.pennyvault.com/schwab/callback#"+signIn,
			"https://api.pennyvault.com/schwab/callback"),
	)

	It("logs the query and Referer of other routes unchanged", func() {
		send("GET", "/healthz?code=plain%40&state=abc", "https://example.com/page?code=plain%40#top")
		line := logged()
		Expect(line).To(HaveKeyWithValue("query", "code=plain%40&state=abc"))
		Expect(line).To(HaveKeyWithValue("referer", "https://example.com/page?code=plain%40#top"))
	})
})
