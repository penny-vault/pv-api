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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

const (
	// DefaultProductionHost and DefaultSandboxHost are Apple's APNs hosts.
	DefaultProductionHost = "https://api.push.apple.com"
	DefaultSandboxHost    = "https://api.sandbox.push.apple.com"

	// providerTokenLifetime is how long a signed provider token is reused.
	// Apple rejects tokens older than an hour and throttles refreshes more
	// frequent than every 20 minutes.
	providerTokenLifetime = 50 * time.Minute

	// notificationLifetime is how long APNs keeps trying to deliver.
	notificationLifetime = 24 * time.Hour

	// maxCollapseIDBytes is Apple's limit on apns-collapse-id.
	maxCollapseIDBytes = 64

	defaultRetryDelay = 2 * time.Second
)

var (
	// ErrAPNSConfigIncomplete is returned when only some APNs credentials
	// are configured.
	ErrAPNSConfigIncomplete = errors.New("push: apns config incomplete: key_file, key_id, team_id and bundle_id must all be set")
	// ErrAPNSKeyInvalid is returned when the .p8 key is not a P-256 private key.
	ErrAPNSKeyInvalid = errors.New("push: apns key is not a PEM-encoded P-256 private key")
)

// APNSConfig configures token-based APNs authentication.
type APNSConfig struct {
	KeyFile        string
	KeyID          string
	TeamID         string
	BundleID       string
	ProductionHost string
	SandboxHost    string
}

// Enabled reports whether any credential is configured. Push is off when
// none is; NewAPNSClient rejects a partial configuration.
func (c APNSConfig) Enabled() bool {
	return c.KeyFile != "" || c.KeyID != "" || c.TeamID != "" || c.BundleID != ""
}

// SendResult describes APNs's answer to one notification.
type SendResult struct {
	StatusCode int
	APNsID     string
	Reason     string
	// TokenRejected is true when APNs says the device token is no longer
	// valid and should be forgotten.
	TokenRejected bool
}

// Sender delivers one notification to one device.
type Sender interface {
	Send(ctx context.Context, device Device, notification Notification) (SendResult, error)
}

// APNSClient sends notifications over APNs's HTTP/2 API.
type APNSClient struct {
	config     APNSConfig
	signingKey jwk.Key
	httpClient *http.Client
	now        func() time.Time
	retryDelay time.Duration

	tokenMu       sync.Mutex
	providerToken string
	tokenIssuedAt time.Time
}

// NewAPNSClient loads the .p8 key and returns a client. A nil httpClient
// uses one with a 30-second timeout.
func NewAPNSClient(config APNSConfig, httpClient *http.Client) (*APNSClient, error) {
	if config.KeyFile == "" || config.KeyID == "" || config.TeamID == "" || config.BundleID == "" {
		return nil, ErrAPNSConfigIncomplete
	}
	if config.ProductionHost == "" {
		config.ProductionHost = DefaultProductionHost
	}
	if config.SandboxHost == "" {
		config.SandboxHost = DefaultSandboxHost
	}

	pemBytes, err := os.ReadFile(config.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("push: read apns key: %w", err)
	}
	signingKey, err := parseSigningKey(pemBytes, config.KeyID)
	if err != nil {
		return nil, err
	}

	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &APNSClient{
		config:     config,
		signingKey: signingKey,
		httpClient: httpClient,
		now:        time.Now,
		retryDelay: defaultRetryDelay,
	}, nil
}

// parseSigningKey decodes Apple's PKCS#8 .p8 key and tags it with keyID so
// the signed token's header carries the kid APNs expects.
func parseSigningKey(pemBytes []byte, keyID string) (jwk.Key, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, ErrAPNSKeyInvalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAPNSKeyInvalid, err)
	}
	ecKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || ecKey.Curve != elliptic.P256() {
		return nil, ErrAPNSKeyInvalid
	}
	key, err := jwk.Import(ecKey)
	if err != nil {
		return nil, fmt.Errorf("push: import apns key: %w", err)
	}
	if err := key.Set(jwk.KeyIDKey, keyID); err != nil {
		return nil, fmt.Errorf("push: set apns key id: %w", err)
	}
	return key, nil
}

