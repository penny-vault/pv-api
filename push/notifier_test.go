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

package push_test

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/penny-vault/pv-api/portfolio"
	"github.com/penny-vault/pv-api/push"
	"github.com/penny-vault/pvbt/tradecron"
)

// memoryStore implements StateStore, PreferenceStore and DeviceStore in
// memory, with the same claim semantics as PoolStore.
type memoryStore struct {
	mu        sync.Mutex
	states    map[uuid.UUID]push.State
	pending   map[uuid.UUID]push.PendingRun
	order     []uuid.UUID // pending portfolio ids, oldest first
	claimed   map[uuid.UUID]bool
	prefs     map[uuid.UUID]push.Preferences
	devices   map[string]push.Device
	markErr   error
	processed int
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		states:  map[uuid.UUID]push.State{},
		pending: map[uuid.UUID]push.PendingRun{},
		claimed: map[uuid.UUID]bool{},
		prefs:   map[uuid.UUID]push.Preferences{},
		devices: map[string]push.Device{},
	}
}

func (m *memoryStore) MarkPending(ctx context.Context, run push.PendingRun) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.markErr != nil {
		return m.markErr
	}
	if _, waiting := m.pending[run.PortfolioID]; !waiting {
		m.order = append(m.order, run.PortfolioID)
	}
	m.pending[run.PortfolioID] = run
	return nil
}

func (m *memoryStore) ProcessNextPending(ctx context.Context, process push.ProcessFunc) (bool, error) {
	m.mu.Lock()
	var (
		run   push.PendingRun
		found bool
	)
	for _, id := range m.order {
		if !m.claimed[id] {
			run, found = m.pending[id], true
			m.claimed[id] = true
			break
		}
	}
	state := m.states[run.PortfolioID]
	m.mu.Unlock()
	if !found {
		return false, nil
	}

	next, err := process(ctx, run, state)
	if err != nil {
		next = state
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.states[run.PortfolioID] = next
	delete(m.pending, run.PortfolioID)
	delete(m.claimed, run.PortfolioID)
	for i, id := range m.order {
		if id == run.PortfolioID {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.processed++
	return true, err
}

func (m *memoryStore) GetPreferences(_ context.Context, id uuid.UUID) (push.Preferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if prefs, ok := m.prefs[id]; ok {
		return prefs, nil
	}
	return push.DefaultPreferences, nil
}

func (m *memoryStore) PatchPreferences(_ context.Context, id uuid.UUID, patch push.PreferencesPatch) (push.Preferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.prefs[id]
	if !ok {
		current = push.DefaultPreferences
	}
	m.prefs[id] = patch.Apply(current)
	return m.prefs[id], nil
}

func (m *memoryStore) UpsertDevice(_ context.Context, d push.Device) (push.Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if existing, ok := m.devices[d.Token]; ok {
		d.CreatedAt = existing.CreatedAt
	} else {
		d.CreatedAt = now
	}
	d.LastSeenAt = now
	m.devices[d.Token] = d
	return d, nil
}

func (m *memoryStore) ListDevices(_ context.Context, ownerSub string) ([]push.Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []push.Device
	for _, d := range m.devices {
		if d.OwnerSub == ownerSub {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeenAt.After(out[j].LastSeenAt) })
	return out, nil
}

func (m *memoryStore) DeleteDevice(_ context.Context, ownerSub, token string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.devices[token]
	if !ok || d.OwnerSub != ownerSub {
		return false, nil
	}
	delete(m.devices, token)
	return true, nil
}

func (m *memoryStore) DeleteToken(_ context.Context, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.devices, token)
	return nil
}

func (m *memoryStore) DeleteIdleDevices(_ context.Context, seenBefore time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removed int64
	for token, d := range m.devices {
		if d.LastSeenAt.Before(seenBefore) {
			delete(m.devices, token)
			removed++
		}
	}
	return removed, nil
}

func (m *memoryStore) pendingCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

type fakePortfolios struct {
	byID map[uuid.UUID]portfolio.Portfolio
}

func (f fakePortfolios) GetByID(_ context.Context, id uuid.UUID) (portfolio.Portfolio, error) {
	if p, ok := f.byID[id]; ok {
		return p, nil
	}
	return portfolio.Portfolio{}, portfolio.ErrNotFound
}

type sentNotification struct {
	token        string
	notification push.Notification
}

// recordingSender records sends and answers per token.
type recordingSender struct {
	mu       sync.Mutex
	sent     []sentNotification
	statuses map[string]push.SendResult
}

func (s *recordingSender) Send(_ context.Context, device push.Device, notification push.Notification) (push.SendResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentNotification{token: device.Token, notification: notification})
	if result, ok := s.statuses[device.Token]; ok {
		return result, nil
	}
	return push.SendResult{StatusCode: http.StatusOK, APNsID: "apns-id"}, nil
}

func (s *recordingSender) sends() []sentNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentNotification(nil), s.sent...)
}

