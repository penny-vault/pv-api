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

package portfolio_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/openapi"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/strategy"
	"github.com/penny-vault/pv-api/types"
)

// countingDispatcher is a portfolio.Dispatcher that records calls and
// returns a canned (runID, err). Pointer receiver for Submit so call
// counts persist across the interface boundary.
type countingDispatcher struct {
	calls       atomic.Int64
	runID       uuid.UUID
	err         error
	onSubmit    func(portfolioID uuid.UUID) // hook fired before returning; lets tests simulate concurrent inserts
	SubmitCalls []uuid.UUID
}

func (d *countingDispatcher) Submit(_ context.Context, portfolioID uuid.UUID) (uuid.UUID, error) {
	d.calls.Add(1)
	d.SubmitCalls = append(d.SubmitCalls, portfolioID)
	if d.onSubmit != nil {
		d.onSubmit(portfolioID)
	}
	return d.runID, d.err
}

// applyUpgradeCall records the arguments passed to fakeStore.ApplyUpgrade.
type applyUpgradeCall struct {
	PortfolioID uuid.UUID
	NewVer      string
	NewDescribe json.RawMessage
	NewParams   json.RawMessage
	PresetName  *string
}

// fakeStore is a trivial in-memory implementation of portfolio.Store.
type fakeStore struct {
	rows []portfolio.Portfolio
	runs map[uuid.UUID][]portfolio.Run

	// ApplyUpgrade call recording.
	ApplyUpgradeCalls []applyUpgradeCall
	ApplyUpgradeErr   error // returned to caller; nil means success
}

func (f *fakeStore) List(_ context.Context, ownerSub string) ([]portfolio.Portfolio, error) {
	out := make([]portfolio.Portfolio, 0)
	for _, p := range f.rows {
		if p.OwnerSub == ownerSub {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeStore) Get(_ context.Context, ownerSub, slug string) (portfolio.Portfolio, error) {
	for _, p := range f.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			return p, nil
		}
	}
	return portfolio.Portfolio{}, portfolio.ErrNotFound
}

func (f *fakeStore) Insert(_ context.Context, p portfolio.Portfolio) error {
	for _, existing := range f.rows {
		if existing.OwnerSub == p.OwnerSub && existing.Slug == p.Slug {
			return portfolio.ErrDuplicateSlug
		}
	}
	p.ID = uuid.Must(uuid.NewV7())
	p.CreatedAt = time.Now().UTC()
	p.UpdatedAt = p.CreatedAt
	f.rows = append(f.rows, p)
	return nil
}

func (f *fakeStore) UpdateName(_ context.Context, ownerSub, slug, name string) error {
	for i, p := range f.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			f.rows[i].Name = name
			f.rows[i].UpdatedAt = time.Now().UTC()
			return nil
		}
	}
	return portfolio.ErrNotFound
}

func (f *fakeStore) Delete(_ context.Context, ownerSub, slug string) error {
	for i, p := range f.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return nil
		}
	}
	return portfolio.ErrNotFound
}

// RunStore stub methods — not exercised by handler tests.

func (f *fakeStore) CreateRun(_ context.Context, _ uuid.UUID, _, _ string) (portfolio.Run, error) {
	return portfolio.Run{}, nil
}

func (f *fakeStore) UpdateRunRunning(_ context.Context, _ uuid.UUID) error { return nil }

func (f *fakeStore) UpdateRunSuccess(_ context.Context, _ uuid.UUID, _ string, _ int32) error {
	return nil
}

func (f *fakeStore) UpdateRunFailed(_ context.Context, _ uuid.UUID, _ string, _ int32) error {
	return nil
}

func (f *fakeStore) ListRuns(_ context.Context, portfolioID uuid.UUID) ([]portfolio.Run, error) {
	return f.runs[portfolioID], nil
}

func (f *fakeStore) GetRun(_ context.Context, _, _ uuid.UUID) (portfolio.Run, error) {
	return portfolio.Run{}, portfolio.ErrNotFound
}

// ClaimDue stub — handler tests do not exercise the scheduler path.
func (f *fakeStore) ClaimDue(_ context.Context, _ int) ([]uuid.UUID, error) {
	return nil, nil
}

func (f *fakeStore) UpdateDates(_ context.Context, ownerSub, slug string, startDate, endDate *time.Time) error {
	for i, p := range f.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			if startDate != nil {
				f.rows[i].StartDate = startDate
			}
			if endDate != nil {
				f.rows[i].EndDate = endDate
			}
			f.rows[i].UpdatedAt = time.Now().UTC()
			return nil
		}
	}
	return portfolio.ErrNotFound
}

func (f *fakeStore) UpdateRunRetention(_ context.Context, ownerSub, slug string, value int) error {
	for i, p := range f.rows {
		if p.OwnerSub == ownerSub && p.Slug == slug {
			f.rows[i].RunRetention = value
			f.rows[i].UpdatedAt = time.Now().UTC()
			return nil
		}
	}
	return portfolio.ErrNotFound
}

// PruneRuns stub — handler tests do not exercise the prune path.
func (f *fakeStore) PruneRuns(_ context.Context, _ uuid.UUID) ([]string, error) {
	return nil, nil
}

