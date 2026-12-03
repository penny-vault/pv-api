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

package portfolio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
)

// ErrNotFound is returned when a portfolio lookup does not match any row
// owned by the calling user.
var ErrNotFound = errors.New("portfolio not found")

// ErrDuplicateSlug is returned on (owner_sub, slug) unique-constraint hits.
var ErrDuplicateSlug = errors.New("duplicate portfolio slug")

const portfolioColumns = `
	id, owner_sub, slug, name, strategy_code, strategy_ver, strategy_clone_url,
	strategy_describe_json, parameters,
	preset_name, benchmark, start_date, end_date, status, last_run_at,
	last_error, snapshot_path,
	current_value, ytd_return, max_drawdown, sharpe, cagr_since_inception, inception_date,
	created_at, updated_at, run_retention, initial_cash
`

// List returns every portfolio owned by ownerSub, sorted newest-first.
func List(ctx context.Context, pool *pgxpool.Pool, ownerSub string) ([]Portfolio, error) {
	rows, err := pool.Query(ctx,
		`SELECT `+portfolioColumns+` FROM portfolios WHERE owner_sub = $1 ORDER BY created_at DESC`,
		ownerSub,
	)
	if err != nil {
		return nil, fmt.Errorf("querying portfolios: %w", err)
	}
	defer rows.Close()

	var out []Portfolio
	for rows.Next() {
		p, scanErr := scan(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListByStrategyCode returns every portfolio (across all owners) whose
// strategy_code equals shortCode. Used by the auto-upgrader after a new
// strategy version installs to find candidates for upgrade.
func ListByStrategyCode(ctx context.Context, pool *pgxpool.Pool, shortCode string) ([]Portfolio, error) {
	rows, err := pool.Query(ctx,
		`SELECT `+portfolioColumns+` FROM portfolios WHERE strategy_code = $1`,
		shortCode,
	)
	if err != nil {
		return nil, fmt.Errorf("querying portfolios by strategy_code: %w", err)
	}
	defer rows.Close()

	var out []Portfolio
	for rows.Next() {
		p, scanErr := scan(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Get returns one portfolio by (ownerSub, slug). ErrNotFound if no row.
func Get(ctx context.Context, pool *pgxpool.Pool, ownerSub, slug string) (Portfolio, error) {
	row := pool.QueryRow(ctx,
		`SELECT `+portfolioColumns+` FROM portfolios WHERE owner_sub = $1 AND slug = $2`,
		ownerSub, slug,
	)
	p, err := scan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Portfolio{}, ErrNotFound
	}
	return p, err
}

// Insert writes a new portfolio row. The caller must have populated every
// field on p (slug, strategy_ver, parameters, benchmark, status,
// etc.) before calling. Returns ErrDuplicateSlug on a
// (owner_sub, slug) UNIQUE violation.
func Insert(ctx context.Context, pool *pgxpool.Pool, p Portfolio) error {
	paramsJSON, err := json.Marshal(p.Parameters)
	if err != nil {
		return fmt.Errorf("marshaling parameters: %w", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO portfolios (
			owner_sub, slug, name, strategy_code, strategy_ver,
			strategy_clone_url, strategy_describe_json, parameters,
			preset_name, benchmark, start_date, end_date, status, run_retention,
			initial_cash
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, p.OwnerSub, p.Slug, p.Name, p.StrategyCode, p.StrategyVer,
		p.StrategyCloneURL, p.StrategyDescribeJSON, paramsJSON,
		p.PresetName, p.Benchmark, p.StartDate, p.EndDate,
		string(p.Status), p.RunRetention, p.InitialCash)
	if err != nil {
		if uniqueViolation(err) {
			return ErrDuplicateSlug
		}
		return fmt.Errorf("inserting portfolio: %w", err)
	}
	return nil
}

// UpdateName updates a portfolio's display name. Returns ErrNotFound if
// the (ownerSub, slug) pair does not match any row.
func UpdateName(ctx context.Context, pool *pgxpool.Pool, ownerSub, slug, name string) error {
	tag, err := pool.Exec(ctx, `
		UPDATE portfolios
		   SET name = $3, updated_at = NOW()
		 WHERE owner_sub = $1 AND slug = $2
	`, ownerSub, slug, name)
	if err != nil {
		return fmt.Errorf("updating portfolio name: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateDates updates a portfolio's start_date and/or end_date.
// Only non-nil values overwrite existing ones. Returns ErrNotFound if no row matched.
// The caller must ensure end is not before start; no validation is performed here.
func UpdateDates(ctx context.Context, pool *pgxpool.Pool, ownerSub, slug string, startDate, endDate *time.Time) error {
	tag, err := pool.Exec(ctx, `
		UPDATE portfolios
		   SET start_date = COALESCE($3, start_date),
		       end_date   = COALESCE($4, end_date),
		       updated_at = NOW()
		 WHERE owner_sub = $1 AND slug = $2
	`, ownerSub, slug, startDate, endDate)
	if err != nil {
		return fmt.Errorf("updating portfolio dates: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateRunRetention updates a portfolio's run_retention. Returns ErrNotFound
// if the (ownerSub, slug) pair does not match any row.
func UpdateRunRetention(ctx context.Context, pool *pgxpool.Pool, ownerSub, slug string, value int) error {
	tag, err := pool.Exec(ctx, `
		UPDATE portfolios
		   SET run_retention = $3, updated_at = NOW()
		 WHERE owner_sub = $1 AND slug = $2
	`, ownerSub, slug, value)
	if err != nil {
		return fmt.Errorf("updating run_retention: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes a portfolio by (ownerSub, slug). Returns ErrNotFound if
// no row was deleted.
func Delete(ctx context.Context, pool *pgxpool.Pool, ownerSub, slug string) error {
	tag, err := pool.Exec(ctx,
		`DELETE FROM portfolios WHERE owner_sub = $1 AND slug = $2`,
		ownerSub, slug,
	)
	if err != nil {
		return fmt.Errorf("deleting portfolio: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetByID fetches a portfolio by id without owner scoping. Used by
// backtest orchestration (internal call path, not user-facing).
func GetByID(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (Portfolio, error) {
	row := pool.QueryRow(ctx,
		`SELECT `+portfolioColumns+` FROM portfolios WHERE id=$1`, id)
	p, err := scan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Portfolio{}, ErrNotFound
	}
	return p, err
}

// SetRunning marks the portfolio as running.
func SetRunning(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) error {
	_, err := pool.Exec(ctx,
		`UPDATE portfolios SET status='running', updated_at=NOW() WHERE id=$1`, id)
	return err
}

// SetReady marks the portfolio as ready and writes all KPI columns.
// inceptionDate is written only if the row has no existing inception_date.
// Nil scalar metric pointers are written as SQL NULL.
func SetReady(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, snapshotPath string,
	currentValue float64, ytdReturn, maxDrawdown, sharpe, cagr *float64, inceptionDate time.Time) error {
	const q = `
		UPDATE portfolios SET
			status='ready',
			last_run_at=NOW(),
			last_error=NULL,
			snapshot_path=$2,
			current_value=$3,
			ytd_return=$4,
			max_drawdown=$5,
			sharpe=$6,
			cagr_since_inception=$7,
			inception_date=COALESCE(inception_date, $8),
			updated_at=NOW()
		  WHERE id=$1`
	_, err := pool.Exec(ctx, q, id, snapshotPath, currentValue, ytdReturn, maxDrawdown, sharpe, cagr, inceptionDate)
	return err
}

// SetFailed marks the portfolio as failed and records the error message.
func SetFailed(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, errMsg string) error {
	_, err := pool.Exec(ctx,
		`UPDATE portfolios SET status='failed', last_error=$2, updated_at=NOW() WHERE id=$1`,
		id, errMsg)
	return err
}

// MarkRunningTx atomically marks both the portfolio and its run as running
// inside a single Postgres transaction.
func MarkRunningTx(ctx context.Context, pool *pgxpool.Pool, portfolioID, runID uuid.UUID) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			log.Warn().Err(rerr).Msg("portfolio: tx rollback failed")
		}
	}()
	if _, err := tx.Exec(ctx,
		`UPDATE portfolios SET status='running', updated_at=NOW() WHERE id=$1`, portfolioID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE backtest_runs SET status='running', started_at=NOW() WHERE id=$1`, runID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MarkReadyTx atomically marks the portfolio as ready and the run as success,
// writing all KPI columns in the same transaction. Nil scalar metric
// pointers are written as SQL NULL.
func MarkReadyTx(ctx context.Context, pool *pgxpool.Pool, portfolioID, runID uuid.UUID,
	snapshotPath string, currentValue float64, ytdReturn, maxDrawdown, sharpe, cagr *float64,
	inceptionDate time.Time, durationMs int32) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			log.Warn().Err(rerr).Msg("portfolio: tx rollback failed")
		}
	}()
	const portfolioQ = `
		UPDATE portfolios SET
			status='ready',
			last_run_at=NOW(),
			last_error=NULL,
			snapshot_path=$2,
			current_value=$3,
			ytd_return=$4,
			max_drawdown=$5,
			sharpe=$6,
			cagr_since_inception=$7,
			inception_date=COALESCE(inception_date, $8),
			updated_at=NOW()
		  WHERE id=$1`
	if _, err := tx.Exec(ctx, portfolioQ,
		portfolioID, snapshotPath, currentValue, ytdReturn, maxDrawdown, sharpe, cagr, inceptionDate); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE backtest_runs SET status='success', finished_at=NOW(),
		                          snapshot_path=$2, duration_ms=$3
		  WHERE id=$1`, runID, snapshotPath, durationMs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MarkFailedTx atomically marks the portfolio as failed and the run as failed
// in a single Postgres transaction.
func MarkFailedTx(ctx context.Context, pool *pgxpool.Pool, portfolioID, runID uuid.UUID,
	errMsg string, durationMs int32) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			log.Warn().Err(rerr).Msg("portfolio: tx rollback failed")
		}
	}()
	if _, err := tx.Exec(ctx,
		`UPDATE portfolios SET status='failed', last_error=$2, updated_at=NOW() WHERE id=$1`,
		portfolioID, errMsg); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE backtest_runs SET status='failed', finished_at=NOW(), error=$2, duration_ms=$3
		  WHERE id=$1`, runID, errMsg, durationMs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AllPortfolioIDs returns the set of portfolio UUIDs currently in the
// portfolios table. Used by the orphan snapshot sweep to identify per-
// portfolio dirs whose UUID no row claims.
func AllPortfolioIDs(ctx context.Context, pool *pgxpool.Pool) (map[uuid.UUID]struct{}, error) {
	rows, err := pool.Query(ctx, `SELECT id FROM portfolios`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uuid.UUID]struct{})
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}

// AllRunIDs returns the set of backtest_runs UUIDs currently in the
// backtest_runs table. Used by the orphan snapshot sweep to identify
// snapshot files whose run row has been pruned.
func AllRunIDs(ctx context.Context, pool *pgxpool.Pool) (map[uuid.UUID]struct{}, error) {
	rows, err := pool.Query(ctx, `SELECT id FROM backtest_runs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uuid.UUID]struct{})
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}

// MarkAllRunningAsFailed flips every portfolio whose status is 'running' to
// 'failed' and every backtest_runs row in 'queued' or 'running' to 'failed'
// with the supplied reason. Called at startup to clear any state that was
// left mid-run when the server was previously killed: orphaned in-flight run
// rows would otherwise be returned forever by pickInflight, and orphaned
// 'running' portfolios would never transition. Returns (portfolios updated,
// runs updated).
func MarkAllRunningAsFailed(ctx context.Context, pool *pgxpool.Pool, reason string) (int, int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			log.Warn().Err(rerr).Msg("portfolio: tx rollback failed")
		}
	}()
	pTag, err := tx.Exec(ctx,
		`UPDATE portfolios SET status='failed', last_error=$1, updated_at=NOW()
		  WHERE status='running'`, reason)
	if err != nil {
		return 0, 0, err
	}
	rTag, err := tx.Exec(ctx,
		`UPDATE backtest_runs SET status='failed', finished_at=NOW(), error=$1
		  WHERE status IN ('queued', 'running')`, reason)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return int(pTag.RowsAffected()), int(rTag.RowsAffected()), nil
}

// PruneRuns deletes backtest_runs rows older than the most recent run_retention
// runs for the given portfolio. Returns the snapshot file paths of deleted
// rows so the caller can remove them from disk.
func PruneRuns(ctx context.Context, pool *pgxpool.Pool, portfolioID uuid.UUID) ([]string, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var retention int
	if err := tx.QueryRow(ctx,
		`SELECT run_retention FROM portfolios WHERE id=$1`, portfolioID,
	).Scan(&retention); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("loading run_retention: %w", err)
	}

	deleteRows, err := tx.Query(ctx, `
		WITH ranked AS (
			SELECT id, snapshot_path,
			       ROW_NUMBER() OVER (ORDER BY id DESC) AS rn
			FROM backtest_runs
			WHERE portfolio_id = $1
		)
		DELETE FROM backtest_runs
		 WHERE id IN (SELECT id FROM ranked WHERE rn > $2)
		RETURNING COALESCE(snapshot_path, '')
	`, portfolioID, retention)
	if err != nil {
		return nil, fmt.Errorf("pruning backtest_runs: %w", err)
	}
	defer deleteRows.Close()

	var deleted []string
	for deleteRows.Next() {
		var p string
		if err := deleteRows.Scan(&p); err != nil {
			return nil, err
		}
		if p != "" {
			deleted = append(deleted, p)
		}
	}
	if err := deleteRows.Err(); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return deleted, nil
}

// ApplyUpgrade atomically replaces strategy_ver, strategy_describe_json,
// parameters and preset_name on the portfolio, and sets status='pending' and
// last_error=NULL. The caller is responsible for enqueuing a backtest run via
// Dispatcher.Submit after this returns.
//
// Returns ErrNotFound when the portfolio does not exist.
func ApplyUpgrade(ctx context.Context, pool *pgxpool.Pool, portfolioID uuid.UUID,
	newVer string, newDescribe json.RawMessage, newParams json.RawMessage,
	newPresetName *string,
) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE portfolios SET
			strategy_ver = $2,
			strategy_describe_json = $3,
			parameters = $4,
			preset_name = $5,
			status = 'pending',
			last_error = NULL,
			updated_at = NOW()
		WHERE id = $1
	`, portfolioID, newVer, newDescribe, newParams, newPresetName)
	if err != nil {
		return fmt.Errorf("updating portfolio: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// ClaimDue returns up to batchSize open-ended (end_date IS NULL) portfolio IDs
// that have not yet had a *scheduled* run for the current ET calendar day and
// have no in-flight run. The scheduler owns *when* this is called (8 PM ET on
// trading days, via tradecron), so there is no wall-clock gate here.
//
// The "already ran today" guard counts only scheduled runs: a manual "Run now"
// must not satisfy the daily run, or it would suppress both the scheduled run
// and its alert email. The NOT EXISTS on queued/running runs skips portfolios
// with an in-flight backtest so repeated claims within one dispatch pass do not
// double-submit.
func ClaimDue(ctx context.Context, pool *pgxpool.Pool, batchSize int) ([]uuid.UUID, error) {
	rows, err := pool.Query(ctx, `
		SELECT id
		  FROM portfolios p
		 WHERE p.end_date IS NULL
		   AND p.status IN ('ready', 'failed')
		   AND NOT EXISTS (
		         SELECT 1 FROM backtest_runs r
		          WHERE r.portfolio_id = p.id
		            AND r.triggered_by = 'scheduled'
		            AND (r.started_at AT TIME ZONE 'America/New_York')::date
		                = (now() AT TIME ZONE 'America/New_York')::date
		       )
		   AND NOT EXISTS (
		         SELECT 1 FROM backtest_runs r
		          WHERE r.portfolio_id = p.id
		            AND r.status IN ('queued', 'running')
		       )
		 ORDER BY p.last_run_at NULLS FIRST
		 LIMIT $1
	`, batchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scan(r scanner) (Portfolio, error) {
	var (
		p          Portfolio
		statusStr  string
		paramsJSON []byte
	)
	err := r.Scan(
		&p.ID, &p.OwnerSub, &p.Slug, &p.Name, &p.StrategyCode, &p.StrategyVer,
		&p.StrategyCloneURL, &p.StrategyDescribeJSON, &paramsJSON,
		&p.PresetName, &p.Benchmark, &p.StartDate, &p.EndDate,
		&statusStr, &p.LastRunAt, &p.LastError, &p.SnapshotPath,
		&p.CurrentValue, &p.YtdReturn, &p.MaxDrawdown, &p.Sharpe,
		&p.CagrSinceInception, &p.InceptionDate,
		&p.CreatedAt, &p.UpdatedAt, &p.RunRetention, &p.InitialCash,
	)
	if err != nil {
		return Portfolio{}, err
	}
	p.Status = Status(statusStr)
	if len(paramsJSON) > 0 {
		if err := json.Unmarshal(paramsJSON, &p.Parameters); err != nil {
			return Portfolio{}, fmt.Errorf("unmarshaling parameters: %w", err)
		}
	}
	return p, nil
}

// uniqueViolation reports whether err carries Postgres 23505 (unique_violation).
// pgx v5 wraps database errors; the most reliable cross-version check is
// inspecting the formatted message for "SQLSTATE 23505".
func uniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "SQLSTATE 23505")
}