var _ = Describe("Notifier", func() {
	var (
		store      *memoryStore
		sender     *recordingSender
		portfolios fakePortfolios
		notifier   *push.Notifier
		ownerSub   = "auth0|owner"
		snapPath   = "/snapshots/p.sqlite"
		allocation *push.AllocationSummary
		prediction *push.PredictionSummary
	)

	token := func(c string) string { return strings.Repeat(c, 64) }

	addPortfolio := func(name string) uuid.UUID {
		id := uuid.New()
		portfolios.byID[id] = portfolio.Portfolio{
			ID: id, OwnerSub: ownerSub, Name: name, Slug: strings.ToLower(name), SnapshotPath: &snapPath,
		}
		return id
	}

	drain := func() {
		for {
			claimed, err := notifier.ProcessNext(context.Background())
			Expect(err).NotTo(HaveOccurred())
			if !claimed {
				return
			}
		}
	}

	BeforeEach(func() {
		tradecron.SetMarketHolidays([]tradecron.MarketHoliday{
			{Date: time.Date(2025, 5, 26, 0, 0, 0, 0, time.UTC)},
		})
		store = newMemoryStore()
		sender = &recordingSender{statuses: map[string]push.SendResult{}}
		portfolios = fakePortfolios{byID: map[uuid.UUID]portfolio.Portfolio{}}
		allocation = &push.AllocationSummary{ID: "p1-aaaa", Weights: map[string]int64{"VTI": 100}}
		prediction = nil

		summarize := func(_ context.Context, path string) (*push.AllocationSummary, *push.PredictionSummary, error) {
			Expect(path).To(Equal(snapPath))
			return allocation, prediction, nil
		}
		notifier = push.NewNotifier(store, store, store, portfolios, sender, summarize)
		// Friday 2025-05-23, 8 PM ET: next trading day is Tuesday 2025-05-27.
		notifier.SetClock(func() time.Time { return time.Date(2025, 5, 24, 0, 0, 0, 0, time.UTC) })

		_, err := store.UpsertDevice(context.Background(), push.Device{Token: token("a"), OwnerSub: ownerSub})
		Expect(err).NotTo(HaveOccurred())
		_, err = store.UpsertDevice(context.Background(), push.Device{Token: token("b"), OwnerSub: ownerSub})
		Expect(err).NotTo(HaveOccurred())
		_, err = store.UpsertDevice(context.Background(), push.Device{Token: token("c"), OwnerSub: "auth0|someone-else"})
		Expect(err).NotTo(HaveOccurred())
	})

	It("queues the run and sends nothing until a worker processes it", func() {
		id := addPortfolio("ADM")
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		Expect(store.pendingCount()).To(Equal(1))
		Expect(sender.sends()).To(BeEmpty())
	})

	It("returns the error when the run cannot be queued", func() {
		store.markErr = errors.New("db down")
		Expect(notifier.NotifyRunComplete(context.Background(), addPortfolio("ADM"), uuid.New(), true)).NotTo(Succeed())
	})

	It("sends an allocation change only when the allocation id changes, to every device of the owner", func() {
		id := addPortfolio("ADM")

		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()
		Expect(sender.sends()).To(BeEmpty(), "first run records the baseline")

		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()
		Expect(sender.sends()).To(BeEmpty(), "same allocation id")

		allocation = &push.AllocationSummary{ID: "p1-bbbb", Weights: map[string]int64{"BND": 100}}
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()

		sends := sender.sends()
		Expect(sends).To(HaveLen(2))
		tokens := []string{sends[0].token, sends[1].token}
		Expect(tokens).To(ConsistOf(token("a"), token("b")))
		Expect(sends[0].notification.Kind).To(Equal(push.KindAllocationChanged))
		Expect(sends[0].notification.AllocationID).To(Equal("p1-bbbb"))
	})

	It("forgets a device APNs rejects and keeps the others", func() {
		id := addPortfolio("ADM")
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()

		sender.statuses[token("a")] = push.SendResult{StatusCode: http.StatusGone, Reason: "Unregistered", TokenRejected: true}
		sender.statuses[token("b")] = push.SendResult{StatusCode: http.StatusServiceUnavailable, Reason: "ServiceUnavailable"}
		allocation = &push.AllocationSummary{ID: "p1-bbbb", Weights: map[string]int64{"BND": 100}}
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()

		devices, err := store.ListDevices(context.Background(), ownerSub)
		Expect(err).NotTo(HaveOccurred())
		Expect(devices).To(HaveLen(1))
		Expect(devices[0].Token).To(Equal(token("b")))
	})

	It("sends runFailed once when a portfolio starts failing", func() {
		id := addPortfolio("ADM")
		for _, success := range []bool{true, false, false, false} {
			Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), success)).To(Succeed())
			drain()
		}
		var failures int
		for _, s := range sender.sends() {
			if s.notification.Kind == push.KindRunFailed {
				failures++
			}
		}
		Expect(failures).To(Equal(2), "one notification per device for the single transition")
	})

	It("sends upcoming trades the evening before the predicted trade date", func() {
		id := addPortfolio("ADM")
		prediction = &push.PredictionSummary{Date: time.Date(2025, 5, 27, 0, 0, 0, 0, time.UTC), TradeCount: 2}
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		drain()

		sends := sender.sends()
		Expect(sends).To(HaveLen(2))
		Expect(sends[0].notification.Kind).To(Equal(push.KindUpcomingTrades))
		Expect(sends[0].notification.Body).To(Equal("ADM trades Tuesday: 2 orders"))
	})

	It("processes a newer run that replaced a pending one only once", func() {
		id := addPortfolio("ADM")
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), false)).To(Succeed())
		Expect(store.pendingCount()).To(Equal(1))
		drain()
		Expect(store.processed).To(Equal(1))
		Expect(*store.states[id].LastRunSucceeded).To(BeFalse(), "the newer outcome wins")
	})

	It("clears the pending run when the portfolio no longer exists", func() {
		Expect(notifier.NotifyRunComplete(context.Background(), uuid.New(), uuid.New(), true)).To(Succeed())
		claimed, err := notifier.ProcessNext(context.Background())
		Expect(claimed).To(BeTrue())
		Expect(err).To(MatchError(portfolio.ErrNotFound))
		Expect(store.pendingCount()).To(Equal(0))
	})

	It("processes a burst larger than the worker pool without dropping any run", func() {
		const portfolioCount = 250
		ids := make([]uuid.UUID, 0, portfolioCount)
		for range portfolioCount {
			id := addPortfolio("P")
			ids = append(ids, id)
			// Seed a baseline so each run produces an allocation change.
			store.states[id] = push.State{LastAllocationID: ptr("p1-zzzz"), LastAllocationWeights: map[string]int64{"QQQ": 100}}
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			notifier.Run(ctx, 3)
			close(done)
		}()
		for _, id := range ids {
			Expect(notifier.NotifyRunComplete(context.Background(), id, uuid.New(), true)).To(Succeed())
		}

		Eventually(store.pendingCount, 5*time.Second, 10*time.Millisecond).Should(BeZero())
		Eventually(func() int { return len(sender.sends()) }, 5*time.Second, 10*time.Millisecond).
			Should(Equal(portfolioCount * 2))
		cancel()
		Eventually(done, 5*time.Second).Should(BeClosed())
	})
})

var _ = Describe("SweepIdleDevices", func() {
	It("removes devices idle for more than 90 days and keeps the rest", func() {
		store := newMemoryStore()
		store.devices["stale"] = push.Device{Token: "stale", LastSeenAt: time.Now().Add(-91 * 24 * time.Hour)}
		store.devices["fresh"] = push.Device{Token: "fresh", LastSeenAt: time.Now().Add(-89 * 24 * time.Hour)}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			push.SweepIdleDevices(ctx, store)
			close(done)
		}()
		Eventually(func() bool {
			store.mu.Lock()
			defer store.mu.Unlock()
			_, stale := store.devices["stale"]
			return stale
		}, time.Second, 5*time.Millisecond).Should(BeFalse())
		cancel()
		Eventually(done, time.Second).Should(BeClosed())

		store.mu.Lock()
		defer store.mu.Unlock()
		Expect(store.devices).To(HaveKey("fresh"))
	})
})
