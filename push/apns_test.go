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
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/push"
)

// writePrivateKey writes key as a PKCS#8 PEM file, the format of Apple's .p8.
func writePrivateKey(key any) string {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	Expect(err).NotTo(HaveOccurred())
	path := filepath.Join(GinkgoT().TempDir(), "AuthKey.p8")
	Expect(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)).To(Succeed())
	return path
}

type recordedRequest struct {
	path    string
	headers http.Header
	body    []byte
}

// fakeAPNs answers with the next queued status (200 once the queue is empty).
type fakeAPNs struct {
	mu        sync.Mutex
	server    *httptest.Server
	requests  []recordedRequest
	responses []fakeResponse
}

type fakeResponse struct {
	status int
	reason string
}

func newFakeAPNs() *fakeAPNs {
	f := &fakeAPNs{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, recordedRequest{path: r.URL.Path, headers: r.Header.Clone(), body: body})
		response := fakeResponse{status: http.StatusOK}
		if len(f.responses) > 0 {
			response, f.responses = f.responses[0], f.responses[1:]
		}
		f.mu.Unlock()

		w.Header().Set("apns-id", "11111111-2222-3333-4444-555555555555")
		w.WriteHeader(response.status)
		if response.reason != "" {
			_, _ = w.Write([]byte(`{"reason":"` + response.reason + `"}`))
		}
	}))
	return f
}

func (f *fakeAPNs) queue(responses ...fakeResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses = append(f.responses, responses...)
}

func (f *fakeAPNs) recorded() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.requests...)
}

