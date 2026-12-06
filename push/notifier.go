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
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/penny-vault/pv-api/marketcal"
	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/snapshot"
)

const (
	// pollInterval is how often idle workers look for pending runs they
	// were not woken for (e.g. left over from before a restart).
	pollInterval = time.Minute
	// markPendingTimeout bounds the one write NotifyRunComplete makes.
	markPendingTimeout = 5 * time.Second
	// deliveryTimeout bounds delivering one run's notifications.
	deliveryTimeout = 2 * time.Minute

	// DeviceMaxIdle is how long a device may go unseen before it is removed.
	DeviceMaxIdle = 90 * 24 * time.Hour
	// deviceSweepInterval is how often idle devices are removed.
	deviceSweepInterval = 24 * time.Hour
)

// PortfolioLoader loads a portfolio by id, whoever owns it.
type PortfolioLoader interface {
	GetByID(ctx context.Context, id uuid.UUID) (portfolio.Portfolio, error)
}

// SnapshotSummarizer reads the allocation and next-trade prediction from a
// snapshot. Either may be nil when the snapshot does not have it.
type SnapshotSummarizer func(ctx context.Context, path string) (*AllocationSummary, *PredictionSummary, error)

// Notifier turns completed scheduled runs into push notifications. It
// implements backtest.Notifier: NotifyRunComplete only queues the run in
// Postgres; workers started by Run do the rest.
type Notifier struct {
	states     StateStore
	prefs      PreferenceStore
	devices    DeviceStore
	portfolios PortfolioLoader
	sender     Sender
	summarize  SnapshotSummarizer
	now        func() time.Time

	// wake has capacity 1: a full channel already holds a pending wake-up,
	// so a send that would block can be dropped without losing anything.
	wake chan struct{}
}

// NewNotifier builds a Notifier. summarize may be nil to read snapshots
// with SummarizeSnapshot.
func NewNotifier(states StateStore, prefs PreferenceStore, devices DeviceStore,
	portfolios PortfolioLoader, sender Sender, summarize SnapshotSummarizer,
) *Notifier {
	if summarize == nil {
		summarize = SummarizeSnapshot
	}
	return &Notifier{
		states:     states,
		prefs:      prefs,
		devices:    devices,
		portfolios: portfolios,
		sender:     sender,
		summarize:  summarize,
		now:        time.Now,
		wake:       make(chan struct{}, 1),
	}
}

// NotifyRunComplete implements backtest.Notifier. It records the run for
// the workers and returns; it never waits on APNs, and a slow database
// cannot hold up the run for more than markPendingTimeout.
func (n *Notifier) NotifyRunComplete(ctx context.Context, portfolioID, runID uuid.UUID, success bool) error {
	writeCtx, cancel := context.WithTimeout(ctx, markPendingTimeout)
	defer cancel()

	err := n.states.MarkPending(writeCtx, PendingRun{PortfolioID: portfolioID, RunID: runID, Success: success})
	if err != nil {
		log.Error().Err(err).Stringer("portfolio_id", portfolioID).Stringer("run_id", runID).
			Msg("push: could not queue run; its notifications will not be sent")
		return fmt.Errorf("push: queue run: %w", err)
	}
	n.signal()
	return nil
}

func (n *Notifier) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// Run starts workers goroutines that process pending runs until ctx is
// cancelled, and blocks until they have stopped.
func (n *Notifier) Run(ctx context.Context, workers int) {
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() { n.work(ctx) })
	}
	wg.Wait()
}

func (n *Notifier) work(ctx context.Context) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		n.drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-ticker.C:
		}
	}
}

// drain processes pending runs until none is left. Each claim re-signals
// wake so an idle worker joins in during a burst.
func (n *Notifier) drain(ctx context.Context) {
	for ctx.Err() == nil {
		claimed, err := n.ProcessNext(ctx)
		if err != nil {
			log.Error().Err(err).Msg("push: process pending run")
		}
		if !claimed {
			return
		}
		n.signal()
	}
}

