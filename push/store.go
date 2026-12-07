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
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DeviceStore persists registered devices.
type DeviceStore interface {
	// UpsertDevice registers d, moving the token to d.OwnerSub if another
	// user held it, and refreshes last_seen_at.
	UpsertDevice(ctx context.Context, d Device) (Device, error)
	ListDevices(ctx context.Context, ownerSub string) ([]Device, error)
	// DeleteDevice removes token only if ownerSub owns it, reporting whether
	// a row was removed.
	DeleteDevice(ctx context.Context, ownerSub, token string) (bool, error)
	// DeleteToken removes token whoever owns it (APNs rejected it).
	DeleteToken(ctx context.Context, token string) error
	// DeleteIdleDevices removes devices not seen since seenBefore.
	DeleteIdleDevices(ctx context.Context, seenBefore time.Time) (int64, error)
}

// PreferenceStore persists per-portfolio notification preferences.
type PreferenceStore interface {
	GetPreferences(ctx context.Context, portfolioID uuid.UUID) (Preferences, error)
	PatchPreferences(ctx context.Context, portfolioID uuid.UUID, patch PreferencesPatch) (Preferences, error)
}

// ProcessFunc evaluates a claimed pending run against the portfolio's
// recorded state and returns the state to store.
type ProcessFunc func(ctx context.Context, run PendingRun, state State) (State, error)

// StateStore persists push state and the pending-run queue.
type StateStore interface {
	// MarkPending records a completed run for the worker, replacing any run
	// still waiting for the same portfolio.
	MarkPending(ctx context.Context, run PendingRun) error
	// ProcessNextPending claims the oldest pending run no other worker holds,
	// calls process, stores the state it returns and clears the marker, all
	// in one transaction. claimed is false when nothing was pending. When
	// process fails the marker is still cleared and the state left as it
	// was, so one bad portfolio cannot wedge the queue; the error is
	// returned for logging.
	ProcessNextPending(ctx context.Context, process ProcessFunc) (claimed bool, err error)
}

// PoolStore implements DeviceStore, PreferenceStore and StateStore on Postgres.
type PoolStore struct {
	pool *pgxpool.Pool
}

// NewPoolStore returns a PoolStore backed by pool.
func NewPoolStore(pool *pgxpool.Pool) *PoolStore {
	return &PoolStore{pool: pool}
}

const deviceColumns = `token, owner_sub, platform, environment, app_version, locale, created_at, last_seen_at`

func scanDevice(row pgx.Row) (Device, error) {
	var d Device
	err := row.Scan(&d.Token, &d.OwnerSub, &d.Platform, &d.Environment, &d.AppVersion, &d.Locale, &d.CreatedAt, &d.LastSeenAt)
	return d, err
}

// UpsertDevice implements DeviceStore.
func (s *PoolStore) UpsertDevice(ctx context.Context, d Device) (Device, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO devices (token, owner_sub, platform, environment, app_version, locale)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (token) DO UPDATE SET
			owner_sub    = EXCLUDED.owner_sub,
			platform     = EXCLUDED.platform,
			environment  = EXCLUDED.environment,
			app_version  = EXCLUDED.app_version,
			locale       = EXCLUDED.locale,
			last_seen_at = now()
		RETURNING `+deviceColumns,
		d.Token, d.OwnerSub, d.Platform, d.Environment, d.AppVersion, d.Locale)
	stored, err := scanDevice(row)
	if err != nil {
		return Device{}, fmt.Errorf("upsert device: %w", err)
	}
	return stored, nil
}

// ListDevices implements DeviceStore.
func (s *PoolStore) ListDevices(ctx context.Context, ownerSub string) ([]Device, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE owner_sub = $1 ORDER BY last_seen_at DESC`, ownerSub)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	devices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		return scanDevice(row)
	})
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	return devices, nil
}

// DeleteDevice implements DeviceStore.
func (s *PoolStore) DeleteDevice(ctx context.Context, ownerSub, token string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM devices WHERE token = $1 AND owner_sub = $2`, token, ownerSub)
	if err != nil {
		return false, fmt.Errorf("delete device: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteToken implements DeviceStore.
func (s *PoolStore) DeleteToken(ctx context.Context, token string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM devices WHERE token = $1`, token); err != nil {
		return fmt.Errorf("delete device token: %w", err)
	}
	return nil
}

