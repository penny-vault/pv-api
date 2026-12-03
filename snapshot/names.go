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

// pvbt PascalCase metric names as written to the snapshot's metrics table.
const (
	metricTWRR          = "TWRR"
	metricBenchmarkTWRR = "BenchmarkTWRR"
	metricCAGR          = "CAGR"
	metricSharpe        = "Sharpe"
	metricSortino       = "Sortino"
	metricBeta          = "Beta"
	metricAlpha         = "Alpha"
	metricStdDev        = "StdDev"
	metricMaxDrawdown   = "MaxDrawdown"
	metricUlcerIndex    = "UlcerIndex"
	metricTaxCostRatio  = "TaxCostRatio"
)

// pvbt metric windows as written to the snapshot's metrics table.
const (
	windowSinceInception = "since_inception"
	windowOneYear        = "1yr"
	windowYTD            = "ytd"
)

// Metric categories used to group metrics in the /metrics response.
const (
	categorySummary    = "summary"
	categoryRisk       = "risk"
	categoryTrade      = "trade"
	categoryWithdrawal = "withdrawal"
	categoryTax        = "tax"
	categoryAdvanced   = "advanced"
)

// Canonical period identifiers and labels shared by holdings-impact and
// securities.
const (
	periodInception = "inception"
	period5Y        = "5y"
	period3Y        = "3y"
	period1Y        = "1y"
	periodYTD       = "ytd"

	labelInception = "Since inception"
	label5Y        = "Last 5 years"
	label3Y        = "Last 3 years"
	label1Y        = "Last 1 year"
	labelYTD       = "Year to date"
)

// Transaction types recorded in the snapshot's transactions table.
const (
	txWithdrawal = "withdrawal"
)