// authorizationToken returns the cached provider token, signing a new one
// when the cached one is older than providerTokenLifetime.
func (c *APNSClient) authorizationToken() (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	now := c.now()
	if c.providerToken != "" && now.Sub(c.tokenIssuedAt) < providerTokenLifetime {
		return c.providerToken, nil
	}
	claims, err := jwt.NewBuilder().Issuer(c.config.TeamID).IssuedAt(now).Build()
	if err != nil {
		return "", fmt.Errorf("push: build provider token: %w", err)
	}
	signed, err := jwt.Sign(claims, jwt.WithKey(jwa.ES256(), c.signingKey))
	if err != nil {
		return "", fmt.Errorf("push: sign provider token: %w", err)
	}
	c.providerToken = string(signed)
	c.tokenIssuedAt = now
	return c.providerToken, nil
}

// Send implements Sender. A 429 or 5xx answer is retried once.
func (c *APNSClient) Send(ctx context.Context, device Device, notification Notification) (SendResult, error) {
	result, err := c.sendOnce(ctx, device, notification)
	if err == nil && (result.StatusCode == http.StatusTooManyRequests || result.StatusCode >= 500) {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(c.retryDelay):
		}
		result, err = c.sendOnce(ctx, device, notification)
	}
	return result, err
}

func (c *APNSClient) sendOnce(ctx context.Context, device Device, notification Notification) (SendResult, error) {
	host := c.config.ProductionHost
	if device.Environment == EnvironmentSandbox {
		host = c.config.SandboxHost
	}

	body, err := json.Marshal(payloadFor(notification))
	if err != nil {
		return SendResult{}, fmt.Errorf("push: encode payload: %w", err)
	}
	token, err := c.authorizationToken()
	if err != nil {
		return SendResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+device.Token, bytes.NewReader(body))
	if err != nil {
		return SendResult{}, fmt.Errorf("push: build request: %w", err)
	}
	req.Header.Set("authorization", "bearer "+token)
	req.Header.Set("apns-topic", c.config.BundleID)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", strconv.FormatInt(c.now().Add(notificationLifetime).Unix(), 10))
	req.Header.Set("apns-collapse-id", collapseID(notification))
	req.Header.Set("content-type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return SendResult{}, fmt.Errorf("push: apns request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	result := SendResult{StatusCode: resp.StatusCode, APNsID: resp.Header.Get("apns-id")}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Reason string `json:"reason"`
		}
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = json.Unmarshal(responseBody, &failure)
		result.Reason = failure.Reason
	}
	result.TokenRejected = resp.StatusCode == http.StatusGone ||
		(resp.StatusCode == http.StatusBadRequest &&
			(result.Reason == "BadDeviceToken" || result.Reason == "Unregistered"))
	return result, nil
}

// apnsPayload is the JSON body APNs delivers to the app.
type apnsPayload struct {
	APS           apnsAPS `json:"aps"`
	Kind          Kind    `json:"kind"`
	PortfolioSlug string  `json:"portfolioSlug"`
	AllocationID  string  `json:"allocationId,omitempty"`
}

type apnsAPS struct {
	Alert    apnsAlert `json:"alert"`
	Sound    string    `json:"sound"`
	ThreadID string    `json:"thread-id"`
}

type apnsAlert struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func payloadFor(notification Notification) apnsPayload {
	return apnsPayload{
		APS: apnsAPS{
			Alert:    apnsAlert{Title: notification.Title, Body: notification.Body},
			Sound:    "default",
			ThreadID: notification.PortfolioSlug,
		},
		Kind:          notification.Kind,
		PortfolioSlug: notification.PortfolioSlug,
		AllocationID:  notification.AllocationID,
	}
}

// collapseID is stable per portfolio and kind, so a newer notification
// replaces an undelivered or unread older one instead of stacking.
func collapseID(notification Notification) string {
	id := string(notification.Kind) + ":" + notification.PortfolioSlug
	if len(id) <= maxCollapseIDBytes {
		return id
	}
	digest := sha256.Sum256([]byte(notification.PortfolioSlug))
	return string(notification.Kind) + ":" + hex.EncodeToString(digest[:])[:16]
}
