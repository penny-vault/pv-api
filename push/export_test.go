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

package push

import "time"

// SetClock replaces the client's clock for tests.
func (c *APNSClient) SetClock(now func() time.Time) { c.now = now }

// SetRetryDelay replaces the pause before a retried send for tests.
func (c *APNSClient) SetRetryDelay(d time.Duration) { c.retryDelay = d }

// SetClock replaces the notifier's clock for tests.
func (n *Notifier) SetClock(now func() time.Time) { n.now = now }

// CollapseID exposes collapseID for tests.
var CollapseID = collapseID