// ListByStrategyCode returns every portfolio whose strategy_code matches.
func (f *fakeStore) ListByStrategyCode(_ context.Context, shortCode string) ([]portfolio.Portfolio, error) {
	var out []portfolio.Portfolio
	for _, p := range f.rows {
		if p.StrategyCode == shortCode {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeStore) ApplyUpgrade(_ context.Context, portfolioID uuid.UUID, newVer string,
	newDescribe, newParams json.RawMessage, presetName *string,
) error {
	f.ApplyUpgradeCalls = append(f.ApplyUpgradeCalls, applyUpgradeCall{
		PortfolioID: portfolioID, NewVer: newVer,
		NewDescribe: newDescribe, NewParams: newParams, PresetName: presetName,
	})
	return f.ApplyUpgradeErr
}

// fakeStrategyStore implements strategy.ReadStore. Returns one configured
// strategy; anything else is ErrNotFound.
type fakeStrategyStore struct {
	row strategy.Strategy
}

func (f *fakeStrategyStore) List(_ context.Context) ([]strategy.Strategy, error) {
	return []strategy.Strategy{f.row}, nil
}

func (f *fakeStrategyStore) Get(_ context.Context, shortCode string) (strategy.Strategy, error) {
	if shortCode == f.row.ShortCode {
		return f.row, nil
	}
	return strategy.Strategy{}, strategy.ErrNotFound
}

var _ = Describe("portfolio.Handler", func() {
	var (
		store      *fakeStore
		strategies *fakeStrategyStore
		app        *fiber.App
	)

	const (
		sub1 = "auth0|user-1"
		sub2 = "auth0|user-2"
	)

	installed := "v1.0.0"
	admDescribeJSON := []byte(`{"shortCode":"adm","name":"ADM","description":"","parameters":[{"name":"riskOn","type":"universe"}],"presets":[{"name":"standard","parameters":{"riskOn":"VFINX,PRIDX,QQQ"}}],"schedule":"@monthend","benchmark":"SPY"}`)

	BeforeEach(func() {
		store = &fakeStore{}
		strategies = &fakeStrategyStore{
			row: strategy.Strategy{
				ShortCode:    "adm",
				IsOfficial:   true,
				InstalledVer: &installed,
				DescribeJSON: admDescribeJSON,
			},
		}
		h := portfolio.NewHandler(store, strategies, nil, nil, nil, nil, strategy.EphemeralOptions{})

		app = fiber.New()
		app.Use(func(c fiber.Ctx) error {
			sub := c.Get("X-Test-Sub")
			if sub == "" {
				sub = sub1
			}
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		app.Get("/portfolios", h.List)
		app.Post("/portfolios", h.Create)
		app.Get("/portfolios/:slug", h.Get)
		app.Patch("/portfolios/:slug", h.Patch)
		app.Delete("/portfolios/:slug", h.Delete)
	})

	request := func(method, path, sub string, body any) (int, []byte, string) {
		var reader io.Reader
		if body != nil {
			b, err := sonic.Marshal(body)
			Expect(err).NotTo(HaveOccurred())
			reader = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if sub != "" {
			req.Header.Set("X-Test-Sub", sub)
		}
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		rb, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, rb, resp.Header.Get("Content-Type")
	}

	It("creates a portfolio and returns 201 with the slug", func() {
		status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "ADM standard",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "VFINX,PRIDX,QQQ"},
		})
		Expect(status).To(Equal(201))
		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		Expect(out["slug"]).To(MatchRegexp(`^adm-standard-[a-z2-7]{4}$`))
		Expect(out["presetName"]).To(Equal("standard"))
		Expect(out["strategyVer"]).To(Equal("v1.0.0"))
		Expect(out["benchmark"]).To(Equal("SPY"))
	})

	It("rejects an unknown strategy code with 422", func() {
		status, _, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "x",
			"strategyCode": "nope",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		Expect(status).To(Equal(422))
	})

	It("returns 409 when the same user creates the same config twice", func() {
		body := map[string]any{
			"name":         "ADM standard",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "VFINX,PRIDX,QQQ"},
		}
		status, _, _ := request("POST", "/portfolios", sub1, body)
		Expect(status).To(Equal(201))
		status, _, _ = request("POST", "/portfolios", sub1, body)
		Expect(status).To(Equal(409))
	})

	It("lets two different users create the same config", func() {
		body := map[string]any{
			"name":         "ADM standard",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "VFINX,PRIDX,QQQ"},
		}
		s1, _, _ := request("POST", "/portfolios", sub1, body)
		s2, _, _ := request("POST", "/portfolios", sub2, body)
		Expect(s1).To(Equal(201))
		Expect(s2).To(Equal(201))
	})

	It("scopes list to the caller's portfolios only", func() {
		body := map[string]any{
			"name":         "mine",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		}
		_, _, _ = request("POST", "/portfolios", sub1, body)
		_, _, _ = request("POST", "/portfolios", sub2, body)

		status, listBody, _ := request("GET", "/portfolios", sub1, nil)
		Expect(status).To(Equal(200))

		var list []map[string]any
		Expect(sonic.Unmarshal(listBody, &list)).To(Succeed())
		Expect(list).To(HaveLen(1))
	})

	It("returns 404 when another user reads your portfolio", func() {
		body := map[string]any{
			"name":         "mine",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "VFINX,PRIDX,QQQ"},
		}
		_, createdBody, _ := request("POST", "/portfolios", sub1, body)
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("GET", "/portfolios/"+slug, sub2, nil)
		Expect(status).To(Equal(404))
	})

	It("patches the name and returns the updated portfolio", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "before",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, body, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{"name": "after"})
		Expect(status).To(Equal(200))
		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		Expect(out["name"]).To(Equal("after"))
	})

	It("rejects PATCH with fields other than name", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "x",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{
			"name":      "new",
			"benchmark": "QQQ",
		})
		Expect(status).To(Equal(422))
	})

	It("patches startDate and endDate and returns them in the response", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "dated",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, body, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{
			"startDate": "2020-01-01",
			"endDate":   "2024-12-31",
		})
		Expect(status).To(Equal(200))
		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		Expect(out["startDate"]).To(Equal("2020-01-01"))
		Expect(out["endDate"]).To(Equal("2024-12-31"))
	})

	It("rejects PATCH when endDate is before startDate with 422", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "bad-dates",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{
			"startDate": "2024-01-01",
			"endDate":   "2020-01-01",
		})
		Expect(status).To(Equal(422))
	})

	It("updates run_retention via PATCH", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "retention-test",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{
			"runRetention": 4,
		})
		Expect(status).To(Equal(200))

		got, err := store.Get(context.Background(), sub1, slug)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.RunRetention).To(Equal(4))
	})

	It("rejects PATCH with run_retention=0", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "retention-zero",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("PATCH", "/portfolios/"+slug, sub1, map[string]any{
			"runRetention": 0,
		})
		Expect(status).To(Equal(422))
	})

	It("deletes the portfolio and subsequent GET is 404", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "goner",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())
		slug := created["slug"].(string)

		status, _, _ := request("DELETE", "/portfolios/"+slug, sub1, nil)
		Expect(status).To(Equal(204))

		status, _, _ = request("GET", "/portfolios/"+slug, sub1, nil)
		Expect(status).To(Equal(404))
	})

	It("removes the portfolio's snapshot subdir on Delete", func() {
		snapsDir := GinkgoT().TempDir()
		portID := uuid.Must(uuid.NewV7())
		store.rows = []portfolio.Portfolio{{
			ID: portID, OwnerSub: sub1, Slug: "to-be-purged",
			Name: "to-be-purged", StrategyCode: "adm",
			Parameters: map[string]any{"riskOn": "SPY"},
		}}

		// Simulate a backtest having written a snapshot for this portfolio.
		portDir := filepath.Join(snapsDir, portID.String())
		Expect(os.MkdirAll(portDir, 0o750)).To(Succeed())
		snapFile := filepath.Join(portDir, uuid.New().String()+".sqlite")
		Expect(os.WriteFile(snapFile, []byte("x"), 0o644)).To(Succeed())

		// Re-mount Delete on a handler wired with the snapshots dir.
		h := portfolio.NewHandler(store, strategies, nil, nil, nil, nil, strategy.EphemeralOptions{}).
			WithSnapshotsDir(snapsDir)
		app2 := fiber.New()
		app2.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub1)
			return c.Next()
		})
		app2.Delete("/portfolios/:slug", h.Delete)

		httpReq := httptest.NewRequest("DELETE", "/portfolios/to-be-purged", nil)
		resp, err := app2.Test(httpReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(204))

		_, statErr := os.Stat(portDir)
		Expect(os.IsNotExist(statErr)).To(BeTrue(), "snapshot dir should be removed on delete")
	})

	It("returns status in the GET /portfolios/:slug response", func() {
		store.rows = []portfolio.Portfolio{{
			ID:           uuid.Must(uuid.NewV7()),
			OwnerSub:     sub1,
			Slug:         "adm-ready-0001",
			Name:         "ADM ready",
			StrategyCode: "adm",
			Parameters:   map[string]any{"riskOn": "SPY"},
			Benchmark:    "SPY",
			Status:       portfolio.StatusReady,
			CreatedAt:    time.Now().UTC(),
			UpdatedAt:    time.Now().UTC(),
		}}

		httpStatus, body, _ := request("GET", "/portfolios/adm-ready-0001", sub1, nil)
		Expect(httpStatus).To(Equal(200))
		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		Expect(out["status"]).To(Equal("ready"))
	})

	It("returns KPI fields in GET /portfolios for a ready portfolio and null for a pending one", func() {
		curVal := 12345.67
		ytd := 0.0823
		mdd := -0.1542
		sharpe := 1.21
		cagr := 0.0975
		inception := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)

		store.rows = []portfolio.Portfolio{
			{
				ID:                 uuid.Must(uuid.NewV7()),
				OwnerSub:           sub1,
				Slug:               "adm-ready-kpi1",
				Name:               "ADM ready",
				StrategyCode:       "adm",
				Parameters:         map[string]any{"riskOn": "SPY"},
				Benchmark:          "SPY",
				Status:             portfolio.StatusReady,
				CurrentValue:       &curVal,
				YtdReturn:          &ytd,
				MaxDrawdown:        &mdd,
				Sharpe:             &sharpe,
				CagrSinceInception: &cagr,
				InceptionDate:      &inception,
				CreatedAt:          time.Now().UTC(),
				UpdatedAt:          time.Now().UTC(),
			},
			{
				ID:           uuid.Must(uuid.NewV7()),
				OwnerSub:     sub1,
				Slug:         "adm-pending-kpi2",
				Name:         "ADM pending",
				StrategyCode: "adm",
				Parameters:   map[string]any{"riskOn": "SPY"},
				Benchmark:    "SPY",
				Status:       portfolio.StatusPending,
				CreatedAt:    time.Now().UTC(),
				UpdatedAt:    time.Now().UTC(),
			},
		}

		status, body, _ := request("GET", "/portfolios", sub1, nil)
		Expect(status).To(Equal(200))

		var list []map[string]any
		Expect(sonic.Unmarshal(body, &list)).To(Succeed())
		Expect(list).To(HaveLen(2))

		bySlug := map[string]map[string]any{}
		for _, item := range list {
			bySlug[item["slug"].(string)] = item
		}

		ready := bySlug["adm-ready-kpi1"]
		Expect(ready).NotTo(BeNil())
		Expect(ready["currentValue"]).To(BeNumerically("~", 12345.67, 1e-9))
		Expect(ready["ytdReturn"]).To(BeNumerically("~", 0.0823, 1e-9))
		Expect(ready["maxDrawDown"]).To(BeNumerically("~", -0.1542, 1e-9))
		Expect(ready["sharpe"]).To(BeNumerically("~", 1.21, 1e-9))
		Expect(ready["cagrSinceInception"]).To(BeNumerically("~", 0.0975, 1e-9))
		Expect(ready["inceptionDate"]).To(Equal("2010-01-01"))

		pending := bySlug["adm-pending-kpi2"]
		Expect(pending).NotTo(BeNil())
		Expect(pending).To(HaveKey("currentValue"))
		Expect(pending["currentValue"]).To(BeNil())
		Expect(pending["ytdReturn"]).To(BeNil())
		Expect(pending["maxDrawDown"]).To(BeNil())
		Expect(pending["sharpe"]).To(BeNil())
		Expect(pending["cagrSinceInception"]).To(BeNil())
		Expect(pending["inceptionDate"]).To(BeNil())
	})

	It("accepts run_retention=5 and persists it", func() {
		status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "foo",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
			"runRetention": 5,
		})
		Expect(status).To(Equal(201))

		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		slug := out["slug"].(string)

		p, err := store.Get(context.Background(), sub1, slug)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.RunRetention).To(Equal(5))
	})

	It("defaults run_retention to 2 when omitted", func() {
		status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "bar",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		Expect(status).To(Equal(201))

		var out map[string]any
		Expect(sonic.Unmarshal(body, &out)).To(Succeed())
		slug := out["slug"].(string)

		p, err := store.Get(context.Background(), sub1, slug)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.RunRetention).To(Equal(2))
	})

	It("rejects run_retention=0 with 422", func() {
		status, _, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "baz",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
			"runRetention": 0,
		})
		Expect(status).To(Equal(422))
	})

	It("stores initialCash and returns it from create and get", func() {
		status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "funded",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
			"initialCash":  25000.5,
		})
		Expect(status).To(Equal(201))
		var created map[string]any
		Expect(sonic.Unmarshal(body, &created)).To(Succeed())
		Expect(created["initialCash"]).To(Equal(25000.5))

		status, body, _ = request("GET", "/portfolios/"+created["slug"].(string), sub1, nil)
		Expect(status).To(Equal(200))
		var fetched map[string]any
		Expect(sonic.Unmarshal(body, &fetched)).To(Succeed())
		Expect(fetched["initialCash"]).To(Equal(25000.5))
	})

	It("leaves initialCash unset when omitted", func() {
		status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "default cash",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		Expect(status).To(Equal(201))
		var created map[string]any
		Expect(sonic.Unmarshal(body, &created)).To(Succeed())
		Expect(created).To(HaveKeyWithValue("initialCash", BeNil()))
	})

	DescribeTable("rejects a non-positive initialCash with 422",
		func(initialCash float64) {
			status, body, _ := request("POST", "/portfolios", sub1, map[string]any{
				"name":         "bad cash",
				"strategyCode": "adm",
				"parameters":   map[string]any{"riskOn": "SPY"},
				"initialCash":  initialCash,
			})
			Expect(status).To(Equal(422))
			Expect(string(body)).To(ContainSubstring("initialCash"))
			Expect(store.rows).To(BeEmpty())
		},
		Entry("zero", 0.0),
		Entry("negative", -1000.0),
	)

	It("rejects PATCH of initialCash with 422", func() {
		_, createdBody, _ := request("POST", "/portfolios", sub1, map[string]any{
			"name":         "fixed cash",
			"strategyCode": "adm",
			"parameters":   map[string]any{"riskOn": "SPY"},
		})
		var created map[string]any
		Expect(sonic.Unmarshal(createdBody, &created)).To(Succeed())

		status, _, _ := request("PATCH", "/portfolios/"+created["slug"].(string), sub1, map[string]any{
			"initialCash": 5000,
		})
		Expect(status).To(Equal(422))
	})
})