var _ = Describe("APNSClient", func() {
	var (
		production *fakeAPNs
		sandbox    *fakeAPNs
		signingKey *ecdsa.PrivateKey
		client     *push.APNSClient
		device     push.Device
		message    push.Notification
	)

	BeforeEach(func() {
		production, sandbox = newFakeAPNs(), newFakeAPNs()
		DeferCleanup(production.server.Close)
		DeferCleanup(sandbox.server.Close)

		var err error
		signingKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		Expect(err).NotTo(HaveOccurred())

		client, err = push.NewAPNSClient(push.APNSConfig{
			KeyFile:        writePrivateKey(signingKey),
			KeyID:          "KEY1234567",
			TeamID:         "TEAM123456",
			BundleID:       "com.pennyvault.app",
			ProductionHost: production.server.URL,
			SandboxHost:    sandbox.server.URL,
		}, nil)
		Expect(err).NotTo(HaveOccurred())
		client.SetRetryDelay(time.Millisecond)

		device = push.Device{Token: strings.Repeat("ab", 32), Environment: push.EnvironmentProduction}
		message = push.Notification{
			Kind:          push.KindAllocationChanged,
			PortfolioSlug: "adm-x7k2",
			Title:         "Adaptive Momentum",
			Body:          "New allocation for Adaptive Momentum: 4 positions change",
			AllocationID:  "t1-9f2c4e01b7d35a88",
		}
	})

	It("sends an alert with the expected headers and payload", func() {
		result, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.StatusCode).To(Equal(http.StatusOK))
		Expect(result.APNsID).To(Equal("11111111-2222-3333-4444-555555555555"))
		Expect(result.TokenRejected).To(BeFalse())

		requests := production.recorded()
		Expect(requests).To(HaveLen(1))
		request := requests[0]
		Expect(request.path).To(Equal("/3/device/" + device.Token))
		Expect(request.headers.Get("apns-topic")).To(Equal("com.pennyvault.app"))
		Expect(request.headers.Get("apns-push-type")).To(Equal("alert"))
		Expect(request.headers.Get("apns-priority")).To(Equal("10"))
		Expect(request.headers.Get("apns-collapse-id")).To(Equal("allocationChanged:adm-x7k2"))
		Expect(request.headers.Get("apns-expiration")).NotTo(BeEmpty())

		var payload map[string]any
		Expect(json.Unmarshal(request.body, &payload)).To(Succeed())
		Expect(payload).To(HaveKeyWithValue("kind", "allocationChanged"))
		Expect(payload).To(HaveKeyWithValue("portfolioSlug", "adm-x7k2"))
		Expect(payload).To(HaveKeyWithValue("allocationId", "t1-9f2c4e01b7d35a88"))
		aps := payload["aps"].(map[string]any)
		Expect(aps).To(HaveKeyWithValue("thread-id", "adm-x7k2"))
		Expect(aps["alert"]).To(Equal(map[string]any{
			"title": "Adaptive Momentum",
			"body":  "New allocation for Adaptive Momentum: 4 positions change",
		}))
		Expect(payload).To(HaveLen(4), "no fields beyond aps, kind, portfolioSlug and allocationId")
	})

	It("omits allocationId when the notification has none", func() {
		message.Kind, message.AllocationID = push.KindRunFailed, ""
		_, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())

		var payload map[string]any
		Expect(json.Unmarshal(production.recorded()[0].body, &payload)).To(Succeed())
		Expect(payload).NotTo(HaveKey("allocationId"))
	})

	It("signs an ES256 provider token with the key id and team id", func() {
		_, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())

		authorization := production.recorded()[0].headers.Get("authorization")
		Expect(authorization).To(HavePrefix("bearer "))
		raw := strings.TrimPrefix(authorization, "bearer ")

		parsed, err := jwt.Parse([]byte(raw), jwt.WithKey(jwa.ES256(), &signingKey.PublicKey))
		Expect(err).NotTo(HaveOccurred())
		issuer, _ := parsed.Issuer()
		Expect(issuer).To(Equal("TEAM123456"))

		message, err := jws.Parse([]byte(raw))
		Expect(err).NotTo(HaveOccurred())
		keyID, _ := message.Signatures()[0].ProtectedHeaders().KeyID()
		Expect(keyID).To(Equal("KEY1234567"))
	})

	It("reuses the provider token for 50 minutes, then signs a new one", func() {
		now := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
		client.SetClock(func() time.Time { return now })

		send := func() string {
			_, err := client.Send(context.Background(), device, message)
			Expect(err).NotTo(HaveOccurred())
			requests := production.recorded()
			return requests[len(requests)-1].headers.Get("authorization")
		}
		first := send()
		now = now.Add(49 * time.Minute)
		Expect(send()).To(Equal(first))
		now = now.Add(2 * time.Minute)
		Expect(send()).NotTo(Equal(first))
	})

	It("routes sandbox devices to the sandbox host", func() {
		device.Environment = push.EnvironmentSandbox
		_, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())
		Expect(sandbox.recorded()).To(HaveLen(1))
		Expect(production.recorded()).To(BeEmpty())
	})

	DescribeTable("marks the token rejected",
		func(status int, reason string) {
			production.queue(fakeResponse{status: status, reason: reason})
			result, err := client.Send(context.Background(), device, message)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.TokenRejected).To(BeTrue())
			Expect(result.Reason).To(Equal(reason))
		},
		Entry("on 410 Unregistered", http.StatusGone, "Unregistered"),
		Entry("on 400 BadDeviceToken", http.StatusBadRequest, "BadDeviceToken"),
		Entry("on 400 Unregistered", http.StatusBadRequest, "Unregistered"),
	)

	It("does not reject the token for other client errors", func() {
		production.queue(fakeResponse{status: http.StatusBadRequest, reason: "PayloadTooLarge"})
		result, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.TokenRejected).To(BeFalse())
		Expect(production.recorded()).To(HaveLen(1), "client errors are not retried")
	})

	It("retries a server error exactly once and keeps the token", func() {
		production.queue(
			fakeResponse{status: http.StatusInternalServerError, reason: "InternalServerError"},
			fakeResponse{status: http.StatusServiceUnavailable, reason: "ServiceUnavailable"},
		)
		result, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.StatusCode).To(Equal(http.StatusServiceUnavailable))
		Expect(result.TokenRejected).To(BeFalse())
		Expect(production.recorded()).To(HaveLen(2))
	})

	It("succeeds when the retry succeeds", func() {
		production.queue(fakeResponse{status: http.StatusTooManyRequests, reason: "TooManyRequests"})
		result, err := client.Send(context.Background(), device, message)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.StatusCode).To(Equal(http.StatusOK))
	})

	Describe("collapse id", func() {
		It("is kind and slug", func() {
			Expect(push.CollapseID(message)).To(Equal("allocationChanged:adm-x7k2"))
		})

		It("hashes slugs that would exceed Apple's 64-byte limit", func() {
			message.PortfolioSlug = strings.Repeat("a-very-long-portfolio-slug-", 4)
			id := push.CollapseID(message)
			Expect(len(id)).To(BeNumerically("<=", 64))
			Expect(id).To(HavePrefix("allocationChanged:"))
			Expect(push.CollapseID(message)).To(Equal(id), "stable for the same slug")
		})
	})

	Describe("configuration", func() {
		It("rejects a partial configuration", func() {
			_, err := push.NewAPNSClient(push.APNSConfig{KeyID: "KEY1234567"}, nil)
			Expect(err).To(MatchError(push.ErrAPNSConfigIncomplete))
		})

		It("rejects a key that is not P-256", func() {
			rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
			Expect(err).NotTo(HaveOccurred())
			_, err = push.NewAPNSClient(push.APNSConfig{
				KeyFile: writePrivateKey(rsaKey), KeyID: "K", TeamID: "T", BundleID: "B",
			}, nil)
			Expect(err).To(MatchError(push.ErrAPNSKeyInvalid))
		})

		It("rejects a file that is not PEM", func() {
			path := filepath.Join(GinkgoT().TempDir(), "AuthKey.p8")
			Expect(os.WriteFile(path, []byte("not a key"), 0o600)).To(Succeed())
			_, err := push.NewAPNSClient(push.APNSConfig{KeyFile: path, KeyID: "K", TeamID: "T", BundleID: "B"}, nil)
			Expect(err).To(MatchError(push.ErrAPNSKeyInvalid))
		})

		It("reports whether any credential is set", func() {
			Expect(push.APNSConfig{}.Enabled()).To(BeFalse())
			Expect(push.APNSConfig{ProductionHost: "https://example.test"}.Enabled()).To(BeFalse())
			Expect(push.APNSConfig{TeamID: "T"}.Enabled()).To(BeTrue())
		})
	})
})
