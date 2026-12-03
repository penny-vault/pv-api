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

package strategy_test

import (
	"encoding/json"

	"github.com/bytedance/sonic"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/strategy"
)

var _ = Describe("Describe JSON", func() {
	// apiResponse parses pvbt describe output and returns what the API serves.
	apiResponse := func(describeJSON string) string {
		var parsed strategy.Describe
		Expect(json.Unmarshal([]byte(describeJSON), &parsed)).To(Succeed())
		body, err := sonic.Marshal(parsed)
		Expect(err).NotTo(HaveOccurred())
		return string(body)
	}

	It("keeps parameter choices and limits, including a limit of 0", func() {
		Expect(apiResponse(`{
			"shortcode": "x", "name": "X", "schedule": "@monthend", "benchmark": "SPY",
			"parameters": [
				{"name": "factors", "type": "[]string", "choices": ["Value", "Momentum"]},
				{"name": "floor", "type": "int", "min": 0},
				{"name": "ceiling", "type": "float64", "max": 0}
			]
		}`)).To(MatchJSON(`{
			"shortcode": "x", "name": "X", "description": "", "schedule": "@monthend", "benchmark": "SPY",
			"parameters": [
				{"name": "factors", "type": "[]string", "choices": ["Value", "Momentum"]},
				{"name": "floor", "type": "int", "min": 0},
				{"name": "ceiling", "type": "float64", "max": 0}
			],
			"presets": null
		}`))
	})

	It("serves pvbt suggestions as presets sorted by name", func() {
		Expect(apiResponse(`{
			"shortcode": "bnh", "name": "Buy and Hold", "schedule": "@monthend", "benchmark": "SPY",
			"parameters": [{"name": "holdings", "type": "string", "default": "SPY:1.0"}],
			"suggestions": {
				"ThreeFund": {"holdings": "VTI:0.6,VXUS:0.3,BND:0.1"},
				"SP500": {"holdings": "SPY:1.0"},
				"SixtyForty": {"holdings": "SPY:0.6,IEF:0.4"}
			}
		}`)).To(MatchJSON(`{
			"shortcode": "bnh", "name": "Buy and Hold", "description": "", "schedule": "@monthend", "benchmark": "SPY",
			"parameters": [{"name": "holdings", "type": "string", "default": "SPY:1.0"}],
			"presets": [
				{"name": "SP500", "parameters": {"holdings": "SPY:1.0"}},
				{"name": "SixtyForty", "parameters": {"holdings": "SPY:0.6,IEF:0.4"}},
				{"name": "ThreeFund", "parameters": {"holdings": "VTI:0.6,VXUS:0.3,BND:0.1"}}
			]
		}`))
	})
})
