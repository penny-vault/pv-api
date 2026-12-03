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
	"maps"
	"testing"

	"github.com/penny-vault/pv-api/portfolio"
)

func TestBacktestOmitsEmptyParametersWithoutDefault(t *testing.T) {
	row := toBacktestPortfolioRow(portfolio.Portfolio{
		StrategyDescribeJSON: []byte(`{"parameters":[
			{"name":"trend-filter","type":"bool"},
			{"name":"use-tax","type":"bool"},
			{"name":"cash-ticker","type":"string","default":"BIL"}
		]}`),
		Parameters: map[string]any{"trend-filter": "", "use-tax": false, "cash-ticker": ""},
	})

	want := map[string]any{"use-tax": false, "cash-ticker": ""}
	if !maps.Equal(row.Parameters, want) {
		t.Errorf("parameters = %v; want %v", row.Parameters, want)
	}
}
