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

package backtest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/backtest"
	"github.com/penny-vault/pv-api/snapshot"
)

type fakePortfolioStore struct {
	row             backtest.PortfolioRow
	markRunning     bool
	markReady       bool
	markFailed      string
	lastKpis        backtest.SetKpis
	snapshotOut     string
	durationMsOk    int32
	PruneRunsCalls  []uuid.UUID
	PruneRunsReturn []string
}

func (f *fakePortfolioStore) GetByID(_ context.Context, _ uuid.UUID) (backtest.PortfolioRow, error) {
	return f.row, nil
}
func (f *fakePortfolioStore) MarkRunningTx(_ context.Context, _, _ uuid.UUID) error {
	f.markRunning = true
	return nil
}
func (f *fakePortfolioStore) MarkReadyTx(_ context.Context, _, _ uuid.UUID, path string,
	currentValue float64, ytdReturn, maxDrawdown, sharpe, cagr *float64,
	inceptionDate time.Time, durationMs int32) error {
	f.markReady = true
	f.snapshotOut = path
	f.lastKpis = backtest.SetKpis{
		CurrentValue:  currentValue,
		YtdReturn:     ytdReturn,
		MaxDrawdown:   maxDrawdown,
		Sharpe:        sharpe,
		Cagr:          cagr,
		InceptionDate: inceptionDate,
	}
	f.durationMsOk = durationMs
	return nil
}
func (f *fakePortfolioStore) MarkFailedTx(_ context.Context, _, _ uuid.UUID, errMsg string, _ int32) error {
	f.markFailed = errMsg
	return nil
}
func (f *fakePortfolioStore) PruneRuns(_ context.Context, id uuid.UUID) ([]string, error) {
	f.PruneRunsCalls = append(f.PruneRunsCalls, id)
	return f.PruneRunsReturn, nil
}

type fakeRunStoreFull struct {
	fakeRunStore
	updatedFailed string
}

func (f *fakeRunStoreFull) UpdateRunRunning(_ context.Context, _ uuid.UUID) error { return nil }
func (f *fakeRunStoreFull) UpdateRunSuccess(_ context.Context, _ uuid.UUID, _ string, _ int32) error {
	return nil
}
func (f *fakeRunStoreFull) UpdateRunFailed(_ context.Context, _ uuid.UUID, msg string, _ int32) error {
	f.updatedFailed = msg
	return nil
}

// fakeNotifier records whether NotifyRunComplete was invoked and with what
// success flag, so tests can assert the manual-vs-scheduled email gate.
type fakeNotifier struct {
	calls  int
	lastOK bool
	err    error
}

func (f *fakeNotifier) NotifyRunComplete(_ context.Context, _, _ uuid.UUID, success bool) error {
	f.calls++
	f.lastOK = success
	return f.err
}

