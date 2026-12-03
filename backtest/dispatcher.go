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

package backtest

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// Run trigger values, persisted on backtest_runs.triggered_by. Scheduled runs
// are dispatched by the nightly scheduler; manual runs come from a user action.
// The distinction drives two behaviors: ClaimDue counts only scheduled runs as
// "ran today", and only scheduled runs send alert emails.
const (
	TriggerScheduled = "scheduled"
	TriggerManual    = "manual"
)

// RunStore is the subset of portfolio.RunStore the dispatcher needs.
// Declared here (not imported from portfolio) to avoid the cycle
// backtest → portfolio.
type RunStore interface {
	CreateRun(ctx context.Context, portfolioID uuid.UUID, status, trigger string) (RunRow, error)
	UpdateRunRunning(ctx context.Context, runID uuid.UUID) error
	UpdateRunSuccess(ctx context.Context, runID uuid.UUID, snapshotPath string, durationMs int32) error
	UpdateRunFailed(ctx context.Context, runID uuid.UUID, errMsg string, durationMs int32) error
}

// RunRow mirrors portfolio.Run but lives here to avoid the import cycle.
type RunRow struct {
	ID          uuid.UUID
	PortfolioID uuid.UUID
	Status      string
}

// PortfolioStore is the subset of portfolio operations the backtest
// orchestrator needs. Declared here to avoid the cycle backtest → portfolio.
type PortfolioStore interface {
	GetByID(ctx context.Context, portfolioID uuid.UUID) (PortfolioRow, error)
	MarkRunningTx(ctx context.Context, portfolioID, runID uuid.UUID) error
	MarkReadyTx(ctx context.Context, portfolioID, runID uuid.UUID, snapshotPath string,
		currentValue float64, ytdReturn, maxDrawdown, sharpe, cagr *float64,
		inceptionDate time.Time, durationMs int32) error
	MarkFailedTx(ctx context.Context, portfolioID, runID uuid.UUID, errMsg string, durationMs int32) error
	PruneRuns(ctx context.Context, portfolioID uuid.UUID) ([]string, error)
}

// PortfolioRow carries the fields the orchestrator reads from a portfolio.
type PortfolioRow struct {
	ID               uuid.UUID
	StrategyCode     string
	StrategyVer      string
	StrategyCloneURL string // empty for official strategies
	Parameters       map[string]any
	Benchmark        string
	Status           string
	SnapshotPath     *string
	StartDate        *time.Time
	EndDate          *time.Time
	InitialCash      *float64 // nil uses the strategy binary's default
}

// SetKpis carries the KPI values written back to the portfolios row after
// a successful backtest run. Each metric pointer is nil when pvbt did not
// emit a value for it.
type SetKpis struct {
	CurrentValue  float64
	YtdReturn     *float64
	MaxDrawdown   *float64
	Sharpe        *float64
	Cagr          *float64
	InceptionDate time.Time
}

type task struct {
	portfolioID uuid.UUID
	runID       uuid.UUID
	scheduled   bool
}

// Dispatcher is a bounded worker-pool that funnels task submissions to
// backtest.Run invocations.
type Dispatcher struct {
	cfg     Config
	runner  Runner
	runs    RunStore
	runFn   func(ctx context.Context, portfolioID, runID uuid.UUID, scheduled bool) error
	tasks   chan task
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
	started atomic.Bool
}

// NewDispatcher builds a dispatcher. runFn is the orchestration callback;
// production passes backtest.Run (Task 15). Tests pass nil and rely on the
// direct-runner fallback for concurrency assertions.
func NewDispatcher(cfg Config, runner Runner, runs RunStore, runFn func(ctx context.Context, portfolioID, runID uuid.UUID, scheduled bool) error) *Dispatcher {
	cfg.ApplyDefaults()
	return &Dispatcher{
		cfg:    cfg,
		runner: runner,
		runs:   runs,
		runFn:  runFn,
		tasks:  make(chan task, cfg.MaxConcurrency*4),
	}
}

func (d *Dispatcher) Start(parent context.Context) {
	if !d.started.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	d.ctx = ctx
	d.cancel = cancel
	// Tie cancel to parent's lifetime so it always fires even if Shutdown
	// is never called (process exit). Shutdown also calls d.cancel; that
	// invocation is idempotent.
	context.AfterFunc(parent, cancel)
	for i := 0; i < d.cfg.MaxConcurrency; i++ {
		d.wg.Add(1)
		go d.worker()
	}
	log.Info().Int("workers", d.cfg.MaxConcurrency).Msg("backtest dispatcher started")
}

func (d *Dispatcher) Submit(ctx context.Context, portfolioID uuid.UUID, trigger string) (uuid.UUID, error) {
	run, err := d.runs.CreateRun(ctx, portfolioID, "queued", trigger)
	if err != nil {
		return uuid.Nil, err
	}
	select {
	case d.tasks <- task{portfolioID: portfolioID, runID: run.ID, scheduled: trigger == TriggerScheduled}:
		return run.ID, nil
	default:
		// Release the partial unique index on backtest_runs so a future
		// Submit isn't blocked by a row no worker will ever pick up.
		if uerr := d.runs.UpdateRunFailed(ctx, run.ID, "dispatcher queue full", 0); uerr != nil {
			log.Warn().Err(uerr).Stringer("run_id", run.ID).Msg("failed to mark queue-full run as failed")
		}
		return uuid.Nil, ErrQueueFull
	}
}

func (d *Dispatcher) Shutdown(grace time.Duration) error {
	if !d.started.Load() {
		return nil
	}
	close(d.tasks)
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(grace):
	}
	d.cancel()
	return nil
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for t := range d.tasks {
		if d.runFn != nil {
			if err := d.runFn(d.ctx, t.portfolioID, t.runID, t.scheduled); err != nil {
				log.Error().Err(err).Stringer("run_id", t.runID).Msg("backtest run failed")
			}
			continue
		}
		// test-only path: call runner directly so concurrency counters work
		_ = d.runner.Run(d.ctx, RunRequest{})
	}
}
