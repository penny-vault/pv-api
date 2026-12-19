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
package snapshot_test

import (
	"context"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/snapshot"
)

var _ = Describe("MonthEndPositions", func() {
	It("returns the last day of each month, cash included, oldest first", func() {
		reader := openFixture(
			`INSERT INTO positions_daily VALUES ('2023-12-28','VTI','BBG000BDTBL9',1,1)`,
			`INSERT INTO positions_daily VALUES ('2023-12-29','$CASH','',500,500)`,
		)
		months, err := reader.MonthEndPositions(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(months).To(HaveLen(2))
		Expect(months[0].Date.Format("2006-01-02")).To(Equal("2023-12-29"))
		Expect(months[0].Positions).To(Equal([]portfolio.Position{{Ticker: cashID, MarketValue: 500}}))
		Expect(months[1].Date.Format("2006-01-02")).To(Equal("2024-01-08"))
		Expect(months[1].Positions).To(Equal([]portfolio.Position{
			{Ticker: cashID, MarketValue: 92700},
			{Ticker: "VTI", Figi: vtiFIGI, MarketValue: 10300},
		}))
	})

	It("drops positions worth nothing but keeps the day", func() {
		reader := openFixture(`UPDATE positions_daily SET market_value = 0 WHERE date = '2024-01-08'`)
		months, err := reader.MonthEndPositions(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(months).To(HaveLen(1))
		Expect(months[0].Positions).To(BeEmpty())
	})

	It("reports a snapshot without positions as not found through the opener", func() {
		path := filepath.Join(GinkgoT().TempDir(), "f.sqlite")
		Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
		Expect(execAll(path, []string{`DELETE FROM positions_daily`})).To(Succeed())
		reader, err := snapshot.Opener{}.Open(path)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = reader.Close() })
		_, err = reader.MonthEndPositions(context.Background())
		Expect(err).To(MatchError(portfolio.ErrSnapshotNotFound))
	})
})
