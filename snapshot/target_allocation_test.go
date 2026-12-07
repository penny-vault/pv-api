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
	"database/sql"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/snapshot"
)

var _ = Describe("TargetAllocation", func() {
	var path string

	BeforeEach(func() {
		path = filepath.Join(GinkgoT().TempDir(), "f.sqlite")
		Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
	})

	exec := func(stmts ...string) {
		db, err := sql.Open("sqlite", "file:"+path)
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		for _, stmt := range stmts {
			_, err = db.Exec(stmt)
			Expect(err).NotTo(HaveOccurred(), stmt)
		}
	}

	read := func() (*snapshot.TargetAllocation, error) {
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()
		return r.TargetAllocation(context.Background())
	}

	// The fixture's last trade batch (4) sells VTI and buys QQQ on
	// 2024-01-11. These rows record the positions at that day's close.
	postTradeDay := []string{
		`INSERT INTO positions_daily VALUES ('2024-01-11','QQQ','BBG000BDTF76',60000,150)`,
		`INSERT INTO positions_daily VALUES ('2024-01-11','SHV','BBG000QSTS64',40000,400)`,
		`INSERT INTO positions_daily VALUES ('2024-01-11','$CASH','',3000,3000)`,
		`INSERT INTO perf_data VALUES ('2024-01-11', 'portfolio_value', 103000)`,
	}

	It("weighs the latest trade batch's post-trade positions against equity", func() {
		exec(postTradeDay...)

		alloc, err := read()
		Expect(err).NotTo(HaveOccurred())
		Expect(alloc.Source).To(Equal(snapshot.WeightSourcePostTrade))
		Expect(alloc.AsOf.Format("2006-01-02")).To(Equal("2024-01-11"))
		Expect(alloc.Items).To(HaveLen(2))
		Expect(alloc.Items[0].Ticker).To(Equal("QQQ"))
		Expect(alloc.Items[0].Figi).To(Equal("BBG000BDTF76"))
		Expect(alloc.Items[0].Weight).To(BeNumerically("~", 60000.0/103000, 1e-9))
		Expect(alloc.Items[1].Ticker).To(Equal("SHV"))
		Expect(alloc.Items[1].Weight).To(BeNumerically("~", 40000.0/103000, 1e-9))
		Expect(alloc.CashWeight).To(BeNumerically("~", 3000.0/103000, 1e-9))
	})

	It("does not read the drifted end-of-backtest holdings table", func() {
		exec(postTradeDay...)
		exec(`DELETE FROM holdings`, `INSERT INTO holdings VALUES ('XLE', 'BBG000BJNH46', 1, 1, 999999)`)

		alloc, err := read()
		Expect(err).NotTo(HaveOccurred())
		for _, item := range alloc.Items {
			Expect(item.Ticker).NotTo(Equal("XLE"))
		}
	})

	It("ignores later batches without a buy or sell", func() {
		exec(postTradeDay...)
		exec(
			`INSERT INTO batches VALUES (5, 1705329000000000000)`,
			`INSERT INTO annotations VALUES (5, 1705329000, 'reason', 'hold')`,
			`INSERT INTO transactions VALUES (5, '2024-01-15', 'dividend', 'QQQ', 'BBG000BDTF76', 0, 0, 12, 1, NULL)`,
			`INSERT INTO positions_daily VALUES ('2024-01-15','QQQ','BBG000BDTF76',70000,150)`,
			`INSERT INTO positions_daily VALUES ('2024-01-15','SHV','BBG000QSTS64',40000,400)`,
		)

		alloc, err := read()
		Expect(err).NotTo(HaveOccurred())
		Expect(alloc.AsOf.Format("2006-01-02")).To(Equal("2024-01-11"))
	})

	It("reports a short position as a negative weight", func() {
		exec(postTradeDay...)
		exec(
			`INSERT INTO positions_daily VALUES ('2024-01-11','TLT','BBG000BJKYW3',-20000,-200)`,
			`UPDATE positions_daily SET market_value = 23000 WHERE date = '2024-01-11' AND ticker = '$CASH'`,
		)

		alloc, err := read()
		Expect(err).NotTo(HaveOccurred())
		last := alloc.Items[len(alloc.Items)-1]
		Expect(last.Ticker).To(Equal("TLT"))
		Expect(last.Weight).To(BeNumerically("~", -20000.0/103000, 1e-9))
	})

	It("falls back to the summed positions when no equity is recorded that day", func() {
		exec(postTradeDay[:3]...)

		alloc, err := read()
		Expect(err).NotTo(HaveOccurred())
		Expect(alloc.Items[0].Weight).To(BeNumerically("~", 60000.0/103000, 1e-9))
	})

	It("returns ErrNotFound when no positions follow the last trade", func() {
		_, err := read()
		Expect(err).To(MatchError(snapshot.ErrNotFound))
	})

	It("returns ErrNotFound when the snapshot has no trades", func() {
		exec(`DELETE FROM transactions WHERE type IN ('buy','sell')`)
		_, err := read()
		Expect(err).To(MatchError(snapshot.ErrNotFound))
	})

	Context("with saved targets (pvbt schema 10)", func() {
		BeforeEach(func() {
			exec(schema10...)
			exec(postTradeDay...)
		})

		It("reads the latest batch's target book instead of the positions", func() {
			exec(
				`UPDATE batches SET has_targets = 1 WHERE batch_id IN (1, 4)`,
				`INSERT INTO targets VALUES (1, 'VTI', 'BBG000BDTBL9', 1.0)`,
				`INSERT INTO targets VALUES (4, 'SHV', 'BBG000QSTS64', 0.4)`,
				`INSERT INTO targets VALUES (4, 'QQQ', 'BBG000BDTF76', 0.6)`,
			)

			alloc, err := read()
			Expect(err).NotTo(HaveOccurred())
			Expect(alloc.Source).To(Equal(snapshot.WeightSourceTarget))
			Expect(alloc.AsOf.Format("2006-01-02")).To(Equal("2024-01-11"))
			Expect(alloc.Items).To(Equal([]snapshot.TargetWeight{
				{Ticker: "QQQ", Figi: "BBG000BDTF76", Weight: 0.6},
				{Ticker: "SHV", Figi: "BBG000QSTS64", Weight: 0.4},
			}))
			Expect(alloc.CashWeight).To(BeNumerically("~", 0, 1e-12))
			Expect(alloc.AllocationID()).To(HavePrefix("t1-"))
		})

		It("uses a later hold batch that placed no trades", func() {
			exec(
				`UPDATE batches SET has_targets = 1 WHERE batch_id = 4`,
				`INSERT INTO targets VALUES (4, 'QQQ', 'BBG000BDTF76', 0.6)`,
				// 2024-01-16T14:30:00Z: re-confirms targets, trades nothing.
				`INSERT INTO batches VALUES (5, 1705415400000000000, 1)`,
				`INSERT INTO targets VALUES (5, 'QQQ', 'BBG000BDTF76', 0.5)`,
			)

			alloc, err := read()
			Expect(err).NotTo(HaveOccurred())
			Expect(alloc.AsOf.Format("2006-01-02")).To(Equal("2024-01-16"))
			Expect(alloc.Items).To(HaveLen(1))
			Expect(alloc.Items[0].Weight).To(Equal(0.5))
			Expect(alloc.CashWeight).To(BeNumerically("~", 0.5, 1e-12))
		})

		It("keeps the last book through a later batch that set no targets", func() {
			exec(
				`UPDATE batches SET has_targets = 1 WHERE batch_id = 1`,
				`INSERT INTO targets VALUES (1, 'VTI', 'BBG000BDTBL9', 1.0)`,
			)

			alloc, err := read()
			Expect(err).NotTo(HaveOccurred())
			Expect(alloc.Source).To(Equal(snapshot.WeightSourceTarget))
			Expect(alloc.AsOf.Format("2006-01-02")).To(Equal("2024-01-02"))
			Expect(alloc.Items[0].Ticker).To(Equal("VTI"))
		})

		It("reports an all-cash book as no items and a cash weight of 1", func() {
			exec(`UPDATE batches SET has_targets = 1 WHERE batch_id = 4`)

			alloc, err := read()
			Expect(err).NotTo(HaveOccurred())
			Expect(alloc.Source).To(Equal(snapshot.WeightSourceTarget))
			Expect(alloc.Items).To(BeEmpty())
			Expect(alloc.CashWeight).To(Equal(1.0))
		})

		It("falls back to post-trade weights when no batch set targets", func() {
			alloc, err := read()
			Expect(err).NotTo(HaveOccurred())
			Expect(alloc.Source).To(Equal(snapshot.WeightSourcePostTrade))
			Expect(alloc.Items[0].Weight).To(BeNumerically("~", 60000.0/103000, 1e-9))
		})
	})
})