// ProcessNext claims and handles one pending run, then delivers its
// notifications. claimed is false when nothing was pending.
func (n *Notifier) ProcessNext(ctx context.Context) (bool, error) {
	var (
		owner         portfolio.Portfolio
		notifications []Notification
	)
	claimed, err := n.states.ProcessNextPending(ctx, func(ctx context.Context, run PendingRun, state State) (State, error) {
		p, err := n.portfolios.GetByID(ctx, run.PortfolioID)
		if err != nil {
			return state, fmt.Errorf("load portfolio %s: %w", run.PortfolioID, err)
		}
		prefs, err := n.prefs.GetPreferences(ctx, run.PortfolioID)
		if err != nil {
			return state, err
		}
		outcome, err := n.outcome(ctx, run, p)
		if err != nil {
			return state, err
		}
		next, produced := Evaluate(outcome, state, prefs)
		owner, notifications = p, produced
		return next, nil
	})
	if err != nil || len(notifications) == 0 {
		return claimed, err
	}

	deliverCtx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	n.deliver(deliverCtx, owner, notifications)
	return claimed, nil
}

// outcome gathers what Evaluate needs about a run.
func (n *Notifier) outcome(ctx context.Context, run PendingRun, p portfolio.Portfolio) (RunOutcome, error) {
	outcome := RunOutcome{Success: run.Success, PortfolioName: p.Name, PortfolioSlug: p.Slug}
	if !run.Success {
		return outcome, nil
	}
	if next, ok := marketcal.NextTradingDay(n.now()); ok {
		outcome.NextTradingDay = next
	}
	if p.SnapshotPath == nil || *p.SnapshotPath == "" {
		return outcome, nil
	}
	allocation, prediction, err := n.summarize(ctx, *p.SnapshotPath)
	if err != nil {
		return outcome, fmt.Errorf("read snapshot for %s: %w", p.ID, err)
	}
	outcome.Allocation, outcome.Prediction = allocation, prediction
	return outcome, nil
}

// deliver sends every notification to every device of the portfolio's
// owner, forgetting devices APNs rejects.
func (n *Notifier) deliver(ctx context.Context, p portfolio.Portfolio, notifications []Notification) {
	if n.sender == nil {
		return
	}
	devices, err := n.devices.ListDevices(ctx, p.OwnerSub)
	if err != nil {
		log.Error().Err(err).Stringer("portfolio_id", p.ID).Msg("push: list devices")
		return
	}
	for _, notification := range notifications {
		for _, device := range devices {
			result, err := n.sender.Send(ctx, device, notification)
			entry := log.Info()
			if err != nil || result.StatusCode != 200 {
				entry = log.Warn().Err(err)
			}
			entry.Str("owner_sub", p.OwnerSub).
				Stringer("portfolio_id", p.ID).
				Str("kind", string(notification.Kind)).
				Str("apns_id", result.APNsID).
				Int("status", result.StatusCode).
				Str("reason", result.Reason).
				Str("environment", string(device.Environment)).
				Str("token_suffix", tokenSuffix(device.Token)).
				Msg("push: send")

			if result.TokenRejected {
				if err := n.devices.DeleteToken(ctx, device.Token); err != nil {
					log.Error().Err(err).Str("token_suffix", tokenSuffix(device.Token)).Msg("push: forget rejected device")
				}
			}
		}
	}
}

// tokenSuffix is the part of a device token safe to log.
func tokenSuffix(token string) string {
	if len(token) <= 8 {
		return token
	}
	return token[len(token)-8:]
}

// SummarizeSnapshot is the production SnapshotSummarizer.
func SummarizeSnapshot(ctx context.Context, path string) (*AllocationSummary, *PredictionSummary, error) {
	reader, err := snapshot.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = reader.Close() }()

	var allocation *AllocationSummary
	target, err := reader.TargetAllocation(ctx)
	switch {
	case errors.Is(err, snapshot.ErrNotFound):
	case err != nil:
		return nil, nil, err
	default:
		allocation = &AllocationSummary{ID: target.AllocationID(), Weights: target.CanonicalWeights()}
	}

	var prediction *PredictionSummary
	predicted, err := reader.Prediction(ctx)
	switch {
	case errors.Is(err, snapshot.ErrNotFound):
	case err != nil:
		return nil, nil, err
	default:
		prediction = &PredictionSummary{Date: predicted.Date.Time, TradeCount: len(predicted.Transactions)}
	}
	return allocation, prediction, nil
}

// SweepIdleDevices removes devices not seen for DeviceMaxIdle, once now and
// then every day, until ctx is cancelled.
func SweepIdleDevices(ctx context.Context, devices DeviceStore) {
	sweep := func() {
		removed, err := devices.DeleteIdleDevices(ctx, time.Now().Add(-DeviceMaxIdle))
		if err != nil {
			log.Error().Err(err).Msg("push: sweep idle devices")
			return
		}
		if removed > 0 {
			log.Info().Int64("removed", removed).Msg("push: removed idle devices")
		}
	}
	sweep()
	ticker := time.NewTicker(deviceSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}