var _ = Describe("Run orchestration", func() {
	It("writes a fresh snapshot, renames it, and updates the portfolio row", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		rs := &fakeRunStoreFull{}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, rs,
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		runID := uuid.New()
		err := r.Run(context.Background(), ps.row.ID, runID, true)
		Expect(err).NotTo(HaveOccurred())

		Expect(ps.markRunning).To(BeTrue())
		Expect(ps.markReady).To(BeTrue())
		Expect(ps.markFailed).To(BeEmpty())
		Expect(ps.lastKpis.CurrentValue).To(BeNumerically("~", 103000, 0.01))

		Expect(ps.snapshotOut).To(Equal(filepath.Join(snapsDir, ps.row.ID.String(), runID.String()+".sqlite")))
		_, stErr := os.Stat(ps.snapshotOut)
		Expect(stErr).NotTo(HaveOccurred())
		_, stErr = os.Stat(ps.snapshotOut + ".tmp")
		Expect(os.IsNotExist(stErr)).To(BeTrue())
	})

	It("sends an alert for a scheduled run but not for a manual run", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		cfg := backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"}
		resolve := func(_ context.Context, _, _ string) (string, func(), error) {
			return fakeStratBin, func() {}, nil
		}
		newPortfolio := func() *fakePortfolioStore {
			return &fakePortfolioStore{row: backtest.PortfolioRow{
				ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
				Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
			}}
		}

		scheduledPS := newPortfolio()
		scheduledNotifier := &fakeNotifier{}
		scheduledRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			scheduledPS, &fakeRunStoreFull{}, resolve).WithNotifier(scheduledNotifier)
		Expect(scheduledRunner.Run(context.Background(), scheduledPS.row.ID, uuid.New(), true)).To(Succeed())
		Expect(scheduledNotifier.calls).To(Equal(1))
		Expect(scheduledNotifier.lastOK).To(BeTrue())

		manualPS := newPortfolio()
		manualNotifier := &fakeNotifier{}
		manualRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			manualPS, &fakeRunStoreFull{}, resolve).WithNotifier(manualNotifier)
		Expect(manualRunner.Run(context.Background(), manualPS.row.ID, uuid.New(), false)).To(Succeed())
		Expect(manualNotifier.calls).To(Equal(0))
	})

	It("calls every notifier for a scheduled run, and none for a manual run", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		cfg := backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"}
		resolve := func(_ context.Context, _, _ string) (string, func(), error) {
			return fakeStratBin, func() {}, nil
		}
		newPortfolio := func() *fakePortfolioStore {
			return &fakePortfolioStore{row: backtest.PortfolioRow{
				ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
				Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
			}}
		}

		email, push := &fakeNotifier{err: errors.New("mailgun down")}, &fakeNotifier{}
		scheduledPS := newPortfolio()
		scheduledRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			scheduledPS, &fakeRunStoreFull{}, resolve).WithNotifier(email).WithNotifier(push)
		Expect(scheduledRunner.Run(context.Background(), scheduledPS.row.ID, uuid.New(), true)).To(Succeed())
		Expect(email.calls).To(Equal(1))
		Expect(push.calls).To(Equal(1), "a failing notifier must not stop the next one")

		manualEmail, manualPush := &fakeNotifier{}, &fakeNotifier{}
		manualPS := newPortfolio()
		manualRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			manualPS, &fakeRunStoreFull{}, resolve).WithNotifier(manualEmail).WithNotifier(manualPush)
		Expect(manualRunner.Run(context.Background(), manualPS.row.ID, uuid.New(), false)).To(Succeed())
		Expect(manualEmail.calls).To(Equal(0))
		Expect(manualPush.calls).To(Equal(0))
	})

	It("notifies a scheduled run's failure, but not a run interrupted by shutdown", func() {
		newPortfolio := func() *fakePortfolioStore {
			return &fakePortfolioStore{row: backtest.PortfolioRow{
				ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
				Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
			}}
		}
		cfg := backtest.Config{SnapshotsDir: GinkgoT().TempDir(), RunnerMode: "host"}

		failedPS := newPortfolio()
		failedNotifier := &fakeNotifier{}
		failingResolve := func(_ context.Context, _, _ string) (string, func(), error) {
			return "", nil, errors.New("clone failed")
		}
		failedRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			failedPS, &fakeRunStoreFull{}, failingResolve).WithNotifier(failedNotifier)
		Expect(failedRunner.Run(context.Background(), failedPS.row.ID, uuid.New(), true)).NotTo(Succeed())
		Expect(failedNotifier.calls).To(Equal(1))
		Expect(failedNotifier.lastOK).To(BeFalse())

		// Shutdown cancels the dispatcher's context mid-run.
		ctx, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		interruptedPS := newPortfolio()
		interruptedNotifier := &fakeNotifier{}
		interruptingResolve := func(_ context.Context, _, _ string) (string, func(), error) {
			shutdown()
			return "", nil, context.Canceled
		}
		interruptedRunner := backtest.NewRunner(cfg, &backtest.HostRunner{}, backtest.ArtifactBinary,
			interruptedPS, &fakeRunStoreFull{}, interruptingResolve).WithNotifier(interruptedNotifier)
		err := interruptedRunner.Run(ctx, interruptedPS.row.ID, uuid.New(), true)
		Expect(errors.Is(err, backtest.ErrTimedOut)).To(BeTrue())
		Expect(interruptedNotifier.calls).To(Equal(0))
	})

	It("records a failure when the runner fails", func() {
		snapsDir := GinkgoT().TempDir()
		Expect(os.Setenv("FAKESTRAT_BEHAVIOR", "fail")).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_BEHAVIOR") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		rs := &fakeRunStoreFull{}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host", Timeout: 5 * time.Second},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, rs,
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		err := r.Run(context.Background(), ps.row.ID, uuid.New(), true)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, backtest.ErrRunnerFailed)).To(BeTrue())
		Expect(ps.markFailed).NotTo(BeEmpty())
	})

	It("calls cleanup after a successful run", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		rs := &fakeRunStoreFull{}

		var cleanupCalls atomic.Int32
		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, rs,
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() { cleanupCalls.Add(1) }, nil
			})

		Expect(r.Run(context.Background(), ps.row.ID, uuid.New(), true)).To(Succeed())
		Expect(cleanupCalls.Load()).To(Equal(int32(1)))
	})

	It("fires hub.Complete with success when the run succeeds", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		runID := uuid.New()
		hub := backtest.NewProgressHub()
		events, _ := hub.Subscribe(runID)

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			}).WithProgressHub(hub)

		Expect(r.Run(context.Background(), ps.row.ID, runID, true)).To(Succeed())

		var terminal *backtest.TerminalEvent
		for evt := range events {
			if evt.Terminal != nil {
				terminal = evt.Terminal
				break
			}
		}
		Expect(terminal).NotTo(BeNil())
		Expect(terminal.Status).To(Equal("success"))
	})

	It("fires hub.Complete with failed when the run fails", func() {
		snapsDir := GinkgoT().TempDir()
		Expect(os.Setenv("FAKESTRAT_BEHAVIOR", "fail")).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_BEHAVIOR") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		runID := uuid.New()
		hub := backtest.NewProgressHub()
		events, _ := hub.Subscribe(runID)

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host", Timeout: 5 * time.Second},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			}).WithProgressHub(hub)

		Expect(r.Run(context.Background(), ps.row.ID, runID, true)).To(MatchError(backtest.ErrRunnerFailed))

		var terminal *backtest.TerminalEvent
		for evt := range events {
			if evt.Terminal != nil {
				terminal = evt.Terminal
				break
			}
		}
		Expect(terminal).NotTo(BeNil())
		Expect(terminal.Status).To(Equal("failed"))
	})

	It("calls cleanup after a runner failure", func() {
		snapsDir := GinkgoT().TempDir()
		Expect(os.Setenv("FAKESTRAT_BEHAVIOR", "fail")).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_BEHAVIOR") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}
		rs := &fakeRunStoreFull{}

		var cleanupCalls atomic.Int32
		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host", Timeout: 5 * time.Second},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, rs,
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() { cleanupCalls.Add(1) }, nil
			})

		err := r.Run(context.Background(), ps.row.ID, uuid.New(), true)
		Expect(errors.Is(err, backtest.ErrRunnerFailed)).To(BeTrue())
		Expect(cleanupCalls.Load()).To(Equal(int32(1)))
	})

	It("calls PruneRuns after MarkReadyTx", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		Expect(r.Run(context.Background(), ps.row.ID, uuid.New(), true)).To(Succeed())
		Expect(ps.PruneRunsCalls).To(HaveLen(1))
		Expect(ps.PruneRunsCalls[0]).To(Equal(ps.row.ID))
	})

	It("calls PruneRuns after MarkFailedTx", func() {
		snapsDir := GinkgoT().TempDir()
		Expect(os.Setenv("FAKESTRAT_BEHAVIOR", "fail")).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_BEHAVIOR") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host", Timeout: 5 * time.Second},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		err := r.Run(context.Background(), ps.row.ID, uuid.New(), true)
		Expect(errors.Is(err, backtest.ErrRunnerFailed)).To(BeTrue())
		Expect(ps.PruneRunsCalls).To(HaveLen(1))
	})

	It("does not delete the active snapshot when pruning an older run's path", func() {
		// Regression: snapshots used to share one path per portfolio, so prune
		// of any older row would os.Remove the file the latest run had just
		// written. With per-run paths, run #1's path differs from run #2's,
		// and pruning the older entry must leave the active snapshot intact.
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		ps := &fakePortfolioStore{row: backtest.PortfolioRow{
			ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
			Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
		}}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		firstRunID := uuid.New()
		Expect(r.Run(context.Background(), ps.row.ID, firstRunID, true)).To(Succeed())
		firstPath := ps.snapshotOut
		_, stErr := os.Stat(firstPath)
		Expect(stErr).NotTo(HaveOccurred())

		// Simulate the scheduler re-running: prune will return the first run's
		// path now that it's "older" than the about-to-complete run.
		ps.PruneRunsReturn = []string{firstPath}
		ps.row.Status = "queued"

		secondRunID := uuid.New()
		Expect(r.Run(context.Background(), ps.row.ID, secondRunID, true)).To(Succeed())

		Expect(ps.snapshotOut).NotTo(Equal(firstPath))
		_, stErr = os.Stat(ps.snapshotOut)
		Expect(stErr).NotTo(HaveOccurred(), "active snapshot must survive prune of older run")
		_, stErr = os.Stat(firstPath)
		Expect(os.IsNotExist(stErr)).To(BeTrue(), "older run's snapshot should have been pruned")
	})

	It("removes snapshot files returned by PruneRuns", func() {
		snapsDir := GinkgoT().TempDir()

		fixture := filepath.Join(GinkgoT().TempDir(), "fx.sqlite")
		Expect(snapshot.BuildTestSnapshot(fixture)).To(Succeed())
		Expect(os.Setenv("FAKESTRAT_FIXTURE", fixture)).To(Succeed())
		DeferCleanup(func() { os.Unsetenv("FAKESTRAT_FIXTURE") })

		// Create a temp file that PruneRuns will return as stale snapshot path.
		tmpFile, err := os.CreateTemp("", "stale-snapshot-*.sqlite")
		Expect(err).NotTo(HaveOccurred())
		stalePath := tmpFile.Name()
		Expect(tmpFile.Close()).To(Succeed())
		DeferCleanup(func() { os.Remove(stalePath) }) // best-effort cleanup if test fails

		ps := &fakePortfolioStore{
			row: backtest.PortfolioRow{
				ID: uuid.New(), StrategyCode: "fake", StrategyVer: "v0.0.0",
				Parameters: map[string]any{}, Benchmark: "SPY", Status: "queued",
			},
			PruneRunsReturn: []string{stalePath},
		}

		r := backtest.NewRunner(backtest.Config{SnapshotsDir: snapsDir, RunnerMode: "host"},
			&backtest.HostRunner{}, backtest.ArtifactBinary, ps, &fakeRunStoreFull{},
			func(_ context.Context, _, _ string) (string, func(), error) {
				return fakeStratBin, func() {}, nil
			})

		Expect(r.Run(context.Background(), ps.row.ID, uuid.New(), true)).To(Succeed())
		_, statErr := os.Stat(stalePath)
		Expect(os.IsNotExist(statErr)).To(BeTrue())
	})
})