// Minimal fakes for derived-endpoint specs.
type fakeSnapshotOpener struct {
	readers map[string]portfolio.SnapshotReader
}

func (f *fakeSnapshotOpener) Open(path string) (portfolio.SnapshotReader, error) {
	r, ok := f.readers[path]
	if !ok {
		return nil, errors.New("fake opener: unknown path " + path)
	}
	return r, nil
}

type fakeSnapshotReader struct {
	summary          *openapi.PortfolioSummary
	metrics          *openapi.PortfolioMetrics
	prediction       *openapi.PredictionResponse
	targetAllocation *openapi.TargetAllocationResponse
	holdingsImpactFn func(ctx context.Context, slug string, topN int) (*openapi.HoldingsImpactResponse, error)
	drawdownsFn      func(ctx context.Context, securities []string, measure openapi.DrawdownMeasure) ([]openapi.Drawdown, error)
	performanceFn    func(ctx context.Context, slug string, from, to *time.Time, securities []string) (*openapi.PortfolioPerformance, error)
	securitiesFn     func(ctx context.Context, slug string) (*openapi.PortfolioSecuritiesResponse, error)
	monthEnds        []portfolio.DayPositions
}

func (f *fakeSnapshotReader) Close() error { return nil }
func (f *fakeSnapshotReader) MonthEndPositions(_ context.Context) ([]portfolio.DayPositions, error) {
	if len(f.monthEnds) == 0 {
		return nil, portfolio.ErrSnapshotNotFound
	}
	return f.monthEnds, nil
}
func (f *fakeSnapshotReader) Summary(_ context.Context) (*openapi.PortfolioSummary, error) {
	return f.summary, nil
}
func (f *fakeSnapshotReader) Drawdowns(ctx context.Context, securities []string, measure openapi.DrawdownMeasure) ([]openapi.Drawdown, error) {
	if f.drawdownsFn != nil {
		return f.drawdownsFn(ctx, securities, measure)
	}
	return nil, nil
}
func (f *fakeSnapshotReader) Securities(ctx context.Context, slug string) (*openapi.PortfolioSecuritiesResponse, error) {
	if f.securitiesFn != nil {
		return f.securitiesFn(ctx, slug)
	}
	return &openapi.PortfolioSecuritiesResponse{
		PortfolioSlug: slug,
		Securities:    []openapi.PortfolioSecurity{},
	}, nil
}
func (f *fakeSnapshotReader) Statistics(_ context.Context) ([]openapi.PortfolioStatistic, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) TrailingReturns(_ context.Context) ([]openapi.TrailingReturnRow, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) CurrentHoldings(_ context.Context) (*openapi.HoldingsResponse, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) HoldingsAsOf(_ context.Context, _ time.Time) (*openapi.HoldingsAsOfResponse, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) HoldingsHistory(_ context.Context, _, _ *time.Time) (*openapi.HoldingsHistoryResponse, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) Performance(ctx context.Context, slug string, from, to *time.Time, securities []string) (*openapi.PortfolioPerformance, error) {
	if f.performanceFn != nil {
		return f.performanceFn(ctx, slug, from, to, securities)
	}
	return nil, nil
}
func (f *fakeSnapshotReader) Transactions(_ context.Context, _ portfolio.SnapshotTxFilter) (*openapi.TransactionsResponse, error) {
	return nil, nil
}
func (f *fakeSnapshotReader) Metrics(_ context.Context, _, _ []string) (*openapi.PortfolioMetrics, error) {
	return f.metrics, nil
}
func (f *fakeSnapshotReader) Prediction(_ context.Context) (*openapi.PredictionResponse, error) {
	if f.prediction == nil {
		return nil, portfolio.ErrSnapshotNotFound
	}
	return f.prediction, nil
}
func (f *fakeSnapshotReader) TargetAllocation(_ context.Context) (*openapi.TargetAllocationResponse, error) {
	if f.targetAllocation == nil {
		return nil, portfolio.ErrSnapshotNotFound
	}
	// Return a copy so the handler's in-place edits do not leak between requests.
	out := *f.targetAllocation
	out.Items = append([]openapi.TargetAllocationItem(nil), f.targetAllocation.Items...)
	return &out, nil
}
func (f *fakeSnapshotReader) HoldingsImpact(ctx context.Context, slug string, topN int) (*openapi.HoldingsImpactResponse, error) {
	if f.holdingsImpactFn != nil {
		return f.holdingsImpactFn(ctx, slug, topN)
	}
	return &openapi.HoldingsImpactResponse{
		PortfolioSlug: slug,
		Periods:       []openapi.HoldingsImpactPeriod{},
	}, nil
}

