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
	"errors"
	"math"
	"strings"
	"time"

	"github.com/penny-vault/pv-api/eod"
	"github.com/penny-vault/pv-api/openapi"
)

// ErrSnapshotNotFound is returned by date-parameterized snapshot readers
// (e.g. HoldingsAsOf) when the requested date falls outside the backtest
// window. snapshot.Opener translates snapshot.ErrNotFound to this sentinel
// so the portfolio layer does not need to import the snapshot package.
var ErrSnapshotNotFound = errors.New("snapshot: not found")

// UnknownSecuritiesError is returned by filtered snapshot reads when the
// securities filter names ids the portfolio never held. Handlers answer it
// with 422. snapshot.Opener translates the snapshot package's equivalent
// error to this type.
type UnknownSecuritiesError struct {
	IDs []string
}

func (e *UnknownSecuritiesError) Error() string {
	return "unknown securities: " + strings.Join(e.IDs, ", ")
}

// AllHoldings is the topN that makes HoldingsImpact name every holding.
const AllHoldings = math.MaxInt

// SnapshotReader is the subset of snapshot.Reader that portfolio handlers
// need. Redeclared here so handler tests can provide a fake without
// linking snapshot's modernc-sqlite dependency.
type SnapshotReader interface {
	Summary(ctx context.Context) (*openapi.PortfolioSummary, error)
	Drawdowns(ctx context.Context, securities []string, measure openapi.DrawdownMeasure) ([]openapi.Drawdown, error)
	Statistics(ctx context.Context) ([]openapi.PortfolioStatistic, error)
	TrailingReturns(ctx context.Context) ([]openapi.TrailingReturnRow, error)
	CurrentHoldings(ctx context.Context) (*openapi.HoldingsResponse, error)
	HoldingsAsOf(ctx context.Context, date time.Time) (*openapi.HoldingsAsOfResponse, error)
	HoldingsHistory(ctx context.Context, from, to *time.Time) (*openapi.HoldingsHistoryResponse, error)
	HoldingsImpact(ctx context.Context, slug string, topN int) (*openapi.HoldingsImpactResponse, error)
	Performance(ctx context.Context, slug string, from, to *time.Time, securities []string) (*openapi.PortfolioPerformance, error)
	Securities(ctx context.Context, slug string) (*openapi.PortfolioSecuritiesResponse, error)
	Transactions(ctx context.Context, filter SnapshotTxFilter) (*openapi.TransactionsResponse, error)
	Metrics(ctx context.Context, windows, metrics []string) (*openapi.PortfolioMetrics, error)
	Prediction(ctx context.Context) (*openapi.PredictionResponse, error)
	// TargetAllocation fills every field except RunId, NextTradeDate and the
	// item names, which come from outside the snapshot.
	TargetAllocation(ctx context.Context) (*openapi.TargetAllocationResponse, error)
	// MonthEndPositions returns the positions of the last day of each month,
	// oldest first; the last entry is the latest day. It is never empty.
	MonthEndPositions(ctx context.Context) ([]DayPositions, error)
	Close() error
}

// SecurityNamer resolves composite FIGIs to security names. FIGIs it does
// not know are absent from the result.
type SecurityNamer interface {
	SecurityNames(ctx context.Context, figis []string) (map[string]string, error)
}

// SecurityPriceReader loads end-of-day prices for many securities at once.
type SecurityPriceReader interface {
	// DailyCloses returns, for each FIGI with rows, every row dated on or
	// after from, oldest first.
	DailyCloses(ctx context.Context, figis []string, from time.Time) (map[string][]eod.DailyClose, error)
}

// SnapshotTxFilter mirrors snapshot.TransactionFilter for the portfolio
// layer (avoids importing snapshot from portfolio).
type SnapshotTxFilter struct {
	From  *time.Time
	To    *time.Time
	Types []string
}

// SnapshotOpener opens a SnapshotReader for a given snapshot file path.
// Production wires snapshot.Opener; tests wire a fake.
type SnapshotOpener interface {
	Open(path string) (SnapshotReader, error)
}
