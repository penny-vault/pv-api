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

// Package push sends APNs notifications to the native Penny Vault apps when
// a scheduled run changes a portfolio's allocation, starts failing, or is
// about to trade. It owns device registration and per-portfolio notification
// preferences. No account, position or amount data passes through it.
package push

import (
	"time"

	"github.com/google/uuid"
)

// Kind identifies a type of push notification. The values are sent to the
// apps in the payload's "kind" key.
type Kind string

const (
	KindAllocationChanged Kind = "allocationChanged"
	KindRunFailed         Kind = "runFailed"
	KindUpcomingTrades    Kind = "upcomingTrades"
)

// Platform is the Apple platform a device runs.
type Platform string

const (
	PlatformIOS    Platform = "ios"
	PlatformIPadOS Platform = "ipados"
	PlatformMacOS  Platform = "macos"
)

// Environment is the APNs environment a device token was issued for.
type Environment string

const (
	EnvironmentSandbox    Environment = "sandbox"
	EnvironmentProduction Environment = "production"
)

// Device is a registered APNs device token.
type Device struct {
	Token       string
	OwnerSub    string
	Platform    Platform
	Environment Environment
	AppVersion  string
	Locale      string
	CreatedAt   time.Time
	LastSeenAt  time.Time
}

// Preferences are a portfolio's push-notification switches.
type Preferences struct {
	AllocationChanged bool
	RunFailed         bool
	UpcomingTrades    bool
}

// DefaultPreferences is what a portfolio gets until its owner changes them.
var DefaultPreferences = Preferences{AllocationChanged: true, RunFailed: true, UpcomingTrades: true}

// PreferencesPatch changes only the fields that are non-nil.
type PreferencesPatch struct {
	AllocationChanged *bool
	RunFailed         *bool
	UpcomingTrades    *bool
}

// Apply returns prefs with the patch's fields applied.
func (patch PreferencesPatch) Apply(prefs Preferences) Preferences {
	if patch.AllocationChanged != nil {
		prefs.AllocationChanged = *patch.AllocationChanged
	}
	if patch.RunFailed != nil {
		prefs.RunFailed = *patch.RunFailed
	}
	if patch.UpcomingTrades != nil {
		prefs.UpcomingTrades = *patch.UpcomingTrades
	}
	return prefs
}

// State is what the push worker last recorded for a portfolio.
type State struct {
	LastAllocationID      *string
	LastAllocationWeights map[string]int64 // canonical weights behind LastAllocationID
	LastUpcomingTradeDate *time.Time       // date only
	LastRunSucceeded      *bool
}

// PendingRun is a completed scheduled run waiting for the push worker.
type PendingRun struct {
	PortfolioID uuid.UUID
	RunID       uuid.UUID
	Success     bool
}

// Notification is one message to deliver to every device of a portfolio's
// owner.
type Notification struct {
	Kind          Kind
	PortfolioSlug string
	Title         string
	Body          string
	AllocationID  string // empty when not applicable
}