var _ = Describe("Handler.Summary", func() {
	var (
		app    *fiber.App
		store  *fakeStore
		opener *fakeSnapshotOpener
		disp   *countingDispatcher
		sub    = "auth0|owner"
	)

	BeforeEach(func() {
		store = &fakeStore{}
		opener = &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{}}
		disp = &countingDispatcher{runID: uuid.Must(uuid.NewV7())}
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		h := portfolio.NewHandler(store, &fakeStrategyStore{}, opener, disp, nil, nil, strategy.EphemeralOptions{})
		app.Get("/portfolios/:slug/summary", h.Summary)
	})

	It("returns 202 recalculating when status=pending and queues a fresh run", func() {
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusPending, SnapshotPath: nil,
		}}

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(1)))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.RecalculatingResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.Status).To(Equal(openapi.RecalculatingResponseStatusRecalculating))
		Expect(got.PortfolioSlug).To(Equal("s1"))
		Expect(got.RunStatus).To(Equal(openapi.RunStatus("queued")))
		Expect(got.PollUrl).To(ContainSubstring("/portfolios/s1/runs/"))
	})

	It("returns 202 and reuses an in-flight run instead of submitting again", func() {
		pid := uuid.Must(uuid.NewV7())
		inflightRun := uuid.Must(uuid.NewV7())
		store.rows = []portfolio.Portfolio{{
			ID: pid, OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusRunning, SnapshotPath: nil,
		}}
		store.runs = map[uuid.UUID][]portfolio.Run{
			pid: {{ID: inflightRun, PortfolioID: pid, Status: "running"}},
		}

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(0)))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.RecalculatingResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.RunId.String()).To(Equal(inflightRun.String()))
		Expect(got.RunStatus).To(Equal(openapi.RunStatus("running")))
	})

	It("returns 202 when snapshot path is set but the file cannot be opened", func() {
		path := "/missing/snap.sqlite"
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		// opener.readers does not contain the path → Open returns error.

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(1)))
	})

	It("returns 202 with the race-winner's run id when Submit races against the unique index", func() {
		pid := uuid.Must(uuid.NewV7())
		raceWinner := uuid.Must(uuid.NewV7())
		store.rows = []portfolio.Portfolio{{
			ID: pid, OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusPending, SnapshotPath: nil,
		}}
		// Simulate the race: ListRuns initially returns nothing, then a concurrent
		// caller inserts the run row and our Submit fails with ErrRunInFlight.
		disp.err = portfolio.ErrRunInFlight
		disp.onSubmit = func(p uuid.UUID) {
			store.runs = map[uuid.UUID][]portfolio.Run{
				p: {{ID: raceWinner, PortfolioID: p, Status: "queued"}},
			}
		}

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(1)))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.RecalculatingResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.RunId.String()).To(Equal(raceWinner.String()))
	})

	It("auto-resubmits on a single failed run but stops after two consecutive failures", func() {
		// Snapshot reads on a 'failed' portfolio used to submit a new run on
		// every request, so deterministic failures looped forever. The cap
		// allows one auto-retry after a failure; a second consecutive failure
		// surfaces 503 instead of queueing a third doomed run.
		pid := uuid.Must(uuid.NewV7())
		lastErr := "strategy not installed"
		store.rows = []portfolio.Portfolio{{
			ID: pid, OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusFailed, LastError: &lastErr,
		}}
		store.runs = map[uuid.UUID][]portfolio.Run{
			pid: {{ID: uuid.Must(uuid.NewV7()), PortfolioID: pid, Status: "failed"}},
		}

		// First read: one prior failure, expect auto-retry (202).
		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(1)))

		// Simulate the auto-retry also failing.
		store.runs[pid] = append([]portfolio.Run{
			{ID: uuid.Must(uuid.NewV7()), PortfolioID: pid, Status: "failed"},
		}, store.runs[pid]...)

		// Second read: two consecutive failures, expect 503 with last_error.
		req = httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err = app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusServiceUnavailable))
		Expect(disp.calls.Load()).To(Equal(int64(1)), "no third submit after two consecutive failures")
		body, _ := io.ReadAll(resp.Body)
		Expect(string(body)).To(ContainSubstring(lastErr))
	})

	It("auto-retries after a success even if older runs failed", func() {
		// Counting "consecutive failures" must reset at the most recent
		// success, otherwise a portfolio that recovered would never auto-retry
		// again after a single new failure.
		pid := uuid.Must(uuid.NewV7())
		lastErr := "transient"
		store.rows = []portfolio.Portfolio{{
			ID: pid, OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusFailed, LastError: &lastErr,
		}}
		// ListRuns returns most-recent first: failed, success, failed.
		store.runs = map[uuid.UUID][]portfolio.Run{
			pid: {
				{ID: uuid.Must(uuid.NewV7()), PortfolioID: pid, Status: "failed"},
				{ID: uuid.Must(uuid.NewV7()), PortfolioID: pid, Status: "success"},
				{ID: uuid.Must(uuid.NewV7()), PortfolioID: pid, Status: "failed"},
			},
		}

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
		Expect(disp.calls.Load()).To(Equal(int64(1)))
	})

	It("returns 200 with the summary payload when the snapshot opens", func() {
		path := "/fake/snap.sqlite"
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		sharpe := 1.23
		wantSummary := &openapi.PortfolioSummary{
			CurrentValue: 103000,
			Sharpe:       &sharpe,
		}
		opener.readers[path] = &fakeSnapshotReader{summary: wantSummary}

		req := httptest.NewRequest("GET", "/portfolios/s1/summary", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.PortfolioSummary
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.CurrentValue).To(Equal(wantSummary.CurrentValue))
	})
})

