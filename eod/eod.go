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

// Package eod computes total returns from end-of-day prices.
package eod

import "time"

// DailyClose is one end-of-day row for a security. Date is a UTC midnight.
type DailyClose struct {
	Date        time.Time
	Close       float64
	Dividend    float64
	SplitFactor float64
}

// IndexByDate maps each row's date to its index in closes.
func IndexByDate(closes []DailyClose) map[time.Time]int {
	indexByDate := make(map[time.Time]int, len(closes))
	for index, dailyClose := range closes {
		indexByDate[dailyClose.Date] = index
	}
	return indexByDate
}

// TotalReturn compounds a security's daily growth from its close on startDate
// to its close on endDate. closes is oldest first and indexByDate maps dates
// to its rows. Each day grows by
// splitFactor * (close + dividend) / previous close: the dividend is
// reinvested at the ex-date's close and, like pvbt's simulated broker, is
// per post-split share. It is nil when either close is missing or a close
// is not positive.
func TotalReturn(closes []DailyClose, indexByDate map[time.Time]int, startDate, endDate time.Time) *float64 {
	startIndex, hasStart := indexByDate[startDate]
	endIndex, hasEnd := indexByDate[endDate]
	if !hasStart || !hasEnd {
		return nil
	}
	growth := 1.0
	for index := startIndex + 1; index <= endIndex; index++ {
		previousClose := closes[index-1].Close
		if previousClose <= 0 || closes[index].Close <= 0 {
			return nil
		}
		day := closes[index]
		growth *= day.SplitFactor * (day.Close + day.Dividend) / previousClose
	}
	totalReturn := growth - 1
	return &totalReturn
}