// schema10 upgrades BuildTestSnapshot's fixture to pvbt v0.16.0's schema:
// the has_targets flags and the targets and predicted_targets tables.
var schema10 = []string{
	`ALTER TABLE batches ADD COLUMN has_targets INTEGER NOT NULL DEFAULT 0`,
	`CREATE TABLE targets (batch_id INTEGER NOT NULL, ticker TEXT NOT NULL, figi TEXT NOT NULL, weight REAL NOT NULL)`,
	`ALTER TABLE prediction ADD COLUMN has_targets INTEGER NOT NULL DEFAULT 0`,
	`CREATE TABLE predicted_targets (ticker TEXT NOT NULL, figi TEXT NOT NULL, weight REAL NOT NULL)`,
	`UPDATE metadata SET value = '10' WHERE key = 'schema_version'`,
}

var _ = Describe("allocationId", func() {
	allocation := func(source snapshot.WeightSource, weights ...any) *snapshot.TargetAllocation {
		alloc := &snapshot.TargetAllocation{Source: source}
		for i := 0; i < len(weights); i += 2 {
			alloc.Items = append(alloc.Items, snapshot.TargetWeight{
				Ticker: weights[i].(string),
				Weight: weights[i+1].(float64),
			})
		}
		return alloc
	}

	postTrade := func(weights ...any) string {
		return allocation(snapshot.WeightSourcePostTrade, weights...).AllocationID()
	}
	target := func(weights ...any) string {
		return allocation(snapshot.WeightSourceTarget, weights...).AllocationID()
	}

	It("is the same for identical weights", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).To(Equal(postTrade("VTI", 0.6, "BND", 0.4)))
		Expect(target("VTI", 0.6, "BND", 0.4)).To(Equal(target("VTI", 0.6, "BND", 0.4)))
	})

	It("does not depend on item order", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).To(Equal(postTrade("BND", 0.4, "VTI", 0.6)))
		Expect(target("VTI", 0.6, "BND", 0.4)).To(Equal(target("BND", 0.4, "VTI", 0.6)))
	})

	It("ignores noise below the rounding step", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).To(Equal(postTrade("VTI", 0.6021, "BND", 0.3968)))
		Expect(target("VTI", 0.6, "BND", 0.4)).To(Equal(target("VTI", 0.6000000001, "BND", 0.3999999999)))
	})

	It("changes when a weight moves by one rounding step", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).NotTo(Equal(postTrade("VTI", 0.61, "BND", 0.39)))
		Expect(target("VTI", 0.6, "BND", 0.4)).NotTo(Equal(target("VTI", 0.6001, "BND", 0.3999)))
	})

	It("changes when a position is added", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).NotTo(Equal(postTrade("VTI", 0.6, "BND", 0.3, "GLD", 0.1)))
	})

	It("changes when a position is removed", func() {
		Expect(postTrade("VTI", 0.6, "BND", 0.4)).NotTo(Equal(postTrade("VTI", 0.6)))
	})

	It("changes when a position flips from long to short", func() {
		Expect(postTrade("VTI", 0.6, "TLT", 0.2)).NotTo(Equal(postTrade("VTI", 0.6, "TLT", -0.2)))
	})

	It("treats a position that rounds to zero as absent", func() {
		Expect(postTrade("VTI", 0.6)).To(Equal(postTrade("VTI", 0.6, "BND", 0.003)))
	})

	It("differs between sources for the same weights", func() {
		pt := postTrade("VTI", 0.6, "BND", 0.4)
		tg := target("VTI", 0.6, "BND", 0.4)
		Expect(pt).NotTo(Equal(tg))
		Expect(strings.HasPrefix(pt, "p1-")).To(BeTrue())
		Expect(strings.HasPrefix(tg, "t1-")).To(BeTrue())
		Expect(snapshot.AllocationIDPrefix(pt)).To(Equal("p1-"))
		Expect(snapshot.AllocationIDPrefix(tg)).To(Equal("t1-"))
	})
})