var _ = Describe("Handler.Metrics", func() {
	var (
		app    *fiber.App
		store  *fakeStore
		opener *fakeSnapshotOpener
		sub    = "auth0|owner"
	)

	BeforeEach(func() {
		store = &fakeStore{}
		opener = &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{}}
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		h := portfolio.NewHandler(store, &fakeStrategyStore{}, opener, nil, nil, nil, strategy.EphemeralOptions{})
		app.Get("/portfolios/:slug/metrics", h.Metrics)
	})

	It("returns 501 when no dispatcher is configured and snapshot is missing", func() {
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusPending, SnapshotPath: nil,
		}}
		req := httptest.NewRequest("GET", "/portfolios/s1/metrics", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusNotImplemented))
	})

	It("returns 200 with metrics payload", func() {
		path := "/fake/snap.sqlite"
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		sharpeVal := 1.55
		g := openapi.MetricGroup{"Sharpe": []*float64{&sharpeVal}}
		want := &openapi.PortfolioMetrics{
			Windows: []string{"since_inception"},
			Summary: &g,
		}
		opener.readers[path] = &fakeSnapshotReader{metrics: want}

		req := httptest.NewRequest("GET", "/portfolios/s1/metrics", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.PortfolioMetrics
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.Windows).To(Equal([]string{"since_inception"}))
	})

	It("passes window and metric query params to reader", func() {
		path := "/fake/snap.sqlite"
		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}

		var capturedWindows, capturedMetrics []string
		capturingReader := &capturingMetricsReader{
			fakeSnapshotReader: &fakeSnapshotReader{
				metrics: &openapi.PortfolioMetrics{Windows: []string{"since_inception", "1yr"}},
			},
			onMetrics: func(w, m []string) {
				capturedWindows = w
				capturedMetrics = m
			},
		}
		opener.readers[path] = capturingReader

		req := httptest.NewRequest("GET", "/portfolios/s1/metrics?window=since_inception,1yr&metric=Sharpe,Beta", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))
		Expect(capturedWindows).To(Equal([]string{"since_inception", "1yr"}))
		Expect(capturedMetrics).To(Equal([]string{"Sharpe", "Beta"}))
	})
})