// DeleteIdleDevices implements DeviceStore.
func (s *PoolStore) DeleteIdleDevices(ctx context.Context, seenBefore time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM devices WHERE last_seen_at < $1`, seenBefore)
	if err != nil {
		return 0, fmt.Errorf("delete idle devices: %w", err)
	}
	return tag.RowsAffected(), nil
}

// GetPreferences implements PreferenceStore. A portfolio without a row has
// DefaultPreferences.
func (s *PoolStore) GetPreferences(ctx context.Context, portfolioID uuid.UUID) (Preferences, error) {
	var prefs Preferences
	err := s.pool.QueryRow(ctx, `
		SELECT allocation_changed, run_failed, upcoming_trades
		  FROM portfolio_notification_preferences WHERE portfolio_id = $1`, portfolioID).
		Scan(&prefs.AllocationChanged, &prefs.RunFailed, &prefs.UpcomingTrades)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultPreferences, nil
	}
	if err != nil {
		return Preferences{}, fmt.Errorf("get notification preferences: %w", err)
	}
	return prefs, nil
}

// PatchPreferences implements PreferenceStore.
func (s *PoolStore) PatchPreferences(ctx context.Context, portfolioID uuid.UUID, patch PreferencesPatch) (Preferences, error) {
	inserted := patch.Apply(DefaultPreferences)
	var prefs Preferences
	err := s.pool.QueryRow(ctx, `
		INSERT INTO portfolio_notification_preferences
		       (portfolio_id, allocation_changed, run_failed, upcoming_trades)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (portfolio_id) DO UPDATE SET
			allocation_changed = COALESCE($5, portfolio_notification_preferences.allocation_changed),
			run_failed         = COALESCE($6, portfolio_notification_preferences.run_failed),
			upcoming_trades    = COALESCE($7, portfolio_notification_preferences.upcoming_trades),
			updated_at         = now()
		RETURNING allocation_changed, run_failed, upcoming_trades`,
		portfolioID, inserted.AllocationChanged, inserted.RunFailed, inserted.UpcomingTrades,
		patch.AllocationChanged, patch.RunFailed, patch.UpcomingTrades).
		Scan(&prefs.AllocationChanged, &prefs.RunFailed, &prefs.UpcomingTrades)
	if err != nil {
		return Preferences{}, fmt.Errorf("patch notification preferences: %w", err)
	}
	return prefs, nil
}

// MarkPending implements StateStore.
func (s *PoolStore) MarkPending(ctx context.Context, run PendingRun) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO portfolio_push_state (portfolio_id, pending_run_id, pending_success, pending_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (portfolio_id) DO UPDATE SET
			pending_run_id  = EXCLUDED.pending_run_id,
			pending_success = EXCLUDED.pending_success,
			pending_at      = EXCLUDED.pending_at`,
		run.PortfolioID, run.RunID, run.Success)
	if err != nil {
		return fmt.Errorf("mark push pending: %w", err)
	}
	return nil
}

// ProcessNextPending implements StateStore.
func (s *PoolStore) ProcessNextPending(ctx context.Context, process ProcessFunc) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin push claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		run         PendingRun
		state       State
		weightsJSON []byte
	)
	err = tx.QueryRow(ctx, `
		SELECT portfolio_id, pending_run_id, pending_success,
		       last_allocation_id, last_allocation_weights, last_upcoming_trade_date, last_run_succeeded
		  FROM portfolio_push_state
		 WHERE pending_run_id IS NOT NULL
		 ORDER BY pending_at
		 LIMIT 1
		   FOR UPDATE SKIP LOCKED`).
		Scan(&run.PortfolioID, &run.RunID, &run.Success,
			&state.LastAllocationID, &weightsJSON, &state.LastUpcomingTradeDate, &state.LastRunSucceeded)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim push pending: %w", err)
	}
	if len(weightsJSON) > 0 {
		if err := json.Unmarshal(weightsJSON, &state.LastAllocationWeights); err != nil {
			return true, fmt.Errorf("decode last allocation weights: %w", err)
		}
	}

	next, processErr := process(ctx, run, state)
	if processErr != nil {
		next = state
	}

	var nextWeights []byte
	if next.LastAllocationWeights != nil {
		if nextWeights, err = json.Marshal(next.LastAllocationWeights); err != nil {
			return true, fmt.Errorf("encode allocation weights: %w", err)
		}
	}
	_, err = tx.Exec(ctx, `
		UPDATE portfolio_push_state SET
			last_allocation_id       = $2,
			last_allocation_weights  = $3,
			last_upcoming_trade_date = $4,
			last_run_succeeded       = $5,
			pending_run_id           = NULL,
			pending_success          = NULL,
			pending_at               = NULL,
			updated_at               = now()
		 WHERE portfolio_id = $1`,
		run.PortfolioID, next.LastAllocationID, nextWeights, next.LastUpcomingTradeDate, next.LastRunSucceeded)
	if err != nil {
		return true, fmt.Errorf("store push state: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return true, fmt.Errorf("commit push state: %w", err)
	}
	return true, processErr
}
