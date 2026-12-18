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

// Market group ids; a member's Opens names one of them.
const (
	AssetClassesGroup       = "asset-classes"
	USSectorsGroup          = "us-sectors"
	DevelopedCountriesGroup = "developed-countries"
	EmergingCountriesGroup  = "emerging-countries"
	USBondsGroup            = "us-bonds"
	CommoditiesGroup        = "commodities"
	RealEstateGroup         = "real-estate"
)

// MarketMember is one row of a market group: an asset class or one of its
// parts, represented by a single long-lived ETF.
type MarketMember struct {
	ID            string
	Name          string
	Ticker        string
	CompositeFigi string
	// Opens is the id of the group this member opens, or "" for none.
	Opens string
}

// MarketGroup is one table on the Markets page.
type MarketGroup struct {
	ID      string
	Name    string
	Members []MarketMember
	// Treasury10Year reports whether the group carries the 10-year Treasury
	// yield for the page's summary sentence.
	Treasury10Year bool
}

// MarketGroups are the Markets page's groups in display order. FIGIs are
// fixed rather than looked up by ticker because a ticker can be reused by a
// different security; each was checked against pv-data's assets view.
var MarketGroups = []MarketGroup{
	{
		ID:             AssetClassesGroup,
		Name:           "Asset classes",
		Treasury10Year: true,
		Members: []MarketMember{
			{ID: "us-stocks", Name: "U.S. stocks", Ticker: "VTI", CompositeFigi: "BBG000HR9779", Opens: USSectorsGroup},
			{ID: "developed-markets", Name: "Developed markets", Ticker: "EFA", CompositeFigi: "BBG000D2KQ55", Opens: DevelopedCountriesGroup},
			{ID: "emerging-markets", Name: "Emerging markets", Ticker: "EEM", CompositeFigi: "BBG000M0P5L2", Opens: EmergingCountriesGroup},
			{ID: "us-bonds", Name: "U.S. bonds", Ticker: "AGG", CompositeFigi: "BBG000Q123R0", Opens: USBondsGroup},
			{ID: "real-estate", Name: "Real estate", Ticker: "VNQ", CompositeFigi: "BBG000Q89NG6", Opens: RealEstateGroup},
			{ID: "commodities", Name: "Commodities", Ticker: "DBC", CompositeFigi: "BBG000GPM6Y1", Opens: CommoditiesGroup},
			{ID: "cash", Name: "Cash", Ticker: "BIL", CompositeFigi: "BBG000RFQSH8"},
		},
	},
	{
		ID:   USSectorsGroup,
		Name: "U.S. sectors",
		Members: []MarketMember{
			{ID: "communication-services", Name: "Communication Services", Ticker: "XLC", CompositeFigi: "BBG00L5F9F38"},
			{ID: "consumer-discretionary", Name: "Consumer Discretionary", Ticker: "XLY", CompositeFigi: "BBG000BJ1MF9"},
			{ID: "consumer-staples", Name: "Consumer Staples", Ticker: "XLP", CompositeFigi: "BBG000BJ10N8"},
			{ID: "energy", Name: "Energy", Ticker: "XLE", CompositeFigi: "BBG000BJ20S2"},
			{ID: "financials", Name: "Financials", Ticker: "XLF", CompositeFigi: "BBG000BJ29X7"},
			{ID: "health-care", Name: "Health Care", Ticker: "XLV", CompositeFigi: "BBG000BHVSG6"},
			{ID: "industrials", Name: "Industrials", Ticker: "XLI", CompositeFigi: "BBG000BJ2RF7"},
			{ID: "materials", Name: "Materials", Ticker: "XLB", CompositeFigi: "BBG000BHNNF7"},
			{ID: "real-estate", Name: "Real Estate", Ticker: "XLRE", CompositeFigi: "BBG00B597128"},
			{ID: "information-technology", Name: "Information Technology", Ticker: "XLK", CompositeFigi: "BBG000BJ7007"},
			{ID: "utilities", Name: "Utilities", Ticker: "XLU", CompositeFigi: "BBG000BJ7G75"},
		},
	},
	{
		ID:   DevelopedCountriesGroup,
		Name: "Developed markets",
		Members: []MarketMember{
			{ID: "japan", Name: "Japan", Ticker: "EWJ", CompositeFigi: "BBG000BK38F5"},
			{ID: "united-kingdom", Name: "United Kingdom", Ticker: "EWU", CompositeFigi: "BBG000BK6997"},
			{ID: "germany", Name: "Germany", Ticker: "EWG", CompositeFigi: "BBG000BJZKN7"},
			{ID: "france", Name: "France", Ticker: "EWQ", CompositeFigi: "BBG000BJX6S5"},
			{ID: "canada", Name: "Canada", Ticker: "EWC", CompositeFigi: "BBG000BJSXB0"},
			{ID: "australia", Name: "Australia", Ticker: "EWA", CompositeFigi: "BBG000BDNJ29"},
			{ID: "switzerland", Name: "Switzerland", Ticker: "EWL", CompositeFigi: "BBG000BK5Z27"},
		},
	},
	{
		ID:   EmergingCountriesGroup,
		Name: "Emerging markets",
		Members: []MarketMember{
			{ID: "china", Name: "China", Ticker: "MCHI", CompositeFigi: "BBG001LRJJH4"},
			{ID: "india", Name: "India", Ticker: "INDA", CompositeFigi: "BBG002DMN3L7"},
			{ID: "taiwan", Name: "Taiwan", Ticker: "EWT", CompositeFigi: "BBG000CJLQ12"},
			{ID: "south-korea", Name: "South Korea", Ticker: "EWY", CompositeFigi: "BBG000CDKWX8"},
			{ID: "brazil", Name: "Brazil", Ticker: "EWZ", CompositeFigi: "BBG000CPLR52"},
			{ID: "mexico", Name: "Mexico", Ticker: "EWW", CompositeFigi: "BBG000BK42M9"},
			{ID: "south-africa", Name: "South Africa", Ticker: "EZA", CompositeFigi: "BBG000PNJ9F5"},
		},
	},
	{
		ID:   USBondsGroup,
		Name: "U.S. bonds",
		Members: []MarketMember{
			{ID: "treasuries", Name: "Treasuries", Ticker: "GOVT", CompositeFigi: "BBG002NCKNY3"},
			{ID: "corporate", Name: "Corporate", Ticker: "LQD", CompositeFigi: "BBG000BBV9N3"},
			{ID: "mortgage-backed", Name: "Mortgage-backed", Ticker: "MBB", CompositeFigi: "BBG000QN3H90"},
			{ID: "municipal", Name: "Municipal", Ticker: "MUB", CompositeFigi: "BBG000TC0WT9"},
			{ID: "high-yield", Name: "High yield", Ticker: "HYG", CompositeFigi: "BBG000R2T3H9"},
			{ID: "tips", Name: "TIPS", Ticker: "TIP", CompositeFigi: "BBG000C01W49"},
		},
	},
	{
		ID:   CommoditiesGroup,
		Name: "Commodities",
		Members: []MarketMember{
			{ID: "energy", Name: "Energy", Ticker: "DBE", CompositeFigi: "BBG000QNBJ15"},
			{ID: "industrial-metals", Name: "Industrial metals", Ticker: "DBB", CompositeFigi: "BBG000QNK9K6"},
			{ID: "gold", Name: "Gold", Ticker: "GLD", CompositeFigi: "BBG000CRF6Q8"},
			{ID: "silver", Name: "Silver", Ticker: "SLV", CompositeFigi: "BBG000NDCRW7"},
			{ID: "agriculture", Name: "Agriculture", Ticker: "DBA", CompositeFigi: "BBG000QNKPC9"},
		},
	},
	{
		ID:   RealEstateGroup,
		Name: "Real estate",
		Members: []MarketMember{
			{ID: "residential", Name: "Residential", Ticker: "REZ", CompositeFigi: "BBG000R72RT1"},
			{ID: "industrial", Name: "Industrial", Ticker: "INDS", CompositeFigi: "BBG00KX8XVM2"},
			{ID: "data-centers", Name: "Data centers", Ticker: "SRVR", CompositeFigi: "BBG00KX8YPF2"},
		},
	},
}
