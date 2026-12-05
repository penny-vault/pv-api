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

package snapshot

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// BuildTestSnapshot creates a pvbt-shaped SQLite file at path with known
// values. Exported (non-_test) so backtest/ tests can use it as the
// fakestrat FAKESTRAT_FIXTURE source.
//
// The fixture represents a 5-day backtest with known equity curve,
// three batches (rebalance points), one BUY and one DIVIDEND transaction,
// per-batch annotations, and a schema-7 next-trade prediction. Note: the batches table and batch_id columns
// on transactions/annotations anticipate in-flight pvbt schema additions
// — pvapi development is coordinated with that work.
func BuildTestSnapshot(path string) error {
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return fmt.Errorf("build fixture open: %w", err)
	}
	defer func() { _ = db.Close() }()

	stmts := []string{
		`CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE perf_data (date TEXT NOT NULL, metric TEXT NOT NULL, value REAL NOT NULL)`,
		`CREATE TABLE batches (batch_id INTEGER PRIMARY KEY, timestamp INTEGER NOT NULL)`,
		`CREATE TABLE transactions (batch_id INTEGER REFERENCES batches(batch_id), date TEXT, type TEXT, ticker TEXT, figi TEXT, quantity REAL, price REAL, amount REAL, qualified INTEGER, justification TEXT)`,
		`CREATE TABLE holdings (asset_ticker TEXT, asset_figi TEXT, quantity REAL, avg_cost REAL, market_value REAL)`,
		`CREATE TABLE tax_lots (asset_ticker TEXT, asset_figi TEXT, date TEXT, quantity REAL, price REAL, id TEXT DEFAULT '')`,
		`CREATE TABLE metrics (date TEXT, name TEXT, window TEXT, value REAL)`,
		`CREATE TABLE annotations (batch_id INTEGER REFERENCES batches(batch_id), timestamp INTEGER, key TEXT, value TEXT)`,
		`CREATE TABLE positions_daily (
    date         TEXT NOT NULL,
    ticker       TEXT NOT NULL,
    figi         TEXT NOT NULL,
    market_value REAL NOT NULL,
    quantity     REAL NOT NULL,
    PRIMARY KEY (date, ticker, figi)
 )`,
		`CREATE INDEX idx_positions_daily_ticker ON positions_daily(ticker, date)`,
		`CREATE TABLE prediction (date TEXT NOT NULL)`,
		`CREATE TABLE predicted_transactions (date TEXT NOT NULL, type TEXT NOT NULL, ticker TEXT, figi TEXT, quantity REAL, price REAL, amount REAL, justification TEXT)`,
		`CREATE TABLE predicted_holdings (asset_ticker TEXT NOT NULL, asset_figi TEXT NOT NULL, quantity REAL NOT NULL, market_value REAL NOT NULL)`,
		`CREATE TABLE predicted_annotations (key TEXT NOT NULL, value TEXT NOT NULL)`,

		`INSERT INTO metadata VALUES ('schema_version', '7')`,
		// pvbt writes run.start/run.end as RFC3339 timestamps (legacy
		// snapshots used bare-date start_date/end_date keys, covered by a
		// dedicated test).
		`INSERT INTO metadata VALUES ('run.start', '2024-01-02T00:00:00-05:00')`,
		`INSERT INTO metadata VALUES ('run.end', '2024-01-08T23:59:59-05:00')`,
		`INSERT INTO metadata VALUES ('benchmark', 'SPY')`,
		`INSERT INTO metadata VALUES ('perf_data_frequency', 'daily')`,

		`INSERT INTO perf_data VALUES ('2024-01-02', 'portfolio_value', 100000)`,
		`INSERT INTO perf_data VALUES ('2024-01-03', 'portfolio_value', 101000)`,
		`INSERT INTO perf_data VALUES ('2024-01-04', 'portfolio_value', 94940)`,
		`INSERT INTO perf_data VALUES ('2024-01-05', 'portfolio_value', 102000)`,
		`INSERT INTO perf_data VALUES ('2024-01-08', 'portfolio_value', 103000)`,
		`INSERT INTO perf_data VALUES ('2024-01-02', 'benchmark_value', 100000)`,
		`INSERT INTO perf_data VALUES ('2024-01-03', 'benchmark_value', 100500)`,
		`INSERT INTO perf_data VALUES ('2024-01-04', 'benchmark_value', 100800)`,
		`INSERT INTO perf_data VALUES ('2024-01-05', 'benchmark_value', 101500)`,
		`INSERT INTO perf_data VALUES ('2024-01-08', 'benchmark_value', 102000)`,

		`INSERT INTO positions_daily VALUES ('2024-01-02','VTI','BBG000BDTBL9',10000,100)`,
		`INSERT INTO positions_daily VALUES ('2024-01-02','$CASH','',90000,90000)`,
		`INSERT INTO positions_daily VALUES ('2024-01-03','VTI','BBG000BDTBL9',10100,100)`,
		`INSERT INTO positions_daily VALUES ('2024-01-03','$CASH','',90900,90900)`,
		`INSERT INTO positions_daily VALUES ('2024-01-04','VTI','BBG000BDTBL9',4040,100)`,
		`INSERT INTO positions_daily VALUES ('2024-01-04','$CASH','',90900,90900)`,
		`INSERT INTO positions_daily VALUES ('2024-01-05','VTI','BBG000BDTBL9',10200,100)`,
		`INSERT INTO positions_daily VALUES ('2024-01-05','$CASH','',91800,91800)`,
		`INSERT INTO positions_daily VALUES ('2024-01-08','VTI','BBG000BDTBL9',10300,100)`,
		`INSERT INTO positions_daily VALUES ('2024-01-08','$CASH','',92700,92700)`,

		`INSERT INTO batches VALUES (1, 1704205800000000000)`, // 2024-01-02T14:30:00Z — buy (included)
		`INSERT INTO batches VALUES (2, 1704465000000000000)`, // 2024-01-05T14:30:00Z — dividend only (excluded)
		`INSERT INTO batches VALUES (3, 1704724200000000000)`, // 2024-01-08T14:30:00Z — no transactions (excluded, simulates monthly no-op like ncave)
		`INSERT INTO batches VALUES (4, 1704983400000000000)`, // 2024-01-11T14:30:00Z — rebalance sell+buy (included)

		// amount is the signed cash impact, as pvbt writes it: buys are negative.
		`INSERT INTO transactions VALUES (1, '2024-01-02', 'buy', 'VTI', 'BBG000BDTBL9', 100, 100, -10000, 0, 'initial buy')`,
		`INSERT INTO transactions VALUES (2, '2024-01-05', 'dividend', 'VTI', 'BBG000BDTBL9', 0, 0, 25.50, 1, 'qualified div')`,
		`INSERT INTO transactions VALUES (4, '2024-01-11', 'sell', 'VTI', 'BBG000BDTBL9', 100, 110, 11000, 0, 'annual rebalance')`,
		`INSERT INTO transactions VALUES (4, '2024-01-11', 'buy', 'QQQ', '', 90, 110, -9900, 0, 'annual rebalance')`,

		`INSERT INTO annotations VALUES (1, 1704205800, 'reason', 'initial allocation')`,
		`INSERT INTO annotations VALUES (2, 1704464200, 'reason', 'dividend payment')`,
		`INSERT INTO annotations VALUES (3, 1704722600, 'reason', 'final state')`,

		`INSERT INTO holdings VALUES ('VTI', 'BBG000BDTBL9', 100, 100, 10300)`,
		`INSERT INTO holdings VALUES ('$CASH', '', 1, 93000, 93000)`,

		// Next-trade prediction (schema 7). Prices are the 2024-01-08 close
		// forward-filled to the predicted date. No $CASH row in
		// predicted_holdings; cash is the remainder.
		`INSERT INTO prediction VALUES ('2024-01-11')`,
		`INSERT INTO predicted_transactions VALUES ('2024-01-11', 'sell', 'VTI', 'BBG000BDTBL9', 100, 103, 10300, 'annual rebalance')`,
		`INSERT INTO predicted_transactions VALUES ('2024-01-11', 'buy', 'QQQ', 'BBG000BDTF76', 30, 400, 12000, NULL)`,
		`INSERT INTO predicted_holdings VALUES ('QQQ', 'BBG000BDTF76', 30, 12000)`,
		`INSERT INTO predicted_holdings VALUES ('SHV', 'BBG000QSTS64', 40, 4000)`,
		`INSERT INTO predicted_annotations VALUES ('reason', 'annual rebalance')`,
		`INSERT INTO predicted_annotations VALUES ('confidence', 'high')`,

		`INSERT INTO metrics VALUES ('2024-01-08', 'sharpe_ratio', 'full', 1.23)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'sortino_ratio', 'full', 1.80)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'beta', 'full', 0.95)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'alpha', 'full', 0.02)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'std_dev', 'full', 0.11)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'ulcer_index', 'full', 0.50)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'tax_cost_ratio', 'full', 0.01)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'max_drawdown', 'full', -0.00495)`,

		// pvbt PascalCase metrics — used by the Metrics() method tests
		`INSERT INTO metrics VALUES ('2024-01-08', 'Sharpe', 'since_inception', 1.55)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'Sharpe', '1yr', 1.20)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'Sortino', 'since_inception', 1.82)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'UpsideCaptureRatio', 'since_inception', 1.05)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'DownsideCaptureRatio', 'since_inception', 0.82)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'Beta', 'since_inception', 0.90)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'Beta', '1yr', 0.88)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'WinRate', 'since_inception', 0.62)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'TaxCostRatio', 'since_inception', 0.015)`,
		// pvbt writes NaN metrics as NULL (e.g. ProfitFactor with no closed
		// trades). The older non-NULL row must not leak through as current.
		`INSERT INTO metrics VALUES ('2024-01-05', 'ProfitFactor', 'since_inception', 2.5)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'ProfitFactor', 'since_inception', NULL)`,
		`INSERT INTO metrics VALUES ('2024-01-05', 'ProfitFactor', '1yr', 2.5)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'ProfitFactor', '1yr', NULL)`,

		// pvbt return metrics — every trailing-returns cell is sourced from
		// these rows. The fixture is 5 trading days, so only ytd /
		// since_inception have rows; multi-year windows are absent and
		// surface as null on the API. Portfolio uses TWRR / CAGR; benchmark
		// uses BenchmarkTWRR / BenchmarkCAGR; after-tax variants use the
		// AfterTax / BenchmarkAfterTax names.
		`INSERT INTO metrics VALUES ('2024-01-08', 'TWRR', 'since_inception', 0.03)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'TWRR', 'ytd', 0.03)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'CAGR', 'since_inception', 6.7)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkTWRR', 'since_inception', 0.02)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkTWRR', 'ytd', 0.02)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkCAGR', 'since_inception', 4.5)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'AfterTaxTWRR', 'since_inception', 0.027)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'AfterTaxTWRR', 'ytd', 0.027)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'AfterTaxCAGR', 'since_inception', 5.9)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkAfterTaxTWRR', 'since_inception', 0.017)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkAfterTaxTWRR', 'ytd', 0.017)`,
		`INSERT INTO metrics VALUES ('2024-01-08', 'BenchmarkAfterTaxCAGR', 'since_inception', 3.8)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("build fixture: %w (SQL: %s)", err, stmt)
		}
	}
	return nil
}