type capturingMetricsReader struct {
	*fakeSnapshotReader
	onMetrics func(windows, metrics []string)
}

func (c *capturingMetricsReader) Metrics(ctx context.Context, windows, metrics []string) (*openapi.PortfolioMetrics, error) {
	c.onMetrics(windows, metrics)
	return c.fakeSnapshotReader.Metrics(ctx, windows, metrics)
}

var _ = Describe("Handler.Prediction", func() {
	var (
		app    *fiber.App
		store  *fakeStore
		opener *fakeSnapshotOpener
		reader *fakeSnapshotReader
		sub    = "auth0|owner"
		path   = "/fake/snap.sqlite"
	)

	BeforeEach(func() {
		store = &fakeStore{}
		reader = &fakeSnapshotReader{}
		opener = &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{path: reader}}
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		h := portfolio.NewHandler(store, &fakeStrategyStore{}, opener, &countingDispatcher{runID: uuid.Must(uuid.NewV7())}, nil, nil, strategy.EphemeralOptions{})
		app.Get("/portfolios/:slug/prediction", h.Prediction)

		store.rows = []portfolio.Portfolio{{
			ID: uuid.Must(uuid.NewV7()), OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
	})

	It("returns the snapshot's prediction", func() {
		ticker := "QQQ"
		reader.prediction = &openapi.PredictionResponse{
			Date: openapi_types.Date{Time: time.Date(2024, 1, 11, 0, 0, 0, 0, time.UTC)},
			Transactions: []openapi.PredictedTransaction{
				{Type: "buy", Ticker: &ticker},
			},
			Holdings: []openapi.PredictedHolding{
				{Ticker: "QQQ", Quantity: 30, MarketValue: 12000, Weight: 1},
			},
			TotalMarketValue: 12000,
		}

		req := httptest.NewRequest("GET", "/portfolios/s1/prediction", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

		body, _ := io.ReadAll(resp.Body)
		var got openapi.PredictionResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.Date.Format("2006-01-02")).To(Equal("2024-01-11"))
		Expect(got.Transactions).To(HaveLen(1))
		Expect(got.Holdings).To(HaveLen(1))
		Expect(got.TotalMarketValue).To(BeNumerically("==", 12000))
	})

	It("returns 404 when the snapshot recorded no prediction", func() {
		// reader.prediction is nil → fake returns ErrSnapshotNotFound.
		req := httptest.NewRequest("GET", "/portfolios/s1/prediction", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
	})
})

type fakeSecurityNamer struct {
	names map[string]string
	err   error
}

func (f fakeSecurityNamer) SecurityNames(_ context.Context, _ []string) (map[string]string, error) {
	return f.names, f.err
}

var _ = Describe("Handler.TargetAllocation", func() {
	var (
		app         *fiber.App
		store       *fakeStore
		reader      *fakeSnapshotReader
		handler     *portfolio.Handler
		portfolioID uuid.UUID
		runID       uuid.UUID
		sub         = "auth0|owner"
		path        = "/fake/snap.sqlite"
		qqqFigi     = "BBG000BDTF76"
	)

	get := func(slug string) (*http.Response, []byte) {
		req := httptest.NewRequest("GET", "/portfolios/"+slug+"/target-allocation", nil)
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		body, _ := io.ReadAll(resp.Body)
		return resp, body
	}

	BeforeEach(func() {
		portfolioID = uuid.Must(uuid.NewV7())
		runID = uuid.Must(uuid.NewV7())
		olderRun := uuid.Must(uuid.NewV7())
		olderPath := "/fake/older.sqlite"

		store = &fakeStore{runs: map[uuid.UUID][]portfolio.Run{
			portfolioID: {
				{ID: olderRun, PortfolioID: portfolioID, Status: "success", SnapshotPath: &olderPath},
				{ID: runID, PortfolioID: portfolioID, Status: "success", SnapshotPath: &path},
			},
		}}
		store.rows = []portfolio.Portfolio{{
			ID: portfolioID, OwnerSub: sub, Slug: "s1",
			Status: portfolio.StatusReady, SnapshotPath: &path,
		}}
		reader = &fakeSnapshotReader{
			targetAllocation: &openapi.TargetAllocationResponse{
				AsOf:         openapi_types.Date{Time: time.Date(2024, 1, 11, 0, 0, 0, 0, time.UTC)},
				AllocationId: "p1-0123456789abcdef",
				Items: []openapi.TargetAllocationItem{
					{Ticker: "QQQ", Figi: &qqqFigi, Weight: 0.6},
					{Ticker: "XYZ", Weight: 0.3},
				},
				CashWeight:   0.1,
				WeightSource: openapi.PostTrade,
			},
		}
		opener := &fakeSnapshotOpener{readers: map[string]portfolio.SnapshotReader{path: reader}}
		app = fiber.New(fiber.Config{JSONEncoder: sonic.Marshal, JSONDecoder: sonic.Unmarshal})
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		handler = portfolio.NewHandler(store, &fakeStrategyStore{}, opener, &countingDispatcher{runID: uuid.Must(uuid.NewV7())}, nil, nil, strategy.EphemeralOptions{})
		app.Get("/portfolios/:slug/target-allocation", handler.TargetAllocation)
	})

	It("returns the allocation with run id, next trade date and names filled in", func() {
		handler.WithSecurityNames(fakeSecurityNamer{names: map[string]string{qqqFigi: "Invesco QQQ Trust"}})
		reader.prediction = &openapi.PredictionResponse{
			Date: openapi_types.Date{Time: time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)},
		}

		resp, body := get("s1")
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

		var got openapi.TargetAllocationResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.RunId).To(Equal(runID))
		Expect(got.AllocationId).To(Equal("p1-0123456789abcdef"))
		Expect(got.AsOf.Format("2006-01-02")).To(Equal("2024-01-11"))
		Expect(got.NextTradeDate).NotTo(BeNil())
		Expect(got.NextTradeDate.Format("2006-01-02")).To(Equal("2024-02-29"))
		Expect(got.WeightSource).To(Equal(openapi.PostTrade))
		Expect(got.CashWeight).To(BeNumerically("==", 0.1))
		Expect(got.Items).To(HaveLen(2))
		Expect(*got.Items[0].Name).To(Equal("Invesco QQQ Trust"))
		Expect(got.Items[1].Name).To(BeNil())
	})

	It("emits null for nextTradeDate, figi and name rather than omitting them", func() {
		resp, body := get("s1")
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))

		var raw map[string]any
		Expect(sonic.Unmarshal(body, &raw)).To(Succeed())
		Expect(raw).To(HaveKeyWithValue("nextTradeDate", BeNil()))
		item := raw["items"].([]any)[1].(map[string]any)
		Expect(item).To(HaveKeyWithValue("figi", BeNil()))
		Expect(item).To(HaveKeyWithValue("name", BeNil()))
	})

	It("leaves names null when the lookup fails", func() {
		handler.WithSecurityNames(fakeSecurityNamer{err: errors.New("pv-data down")})

		resp, body := get("s1")
		Expect(resp.StatusCode).To(Equal(fiber.StatusOK))
		var got openapi.TargetAllocationResponse
		Expect(sonic.Unmarshal(body, &got)).To(Succeed())
		Expect(got.Items[0].Name).To(BeNil())
	})

	It("returns 202 while the portfolio is recalculating", func() {
		store.rows[0].Status = portfolio.StatusPending
		store.rows[0].SnapshotPath = nil

		resp, _ := get("s1")
		Expect(resp.StatusCode).To(Equal(fiber.StatusAccepted))
	})

	It("returns 404 for an unknown portfolio", func() {
		resp, _ := get("nope")
		Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
	})

	It("returns 404 when the snapshot has no trade batch", func() {
		reader.targetAllocation = nil

		resp, _ := get("s1")
		Expect(resp.StatusCode).To(Equal(fiber.StatusNotFound))
	})
})

