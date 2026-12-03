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

package cmd

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/penny-vault/pv-api/backtest"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/snapshot"
	"github.com/penny-vault/pv-api/strategy"
	"github.com/penny-vault/pv-api/types"
)

// singlePortfolioStore is a portfolio.Store holding the last inserted row.
// Methods the create path does not use are left to the nil embedded interface.
type singlePortfolioStore struct {
	portfolio.Store
	saved portfolio.Portfolio
}

func (s *singlePortfolioStore) Insert(_ context.Context, p portfolio.Portfolio) error {
	p.ID = uuid.New()
	s.saved = p
	return nil
}

func (s *singlePortfolioStore) Get(_ context.Context, _, _ string) (portfolio.Portfolio, error) {
	return s.saved, nil
}

// singleStrategyStore is a strategy.ReadStore that always returns one strategy.
type singleStrategyStore struct {
	strategy.ReadStore
	installed strategy.Strategy
}

func (s singleStrategyStore) Get(_ context.Context, _ string) (strategy.Strategy, error) {
	return s.installed, nil
}

// savedPortfolioBacktestStore serves the saved portfolio to the backtest
// orchestrator through the same mapping the server uses.
type savedPortfolioBacktestStore struct {
	backtest.PortfolioStore
	portfolios *singlePortfolioStore
}

func (s savedPortfolioBacktestStore) GetByID(_ context.Context, _ uuid.UUID) (backtest.PortfolioRow, error) {
	return toBacktestPortfolioRow(s.portfolios.saved), nil
}

func (s savedPortfolioBacktestStore) MarkRunningTx(_ context.Context, _, _ uuid.UUID) error {
	return nil
}

func (s savedPortfolioBacktestStore) MarkReadyTx(_ context.Context, _, _ uuid.UUID, _ string,
	_ float64, _, _, _, _ *float64, _ time.Time, _ int32) error {
	return nil
}

func (s savedPortfolioBacktestStore) MarkFailedTx(_ context.Context, _, _ uuid.UUID, _ string, _ int32) error {
	return nil
}

func (s savedPortfolioBacktestStore) PruneRuns(_ context.Context, _ uuid.UUID) ([]string, error) {
	return nil, nil
}

// argRecordingRunner records the strategy args and writes a valid snapshot.
type argRecordingRunner struct {
	args []string
}

func (r *argRecordingRunner) Run(_ context.Context, req backtest.RunRequest) error {
	r.args = req.Args
	return snapshot.BuildTestSnapshot(req.OutPath)
}

func TestCreatedPortfolioInitialCashReachesBacktestArgs(t *testing.T) {
	installedVer := "v1.0.0"
	strategies := singleStrategyStore{installed: strategy.Strategy{
		ShortCode:    "adm",
		InstalledVer: &installedVer,
		DescribeJSON: []byte(`{"shortCode":"adm","name":"ADM","parameters":[],"presets":[],"benchmark":"SPY"}`),
	}}
	portfolios := &singlePortfolioStore{}
	handler := portfolio.NewHandler(portfolios, strategies, nil, nil, nil, nil, strategy.EphemeralOptions{})

	app := fiber.New()
	app.Post("/portfolios", func(c fiber.Ctx) error {
		c.Locals(types.AuthSubjectKey{}, "auth0|user-1")
		return handler.Create(c)
	})

	req := httptest.NewRequest("POST", "/portfolios", strings.NewReader(
		`{"name":"small account","strategyCode":"adm","parameters":{},"initialCash":25000}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("create portfolio: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusCreated {
		t.Fatalf("create status = %d; want %d", resp.StatusCode, fiber.StatusCreated)
	}

	runner := &argRecordingRunner{}
	orchestrator := backtest.NewRunner(backtest.Config{SnapshotsDir: t.TempDir(), RunnerMode: "host"},
		runner, backtest.ArtifactBinary, savedPortfolioBacktestStore{portfolios: portfolios}, nil,
		func(_ context.Context, _, _ string) (string, func(), error) {
			return "strategy", func() {}, nil
		})
	if err := orchestrator.Run(context.Background(), portfolios.saved.ID, uuid.New(), false); err != nil {
		t.Fatalf("run backtest: %v", err)
	}

	want := []string{"--cash", "25000", "--benchmark", "SPY"}
	if !slices.Equal(runner.args, want) {
		t.Errorf("run args = %v; want %v", runner.args, want)
	}
}
