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

package api

import "github.com/penny-vault/pv-api/openapi"

// Indicator is one economic indicator the API serves.
type Indicator struct {
	// Series is the FRED series id.
	Series             string
	Name               string
	Units              string
	Frequency          openapi.IndicatorFrequency
	SeasonallyAdjusted bool
	// PriceIndex reports whether the response carries the 12-month and 3-year
	// changes. They compare calendar months, so a price index must be monthly
	// or quarterly. Never set it for a rate or percentage.
	PriceIndex bool
}

const cpiUnits = "Index 1982-1984=100"

// Indicators are the indicators served, in display order. A series that is in
// pv-data but not here is not served: some FRED series belong to companies
// whose terms may not allow redistribution, so check the source before adding
// one.
//
// The reader rounds values to six significant digits (see
// marketIndicatorSQL). Fix that before adding a series whose values need more,
// such as GDP.
var Indicators = []Indicator{
	{Series: "CPIAUCSL", Name: "All items, seasonally adjusted", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, SeasonallyAdjusted: true, PriceIndex: true},
	{Series: "CPIAUCNS", Name: "All items", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CPIUFDNS", Name: "Food", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CUUR0000SAF11", Name: "Food at home", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CUUR0000SEFV", Name: "Food away from home", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CUUR0000SAH2", Name: "Fuels and utilities", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CPITRNNS", Name: "Transportation", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CPIMEDNS", Name: "Medical care", Units: cpiUnits, Frequency: openapi.IndicatorMonthly, PriceIndex: true},
	{Series: "CPIRECNS", Name: "Recreation", Units: "Index Dec 1997=100", Frequency: openapi.IndicatorMonthly, PriceIndex: true},
}