var _ = Describe("Create with date period", func() {
	installedVer := "v1.0.0"
	describeJSON := []byte(`{"shortCode":"adm","name":"ADM","description":"","parameters":[{"name":"riskOn","type":"universe"}],"presets":[{"name":"standard","parameters":{"riskOn":"VFINX,PRIDX,QQQ"}}],"schedule":"@monthend","benchmark":"SPY"}`)

	newSetup := func(disp portfolio.Dispatcher) (*fakeStore, *fiber.App) {
		store := &fakeStore{}
		strategies := &fakeStrategyStore{
			row: strategy.Strategy{
				ShortCode:    "adm",
				IsOfficial:   true,
				InstalledVer: &installedVer,
				DescribeJSON: describeJSON,
			},
		}
		h := portfolio.NewHandler(store, strategies, nil, disp, nil, nil, strategy.EphemeralOptions{})
		app := fiber.New()
		app.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, "auth0|user-1")
			return c.Next()
		})
		app.Post("/portfolios", h.Create)
		return store, app
	}

	It("always submits a run on creation", func() {
		disp := &countingDispatcher{runID: uuid.Must(uuid.NewV7())}
		_, app := newSetup(disp)

		body := `{"name":"test","strategyCode":"adm","parameters":{"riskOn":"VFINX,PRIDX,QQQ"}}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusCreated))
		Expect(disp.calls.Load()).To(Equal(int64(1)))
	})

	It("stores startDate and endDate on the portfolio", func() {
		disp := &countingDispatcher{runID: uuid.Must(uuid.NewV7())}
		store, app := newSetup(disp)

		body := `{"name":"dated","strategyCode":"adm","parameters":{"riskOn":"VFINX,PRIDX,QQQ"},"startDate":"2020-01-01","endDate":"2024-12-31"}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusCreated))
		Expect(store.rows).To(HaveLen(1))
		Expect(store.rows[0].StartDate).NotTo(BeNil())
		Expect(store.rows[0].StartDate.Format("2006-01-02")).To(Equal("2020-01-01"))
		Expect(store.rows[0].EndDate).NotTo(BeNil())
		Expect(store.rows[0].EndDate.Format("2006-01-02")).To(Equal("2024-12-31"))
	})

	It("returns 422 for an invalid startDate format", func() {
		disp := &countingDispatcher{runID: uuid.Must(uuid.NewV7())}
		_, app := newSetup(disp)

		body := `{"name":"x","strategyCode":"adm","parameters":{"riskOn":"VFINX,PRIDX,QQQ"},"startDate":"not-a-date"}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusUnprocessableEntity))
	})

	It("returns 422 when endDate is before startDate", func() {
		disp := &countingDispatcher{runID: uuid.Must(uuid.NewV7())}
		_, app := newSetup(disp)

		body := `{"name":"x","strategyCode":"adm","parameters":{"riskOn":"VFINX,PRIDX,QQQ"},"startDate":"2024-01-01","endDate":"2020-01-01"}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusUnprocessableEntity))
	})

	It("rolls back the portfolio row and returns 503 when dispatcher is full", func() {
		disp := &countingDispatcher{err: portfolio.ErrQueueFull}
		store, app := newSetup(disp)

		body := `{"name":"test","strategyCode":"adm","parameters":{"riskOn":"VFINX,PRIDX,QQQ"}}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusServiceUnavailable))
		Expect(store.rows).To(BeEmpty())
	})
})

// buildFakeStrategyBin compiles strategy/testdata/fake-strategy-src into a
// tempdir and returns the binary path. Caller owns cleanup of filepath.Dir(bin).
func buildFakeStrategyBin() string {
	src, err := filepath.Abs("../strategy/testdata/fake-strategy-src")
	Expect(err).NotTo(HaveOccurred())
	dir, err := os.MkdirTemp("", "fakebin-*")
	Expect(err).NotTo(HaveOccurred())
	bin := filepath.Join(dir, "strategy.bin")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = src
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	Expect(cmd.Run()).To(Succeed(), buf.String())
	return bin
}

var _ = Describe("POST /portfolios with strategyCloneUrl", func() {
	const sub = "auth0|user-1"

	newApp := func(builder strategy.BuilderFunc, urlValidator strategy.URLValidatorFunc) (*fakeStore, *fiber.App) {
		st := &fakeStore{}
		h := portfolio.NewHandler(st, &fakeStrategyStore{}, nil, nil,
			builder, urlValidator, strategy.EphemeralOptions{})
		a := fiber.New()
		a.Use(func(c fiber.Ctx) error {
			c.Locals(types.AuthSubjectKey{}, sub)
			return c.Next()
		})
		a.Post("/portfolios", h.Create)
		return st, a
	}

	It("returns 201 and persists the portfolio on the happy path", func() {
		fakeBuilder := func(_ context.Context, _ strategy.EphemeralOptions) (string, func(), error) {
			bin := buildFakeStrategyBin()
			return bin, func() { os.RemoveAll(filepath.Dir(bin)) }, nil
		}
		urlValidator := func(string) error { return nil }

		st, a := newApp(fakeBuilder, urlValidator)

		reqBody := `{"name":"u1","strategyCloneUrl":"https://github.com/foo/bar","parameters":{"riskOn":"SPY"}}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(reqBody))
		req.Header.Set("Content-Type", "application/json")
		resp, err := a.Test(req, fiber.TestConfig{Timeout: 30 * time.Second}) // go build may take a while
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusCreated))

		Expect(st.rows).To(HaveLen(1))
		row := st.rows[0]
		Expect(row.StrategyCloneURL).To(Equal("https://github.com/foo/bar"))
		Expect(row.StrategyVer).To(BeNil())
		Expect(row.StrategyCode).To(Equal("fake"))
		Expect(row.StrategyDescribeJSON).NotTo(BeEmpty())
	})

	It("returns 422 when both strategyCode and strategyCloneUrl are set", func() {
		_, a := newApp(nil, func(string) error { return nil })

		reqBody := `{"name":"x","strategyCode":"adm","strategyCloneUrl":"https://github.com/foo/bar","parameters":{}}`
		req := httptest.NewRequest("POST", "/portfolios", bytes.NewBufferString(reqBody))
		req.Header.Set("Content-Type", "application/json")
		resp, err := a.Test(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(fiber.StatusUnprocessableEntity))
	})
})
