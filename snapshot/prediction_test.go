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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/snapshot"
)

var _ = Describe("Prediction", func() {
	var path string

	BeforeEach(func() {
		path = filepath.Join(GinkgoT().TempDir(), "f.sqlite")
		Expect(snapshot.BuildTestSnapshot(path)).To(Succeed())
	})

	// exec runs a mutation against the fixture before it is opened
	// read-only (e.g. to simulate pre-schema-6 files).
	exec := func(stmt string) {
		db, err := sql.Open("sqlite", "file:"+path)
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		_, err = db.Exec(stmt)
		Expect(err).NotTo(HaveOccurred())
	}

	It("returns the predicted date, transactions, and weighted holdings", func() {
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Date.Format("2006-01-02")).To(Equal("2024-01-11"))

		Expect(p.Transactions).To(HaveLen(2))
		Expect(p.Transactions[0].Type).To(Equal("sell"))
		Expect(*p.Transactions[0].Ticker).To(Equal("VTI"))
		Expect(*p.Transactions[0].Justification).To(Equal("annual rebalance"))
		Expect(p.Transactions[1].Type).To(Equal("buy"))
		Expect(*p.Transactions[1].Ticker).To(Equal("QQQ"))
		Expect(*p.Transactions[1].Quantity).To(BeNumerically("==", 30))
		Expect(*p.Transactions[1].Price).To(BeNumerically("==", 400))
		Expect(p.Transactions[1].Justification).To(BeNil())

		// Weights are shares of the whole portfolio (103,000 at the end of
		// the fixture's run), so the 87,000 of cash is part of the divisor.
		Expect(p.Holdings).To(HaveLen(2))
		Expect(p.Holdings[0].Ticker).To(Equal("QQQ"))
		Expect(p.Holdings[0].MarketValue).To(BeNumerically("==", 12000))
		Expect(p.Holdings[0].Weight).To(BeNumerically("~", 12000.0/103000, 1e-9))
		Expect(p.Holdings[1].Ticker).To(Equal("SHV"))
		Expect(p.Holdings[1].Weight).To(BeNumerically("~", 4000.0/103000, 1e-9))
		Expect(p.TotalMarketValue).To(BeNumerically("==", 16000))
		Expect(p.PortfolioValue).NotTo(BeNil())
		Expect(*p.PortfolioValue).To(BeNumerically("==", 103000))
		Expect(p.Cash).NotTo(BeNil())
		Expect(*p.Cash).To(BeNumerically("==", 87000))

		Expect(p.Annotations).To(HaveLen(2))
		Expect(p.Annotations[0].Key).To(Equal("reason"))
		Expect(p.Annotations[0].Value).To(Equal("annual rebalance"))
		Expect(p.Annotations[1].Key).To(Equal("confidence"))
		Expect(p.Annotations[1].Value).To(Equal("high"))
	})

	It("weighs a short against the whole portfolio instead of inflating the longs", func() {
		// With a 6,000 short, the positions sum to 10,000. Dividing by that
		// would put QQQ at 120%; against the 103,000 portfolio it is 11.65%
		// and the short is negative.
		exec(`INSERT INTO predicted_holdings VALUES ('XYZ', '', -10, -6000)`)

		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())

		weights := map[string]float64{}
		for _, h := range p.Holdings {
			weights[h.Ticker] = h.Weight
		}
		Expect(weights["QQQ"]).To(BeNumerically("~", 12000.0/103000, 1e-9))
		Expect(weights["SHV"]).To(BeNumerically("~", 4000.0/103000, 1e-9))
		Expect(weights["XYZ"]).To(BeNumerically("~", -6000.0/103000, 1e-9))
		Expect(p.TotalMarketValue).To(BeNumerically("==", 10000))
		Expect(*p.Cash).To(BeNumerically("==", 93000))
	})

	It("falls back to the summed position values when the snapshot has no portfolio value", func() {
		exec(`DELETE FROM perf_data`)

		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Holdings[0].Weight).To(BeNumerically("~", 0.75, 1e-9))
		Expect(p.Holdings[1].Weight).To(BeNumerically("~", 0.25, 1e-9))
		Expect(p.PortfolioValue).To(BeNil())
		Expect(p.Cash).To(BeNil())
	})
	It("returns an empty annotations list when the strategy recorded none", func() {
		exec(`DELETE FROM predicted_annotations`)
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Annotations).To(BeEmpty())
	})

	It("returns an empty annotations list for pre-schema-7 files without the table", func() {
		exec(`DROP TABLE predicted_annotations`)
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Annotations).To(BeEmpty())
	})

	It("returns empty transactions when the strategy would not trade", func() {
		exec(`DELETE FROM predicted_transactions`)
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		p, err := r.Prediction(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Transactions).To(BeEmpty())
		Expect(p.Holdings).To(HaveLen(2))
	})

	It("returns ErrNotFound when no prediction was recorded", func() {
		exec(`DELETE FROM prediction`)
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		_, err = r.Prediction(context.Background())
		Expect(err).To(MatchError(snapshot.ErrNotFound))
	})

	It("returns ErrNotFound for pre-schema-6 files without prediction tables", func() {
		exec(`DROP TABLE prediction`)
		r, err := snapshot.Open(path)
		Expect(err).NotTo(HaveOccurred())
		defer r.Close()

		_, err = r.Prediction(context.Background())
		Expect(err).To(MatchError(snapshot.ErrNotFound))
	})

	Describe("targets", func() {
		predict := func() *[]snapshotPredictedTarget {
			r, err := snapshot.Open(path)
			Expect(err).NotTo(HaveOccurred())
			defer r.Close()
			p, err := r.Prediction(context.Background())
			Expect(err).NotTo(HaveOccurred())
			if p.Targets == nil {
				return nil
			}
			out := make([]snapshotPredictedTarget, 0, len(*p.Targets))
			for _, target := range *p.Targets {
				figi := ""
				if target.Figi != nil {
					figi = *target.Figi
				}
				out = append(out, snapshotPredictedTarget{target.Ticker, figi, target.Weight})
			}
			return &out
		}

		It("is nil for a snapshot written before pvbt saved targets", func() {
			Expect(predict()).To(BeNil())
		})

		Context("with saved targets (pvbt schema 10)", func() {
			BeforeEach(func() {
				for _, stmt := range schema10 {
					exec(stmt)
				}
			})

			It("returns the predicted target weights, largest first", func() {
				exec(`UPDATE prediction SET has_targets = 1`)
				exec(`INSERT INTO predicted_targets VALUES ('SHV', 'BBG000QSTS64', 0.25)`)
				exec(`INSERT INTO predicted_targets VALUES ('QQQ', 'BBG000BDTF76', 0.75)`)

				Expect(predict()).To(Equal(&[]snapshotPredictedTarget{
					{"QQQ", "BBG000BDTF76", 0.75},
					{"SHV", "BBG000QSTS64", 0.25},
				}))
			})

			It("is an empty list when the prediction targets all cash", func() {
				exec(`UPDATE prediction SET has_targets = 1`)
				Expect(predict()).To(Equal(&[]snapshotPredictedTarget{}))
			})

			It("is nil when the prediction set no targets", func() {
				Expect(predict()).To(BeNil())
			})
		})
	})
})

type snapshotPredictedTarget struct {
	ticker string
	figi   string
	weight float64
}
