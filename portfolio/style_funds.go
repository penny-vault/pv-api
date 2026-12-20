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
	"time"
)

const (
	// maxFundDepth is how many levels of funds holding funds are opened.
	maxFundDepth = 5

	// minUnidentified is the smallest part of a fund worth reporting as
	// unidentified; anything less is rounding in the fund's report.
	minUnidentified = 1e-6
)

// FundHolding is one position of a fund, as a fraction of its net assets.
type FundHolding struct {
	Ticker string // as reported, which may be out of date or empty
	Figi   string
	Weight float64 // negative for a short position
}

// FundReport is what a fund reported holding on Date.
type FundReport struct {
	Date     time.Time
	Holdings []FundHolding
}

// heldKey tells apart the things a fund or portfolio can hold once opened.
type heldKey struct {
	figi   string
	ticker string // only when figi is empty, as it is for $CASH
	// unidentified marks the part of the fund figi that its report does not
	// identify.
	unidentified bool
}

// heldSecurity is a security as a fraction of the fund or portfolio holding it.
type heldSecurity struct {
	key    heldKey
	ticker string
	// weight is every position added up; long leaves out the short ones.
	weight float64
	long   float64
	// direct is set when the portfolio itself holds it, under ticker.
	direct bool
}

// heldList adds up securities, in the order they are first added.
type heldList struct {
	securities []heldSecurity
	index      map[heldKey]int
}

func (list *heldList) add(security heldSecurity) {
	if list.index == nil {
		list.index = make(map[heldKey]int)
	}
	at, ok := list.index[security.key]
	if !ok {
		list.index[security.key] = len(list.securities)
		list.securities = append(list.securities, security)
		return
	}
	held := &list.securities[at]
	held.weight += security.weight
	held.long += security.long
}

// fundOpener replaces funds by what they hold.
type fundOpener struct {
	reports map[string]FundReport
	opened  map[string][]heldSecurity
	opening map[string]bool
}

// loadFunds reads the reports of the funds among figis, and of the funds those
// hold, that are in force on asOf.
func loadFunds(ctx context.Context, reader StyleScoreReader, figis []string, asOf time.Time) (*fundOpener, error) {
	opener := &fundOpener{
		reports: make(map[string]FundReport),
		opened:  make(map[string][]heldSecurity),
		opening: make(map[string]bool),
	}
	asked := make(map[string]bool)
	for range maxFundDepth {
		unasked := make([]string, 0, len(figis))
		for _, figi := range figis {
			if figi != "" && !asked[figi] {
				asked[figi] = true
				unasked = append(unasked, figi)
			}
		}
		if len(unasked) == 0 {
			break
		}
		reports, err := reader.FundReports(ctx, unasked, asOf)
		if err != nil {
			return nil, err
		}
		figis = nil
		for _, figi := range unasked {
			report, ok := reports[figi]
			if !ok {
				continue
			}
			opener.reports[figi] = report
			for _, holding := range report.Holdings {
				if holding.Weight > 0 {
					figis = append(figis, holding.Figi)
				}
			}
		}
	}
	return opener, nil
}

// open returns what the fund figi holds, or false when figi is not a fund with
// a report. A fund that holds itself through others is not opened again.
func (opener *fundOpener) open(figi string) ([]heldSecurity, bool) {
	if held, ok := opener.opened[figi]; ok {
		return held, true
	}
	report, ok := opener.reports[figi]
	if !ok || opener.opening[figi] {
		return nil, false
	}
	opener.opening[figi] = true
	defer delete(opener.opening, figi)

	var list heldList
	identified := 0.0
	for _, holding := range report.Holdings {
		identified += max(holding.Weight, 0)
		opener.addTo(&list, heldKey{figi: holding.Figi}, holding.Ticker, holding.Weight)
	}
	if rest := 1 - identified; rest > minUnidentified {
		list.add(heldSecurity{key: heldKey{figi: figi, unidentified: true}, weight: rest, long: rest})
	}
	opener.opened[figi] = list.securities
	return list.securities, true
}

// addTo adds a position to list, opened when it is a long position in a fund.
func (opener *fundOpener) addTo(list *heldList, key heldKey, ticker string, weight float64) {
	if weight > 0 {
		if holdings, ok := opener.open(key.figi); ok {
			for _, held := range holdings {
				held.weight *= weight
				held.long *= weight
				list.add(held)
			}
			return
		}
	}
	list.add(heldSecurity{key: key, ticker: ticker, weight: weight, long: max(weight, 0)})
}
