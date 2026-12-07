# Native App Support (iOS, iPadOS, macOS)

**Date:** 2026-12-06
**Status:** Draft (review comments of 2026-12-06 applied)
**Source request:** `swift/docs/pv-api-native-app-prompt.md`

## Overview

The native Penny Vault apps need four things from pv-api:

1. A target allocation endpoint that gives the strategy's current weights, so a device can size orders for an account of any value.
2. `nextRunAt` on `Portfolio`, for widgets and Calendar.
3. APNs push notifications: device registration, per-portfolio preferences, and a sender wired into run completion.
4. Confirmation that Auth0 tokens issued to a second (Native) client are accepted.

Broker credentials, positions, cost basis and orders never touch pv-api. Nothing in this design stores or accepts account data.

## Goals

- Every new or changed endpoint is in `openapi/openapi.yaml` with accurate `required` lists and nullability, and `openapi.gen.go` is regenerated.
- Push is fully optional. When it isn't configured, nothing is sent and nothing else changes.
- A push can never block, slow down or fail a backtest run.

## Non-Goals

- Broker APIs, broker tokens, account balances, positions, lots or orders.
- Live Activity push updates.
- Web frontend changes.

## Findings that shape the design

- **pvbt does not persist target weights.** `Batch.RebalanceTo` knows the intended weights, but the snapshot only records transactions, `positions_daily` and `holdings`. The post-trade weights have to be reconstructed from `positions_daily` and `perf_data` on the batch date.
- **pvbt trades whole shares** (`math.Floor(amount/price)` in `portfolio/batch.go` and `engine/simulated_broker.go`). Post-trade weights therefore differ slightly from the strategy's target, and the difference changes from rebalance to rebalance even when the target doesn't. A hash of raw weights would produce a new `allocationId` on every rebalance of a static-weight strategy. pvbt will be changed to save target weights; until then, and for snapshots written before that change, the endpoint falls back to post-trade weights. See [Dependency: pvbt saves target weights](#dependency-pvbt-saves-target-weights).
- **Snapshots carry no security names.** The `assets` table in pv-data has `name` keyed by `composite_figi`, and pv-api already opens a pv-data pool (`cmd/pvdata.go`, passed to `api.NewApp` as `PVDataPool`).
- **There is no `PortfolioListItem` schema.** `GET /portfolios` returns `Portfolio[]`, so adding `nextRunAt` to `Portfolio` covers both the list and the detail view.
- **`portfolios.next_run_at` already exists in the schema (migration 1) but nothing reads or writes it.** This design computes `nextRunAt` on read and leaves that column alone.
- **JWT validation already accepts any client.** `api/auth.go` checks signature, issuer, audience and expiry, plus a non-empty `sub`. There is no `azp` or `client_id` check.
- **`backtest.orchestrator` holds a single `Notifier`.** Both email and push need to hear about run completion, so it becomes a slice.
- **Manual runs never notify.** Only scheduled runs reach `NotifyRunComplete`, and push inherits that rule.

## 1. Target allocation

### Endpoint

```
GET /portfolios/{slug}/target-allocation
```

Goes through the existing `readSnapshot` skeleton, so the status behavior matches the other snapshot endpoints: 202 `Recalculating` while a run is pending, 404 when the portfolio is unknown or the snapshot has no trade batch, and 503 after two consecutive failures.

### Response: `TargetAllocationResponse`

| Field | Type | Required | Nullable | Notes |
|---|---|---|---|---|
| `asOf` | date | yes | no | Trade date of the latest batch that contains a buy or sell |
| `runId` | uuid | yes | no | The `backtest_runs` row whose `snapshot_path` is the portfolio's current snapshot |
| `allocationId` | string | yes | no | See [allocationId](#allocationid) |
| `items` | `TargetAllocationItem[]` | yes | no | Sorted by weight descending, then by ticker |
| `cashWeight` | double | yes | no | 1 minus the sum of item weights, for both sources |
| `nextTradeDate` | date | yes | yes | `PredictionResponse.date`, or null when the snapshot has no prediction |
| `weightSource` | `TargetWeightSource` enum: `target` \| `postTrade` | yes | no | `target` when the weights are the strategy's saved targets; `postTrade` for snapshots from pvbt releases that predate target saving |

`TargetAllocationItem`:

| Field | Type | Required | Nullable | Notes |
|---|---|---|---|---|
| `ticker` | string | yes | no | |
| `figi` | string | yes | yes | Composite FIGI, or null when the snapshot has an empty FIGI |
| `name` | string | yes | yes | From pv-data `assets.name`; null when pv-data is unavailable or doesn't know the FIGI |
| `weight` | double | yes | no | Position value divided by portfolio equity (net liquidation value). Negative for shorts. No upper bound: leveraged strategies can exceed 1. |

`items` plus `cashWeight` sum to 1, up to floating-point error. In a leveraged allocation `cashWeight` is negative (borrowed cash).

### Dependency: pvbt saves target weights

pvbt will be changed to save the strategy's intended weights for each batch. The table name and columns are up to that change; pv-api needs:

- One row per asset per batch, keyed by `batch_id` so it joins to `batches` and `transactions`.
- Ticker, composite FIGI, and the target weight as the strategy requested it: position value divided by portfolio equity, negative for shorts, and allowed to exceed 1 for leverage.
- Rows for every batch where the strategy set targets, including "hold" batches with no trades.
- Each batch's rows are the complete target book after that batch, not only the assets the batch touched. `RebalanceTo` replaces the book. `Allocate` overrides one asset's weight and keeps the rest. `Liquidate` sets one asset to 0. `$CASH` is left out, because it's the remainder.
- Batches that place only quantity-based `Order` calls write no rows.
- A snapshot schema version bump, so pv-api can detect the table the way it detects `predicted_annotations` today.

pvbt v0.16.0 (schema 10) delivers this as the `targets` table (`batch_id`, `ticker`, `figi`, `weight`) plus a `batches.has_targets` flag, and `predicted_targets` plus `prediction.has_targets` for the prediction. The flag, not the presence of rows, says whether a batch set targets: a batch that targeted all cash has the flag and no rows. pv-api detects schema 10 by the `targets` table and uses the latest batch with `has_targets = 1`; older snapshots, and snapshots where no batch set targets, use the post-trade fallback below. `/prediction` returns the predicted book as `targets` (null without the flag, empty for all cash).

### Computation (`snapshot.Reader.TargetAllocation`)

**With saved targets (`weightSource: target`):**

1. Take the latest batch that has target rows. That includes hold batches: a hold that re-confirms the same targets yields the same `allocationId`, so it causes no push.
2. `asOf` is that batch's date. `items` are its target rows. `cashWeight` is 1 minus their sum.

**Fallback for older snapshots (`weightSource: postTrade`):**

1. Find the latest batch that contains a buy or sell: `SELECT MAX(batch_id) FROM transactions WHERE type IN ('buy','sell')`, then read that batch's `date`. Annotation-only "hold" batches are ignored because they don't change what the strategy wants held.
2. Read `positions_daily` on that date. These rows are the post-trade positions at that day's close, the price the batch traded at.
3. Divide by equity: the `perf_data` portfolio equity on that date, falling back to the sum of `positions_daily` values (the same fallback `holdingsHistoryBatch` uses).
4. The non-`$CASH` rows become `items`. `cashWeight` is 1 minus their sum, so the weights add up to 1 even when recorded equity and the summed positions differ by rounding.

If neither source yields a batch, return `ErrNotFound`, which the handler turns into a 404. Neither path ever reads the end-of-backtest `holdings` table, which has drifted from the targets.

Continuous portfolios rerun every trading day, so once pv-api runs a pvbt with target saving, every active portfolio switches to `target` within a day. The fallback remains for snapshots that are never regenerated, such as portfolios with an end date.

The handler fills in `runId` (store lookup by snapshot path), `nextTradeDate` (`Reader.Prediction`, where `ErrNotFound` becomes null) and `name` (pv-data, batched in one `WHERE composite_figi = ANY($1)` query).

### allocationId

`allocationId = prefix + hex(sha256(canonical))[:16]`

- **`t1-` (from saved targets):** `canonical` joins one `TICKER=W` line per item, sorted by ticker. `W` is the target weight rounded to 4 decimal places (0.01%), which only strips floating-point noise. Items with a target of 0 are dropped.
- **`p1-` (post-trade fallback):** same layout, but `W` is rounded to the nearest whole percent, to absorb whole-share rounding noise. Items that round to 0% are dropped, and cash is excluded. This version can occasionally flip at a .5% boundary; it applies only to snapshots without saved targets.
- The prefix records which source and version of the algorithm produced the ID. When a portfolio's ID changes only because the prefix changed (its first `t1-` ID after the pvbt upgrade), the push worker records it as a new baseline and doesn't send. Devices still see a new ID and re-fetch, which is harmless.

## 2. `nextRunAt` on `Portfolio`

New property on `Portfolio`: `nextRunAt` (`date-time`, nullable, always present in the response).

Computed on read in `toView`:

- null when the portfolio has an `end_date` (it won't run again), when the tradecron holiday calendar isn't initialized, or when the strategy schedule is empty or unparseable (logged once per spec).
- Otherwise `tradecron.New(schedule, tradecron.RegularHours).Next(now)`, formatted as RFC 3339 UTC like the other timestamps. The schedule is the `schedule` field of `strategy_describe_json`, the same source `alert.Checker.loadPortfolio` uses. Parsed `TradeCron` values are cached per spec in a `sync.Map`.

That timestamp is the strategy's next trade time, for example 4:00 PM ET on the last trading day of the month for `@monthend`. It falls on the same date `/prediction` reports. It is not the time of pv-api's 8 PM ET run, which comes after the trade it records.

The tradecron logic moves out of `alert/evaluate.go` into a small shared package, `schedule`, with `NextTrade(spec, now)` and `IsTradeDay(spec, t)`. `alert` and `portfolio` both import it.

## 3. Push notifications

### New package `push`

| File | Contents |
|---|---|
| `push/apns.go` | APNs HTTP/2 client: ES256 provider-token signing via the existing `lestrrat-go/jwx/v3`, and the send call |
| `push/devices.go` | Device store |
| `push/preferences.go` | Preference store |
| `push/state.go` | Per-portfolio push state (last allocation ID, last upcoming-trades date) |
| `push/notifier.go` | `Notifier`: implements `NotifyRunComplete`, enqueues jobs, runs the workers |
| `push/handler.go` | HTTP handlers for `/devices` and `/portfolios/{slug}/notification-preferences` |

No new module dependencies. Go's `net/http` negotiates HTTP/2 over TLS automatically, and jwx v3 is already in `go.mod`.

### Migration 18: devices, preferences, push state

```sql
CREATE TABLE devices (
    token         TEXT PRIMARY KEY CHECK (token ~ '^[0-9a-f]{64,200}$'),
    owner_sub     TEXT NOT NULL,
    platform      TEXT NOT NULL CHECK (platform IN ('ios','ipados','macos')),
    environment   TEXT NOT NULL CHECK (environment IN ('sandbox','production')),
    app_version   TEXT NOT NULL,
    locale        TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_devices_owner ON devices (owner_sub);

CREATE TABLE portfolio_notification_preferences (
    portfolio_id        UUID PRIMARY KEY REFERENCES portfolios(id) ON DELETE CASCADE,
    allocation_changed  BOOLEAN NOT NULL DEFAULT TRUE,
    run_failed          BOOLEAN NOT NULL DEFAULT TRUE,
    upcoming_trades     BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE portfolio_push_state (
    portfolio_id              UUID PRIMARY KEY REFERENCES portfolios(id) ON DELETE CASCADE,
    last_allocation_id        TEXT,
    last_allocation_weights   JSONB,   -- canonical {ticker: whole-percent} map; no amounts
    last_upcoming_trade_date  DATE,
    last_run_succeeded        BOOLEAN,  -- outcome of the last scheduled run the worker processed
    pending_run_id            UUID,     -- set by NotifyRunComplete, cleared by the worker
    pending_success           BOOLEAN,
    pending_at                TIMESTAMPTZ,
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_push_state_pending ON portfolio_push_state (pending_at)
    WHERE pending_run_id IS NOT NULL;
```

The down migration drops all three tables.

Tokens are lowercased before storage. APNs tokens are 32 bytes (64 hex characters) today, but Apple documents them as variable length, so the check allows up to 200.

A missing preferences row means all preferences are on, so existing portfolios need no backfill.

### Device endpoints

**`POST /devices`** takes a `DeviceRegistration` body and returns 200 with the stored `Device`.

- Body fields: `token`, `platform` (`ios` | `ipados` | `macos`), `environment` (`sandbox` | `production`), `appVersion` and `locale`, all required.
- Upserts with `INSERT ... ON CONFLICT (token) DO UPDATE SET owner_sub, platform, environment, app_version, locale, last_seen_at = now()`. A token that belonged to another user moves to the caller, and `created_at` is kept.
- Returns 422 on a malformed token or an enum value outside the list.

**`GET /devices`** returns `Device[]` for the caller, ordered by `last_seen_at` descending.

**`DELETE /devices/{token}`** returns 204.

- Deletes only `WHERE token = $1 AND owner_sub = $2`.
- Returns 404 when the token is absent or owned by someone else, so a caller can't probe other users' tokens.

**Stale devices.** Besides the deletions on APNs rejection, a sweep deletes devices whose `last_seen_at` is more than 90 days old. It runs once at startup and then every 24 hours, whether or not push is configured, since registration works either way. The apps should call `POST /devices` on every launch so that `last_seen_at` stays current for devices in use.

`Device` has the fields `token`, `platform`, `environment`, `appVersion`, `locale`, `createdAt` and `lastSeenAt`, all required and none nullable.

Routes are registered on the existing authenticated `/api/v3` group.

### Preferences: new endpoint (not an extension of alerts)

```
GET   /portfolios/{slug}/notification-preferences  -> NotificationPreferences
PATCH /portfolios/{slug}/notification-preferences  -> NotificationPreferences
```

- `NotificationPreferences` has `allocationChanged`, `runFailed` and `upcomingTrades`, all required, non-nullable booleans.
- The PATCH body is `NotificationPreferencesPatch`: the same three fields, all optional. The update is an upsert that changes only the fields provided and returns the full resulting object.
- GET returns the defaults (all true) when no row exists.
- Returns 404 when the portfolio isn't the caller's.

**Why not extend `portfolio_alerts`:** alerts are email-specific.

- Each alert row is a recipient list plus a cadence (`scheduled_run`/`daily`/`weekly`/`monthly`) plus `last_sent_value` for summary deltas.
- Push preferences are three event toggles delivered to the owner's devices, with no recipients and no cadence.
- Fitting them into `portfolio_alerts` would mean nullable recipients, new frequency values that mean "event kind" rather than "cadence", and per-kind rows the client has to find and create. The alerts API and the email checker would both have to special-case push rows.

A separate resource keeps both models simple, and its shape matches exactly what the app's settings screen needs.

### Run-completion wiring

- `backtest.orchestrator.notifier Notifier` becomes `notifiers []Notifier`, and `WithNotifier(n Notifier)` appends. `cmd/server.go` registers the email `alert.Checker` and, when push is configured, the `push.Notifier`.
- Work is queued in Postgres, not in memory, so it can't be dropped.
  - `push.Notifier.NotifyRunComplete` does one upsert: `pending_run_id`, `pending_success` and `pending_at` on the portfolio's `portfolio_push_state` row.
  - It then does a non-blocking send on a capacity-1 wake channel. If the channel is already full, a wake-up is already queued, so nothing is lost.
  - That single-row write is the only cost on the run path, and the run already makes several writes of the same kind (`MarkReadyTx`, `MarkFailedTx`).
  - If the upsert itself fails, it is logged at **error** level with the portfolio and run IDs. The run still succeeds.
- If a second run completes before the worker gets to the first, the marker is overwritten. That's correct: the worker always evaluates the portfolio's current snapshot, and the latest outcome is the one that counts.
- **Workers** (`push.apns.workers`, default 2) run on the server's root context and stop when it is cancelled. Each one:
  - claims a pending row with `SELECT ... FOR UPDATE SKIP LOCKED ORDER BY pending_at LIMIT 1`, processes it and clears the marker in the same transaction;
  - repeats until no rows are pending;
  - then waits for the wake channel or a 1-minute poll tick.
- **Why this approach:** the 8 PM burst just becomes pending rows, however many portfolios there are. Markers also survive a restart between run completion and the send. It is the "sweep for stale push state" approach, with Postgres as the queue, and there is no in-memory queue size to configure.

### Worker logic per pending row

1. Load the portfolio: `owner_sub`, `name`, `slug`, `snapshot_path` and the describe schedule. Load the preferences (defaults when there's no row). Load the owner's devices.
2. **Failure** (`pending_success == false`): send `runFailed` only when `last_run_succeeded` is true, that is, on the transition from success to failure.
   - A portfolio that stays broken alerts once, not every night.
   - A null `last_run_succeeded` (no recorded outcome yet) doesn't send.
   - The send also needs `runFailed` on and at least one device.
   - Body: "The scheduled update for {name} failed."

   Set `last_run_succeeded = false`. Done.
3. **Success:** set `last_run_succeeded = true`. Open the snapshot and compute `TargetAllocation` and `Prediction`. Within the transaction that claimed the row, do the following:
   - **allocationChanged.** Let `prev = last_allocation_id`.
     - Always store the new ID, whether or not the user has devices or the preference on, so a later device doesn't receive a stale change.
     - Send only when `prev` is non-null, `prev` differs from the new ID, `allocationChanged` is on, and there are devices.
     - A null `prev` (the first scheduled run after this feature ships, or after the portfolio is created) only records the baseline.
     - A `prev` with a different prefix (the first `t1-` ID after the pvbt upgrade) also only records the baseline.
     - Body: "New allocation for {name}: {n} positions change". `n` is the number of tickers added, removed, or whose rounded weight changed against the previous allocation. The previous rounded weights come from `last_allocation_weights`.
   - **upcomingTrades.** Send when all of these hold:
     - The prediction exists.
     - `prediction.date` is the next trading day after today's ET date (from the tradecron market calendar).
     - `prediction.transactions` is non-empty.
     - `last_upcoming_trade_date` differs from `prediction.date`.
     - `upcomingTrades` is on and there are devices.

     Body: "{name} trades {weekday}: {k} orders", for example "trades Tuesday" after a Friday run before a Monday holiday. Then record `prediction.date`. Because the scheduled run fires at 8 PM ET every trading day, the run on the evening before a trade date is the one that sends this. That's "the evening before `nextRunAt`", and `nextRunAt` and `prediction.date` name the same day.

   **Timing:** the `allocationChanged` push arrives around 8 PM ET, after the trade date's close. That's a day behind the backtest, which assumes trades at that close. The app is built around the `upcomingTrades` push the evening before, together with `/prediction`, so users can place orders on the trade date itself. The `allocationChanged` push confirms what happened afterwards.
4. Commit the state and the cleared marker, then send, so a slow APNs call never holds the row lock. If a send fails, the state stays advanced. Re-sending the same notification on the next run is worse than missing one, and the device fetches the allocation when it opens anyway.

### APNs request

- **Host:** `https://api.sandbox.push.apple.com` or `https://api.push.apple.com`, chosen by each device's `environment`. Both can be overridden in config for tests.
- **Path:** `POST /3/device/{token}`
- **Headers:**
  - `authorization: bearer <provider JWT>`. ES256, with `kid` set to the key ID, `iss` to the team ID and `iat`. The token is cached and re-signed every 50 minutes; Apple rejects tokens older than 60 minutes or refreshed more often than every 20.
  - `apns-topic: {bundle_id}`. A single bundle ID works because there is one multiplatform app target for iOS, iPadOS and macOS. If a separate Mac target is ever added, the topic would have to be chosen per device platform (a `bundle_id` per platform in config).
  - `apns-push-type: alert`
  - `apns-priority: 10`
  - `apns-expiration: now + 24h`
  - `apns-collapse-id: {kind}:{slug}`. Apple caps this at 64 bytes; when it would be longer, `{kind}:` + the first 16 hex characters of sha256(slug) are used instead.
- **Payload:** no amounts, no account data.

```json
{
  "aps": {
    "alert": { "title": "Adaptive Momentum", "body": "New allocation for Adaptive Momentum: 4 positions change" },
    "sound": "default",
    "thread-id": "adaptive-momentum-x7k2"
  },
  "kind": "allocationChanged",
  "portfolioSlug": "adaptive-momentum-x7k2",
  "allocationId": "t1-9f2c4e01b7d35a88"
}
```

`allocationId` is included only for the `allocationChanged` and `upcomingTrades` kinds. For `upcomingTrades` it is the current allocation's ID.

**Responses:**

| Status | Action |
|---|---|
| 200 | Log success with `apns-id` |
| 410, or 400 with reason `BadDeviceToken` or `Unregistered` | Delete the device row (`WHERE token = $1`), log it |
| 429 or 5xx | One retry after 2s, then log and drop |
| anything else | Log status and reason, drop |

**Send log:** one zerolog line per device send with `owner_sub`, `portfolio_id`, `kind`, `apns_id`, `status`, `reason`, `environment`, and the last 8 characters of the token (never the whole token). No database table; the existing log pipeline is the place to debug delivery.

### Config

```toml
[push.apns]
key_file        = "/run/secrets/apns_AuthKey.p8"  # PEM .p8 from Apple
key_id          = "ABC123DEFG"
team_id         = "TEAM123456"
bundle_id       = "com.pennyvault.app"
production_host = "https://api.push.apple.com"            # default
sandbox_host    = "https://api.sandbox.push.apple.com"    # default
workers         = 2      # default
```

Environment variables follow the existing viper mapping, for example `PVAPI_PUSH_APNS_KEY_FILE` and `PVAPI_PUSH_APNS_KEY_ID`.

- **None of the four credential keys set:** push is disabled and an info line is logged at startup. No notifier is registered. Device and preference endpoints still work, so the apps behave the same whether push is on or off.
- **Some but not all set, or the key file unreadable or not a valid P-256 key:** startup fails with a clear error. A half-configured push setup would otherwise fail silently forever.

## 4. Auth for native clients

The code needs no change, because validation is issuer + audience + signature + expiry + `sub`. A new test in `api/auth_test.go` mints a token with `azp` set to a second client ID and asserts it is accepted, so a future `azp` check can't sneak in unnoticed.

Auth0 configuration, documented in the README under "Native apps":

1. Create an Application of type **Native**. PKCE is required by default for Native apps.
2. **Production: HTTPS callbacks through Associated Domains.** These can't be hijacked by another app that registers the same URL scheme.
   - In the Native app's *Advanced Settings > Device Settings*, set the Apple Team ID and the App Bundle Identifier. Auth0 then serves the `apple-app-site-association` file for the tenant domain.
   - Add `webcredentials:penny-vault.us.auth0.com` to the app's Associated Domains entitlement.
   - Allowed callback and logout URLs, in Auth0.swift's `useHTTPS()` format:
     - `https://penny-vault.us.auth0.com/ios/{bundleId}/callback`
     - `https://penny-vault.us.auth0.com/macos/{bundleId}/callback`
   - Auth0.swift needs iOS 17.4+ / macOS 14.4+ for HTTPS callbacks.
   - **Development only:** the custom-scheme URLs (`{bundleId}://penny-vault.us.auth0.com/{ios|macos}/{bundleId}/callback`) may be added for builds that lack the entitlement. Keep them off the production allow-list if possible.
3. Request audience `https://api.pennyvault.com/v1`, the same as the SPA.
4. On the API (`https://api.pennyvault.com/v1`), enable **Allow Offline Access**. On the Native app, enable **Refresh Token Rotation**, so the apps can keep sessions alive with `offline_access`.
5. If the tenant restricts which applications may obtain user tokens for the API (the API's *Application Access* settings), authorize the new Native app there.

## OpenAPI changes

- **New paths:**
  - `/portfolios/{slug}/target-allocation` (GET)
  - `/portfolios/{slug}/notification-preferences` (GET, PATCH)
  - `/devices` (GET, POST)
  - `/devices/{token}` (DELETE)
- **New schemas:**
  - `TargetAllocationResponse`, `TargetAllocationItem`, `TargetWeightSource` (enum)
  - `Device`, `DeviceRegistration`, `DevicePlatform` (enum), `DeviceEnvironment` (enum)
  - `NotificationPreferences`, `NotificationPreferencesPatch`
- **New tags:** `Devices`, `Notifications`.
- **Changed:** `Portfolio.nextRunAt` (date-time, nullable).
- **Regenerate:** `go generate ./openapi/...`

## Tests (Ginkgo, matching existing suites)

- **`snapshot`, target allocation** (fixture-built snapshots, as in `snapshot/fixture.go`):
  - With saved targets: weights come from the latest batch with target rows, hold batches included; `cashWeight` is 1 minus the sum; `weightSource` is `target`.
  - Without saved targets: weights come from the latest buy/sell batch's `positions_daily`, not from `holdings`; hold-only batches are ignored; cash is split out; `weightSource` is `postTrade`.
  - Shorts are negative in both paths.
  - `ErrNotFound` when neither source yields a batch.
- **`allocationId`** (for both `t1-` and `p1-`):
  - Identical weights give the same ID.
  - Reordered input gives the same ID.
  - Noise below the rounding step gives the same ID.
  - A weight change of one rounding step gives a new ID.
  - An added ticker gives a new ID.
  - A removed ticker gives a new ID.
  - A changed short sign gives a new ID.
  - The same weights from different sources give different IDs (`t1-` vs `p1-`).
- **`portfolio` handler:** `target-allocation` returns 200 with `runId`/`nextTradeDate`/`name` filled in, 202 while pending, 404 for an unknown portfolio, and 404 when the snapshot has no trade batch.
- **`push` worker** (fake stores, fake APNs via `httptest`):
  - Sends `allocationChanged` only when the ID changes.
  - No send on the first (null-baseline) run, but the baseline is stored.
  - No send when only the ID prefix changed (`p1-` to `t1-`), but the new baseline is stored.
  - No send when the preference is off, but state still advances.
  - `upcomingTrades` sends once per trade date.
  - `runFailed` sends on success to failure, not on failure to failure, and not when there's no recorded outcome. After a success, the next failure sends again.
  - A burst of pending rows larger than the worker count is fully processed; nothing is dropped.
  - A pending marker overwritten by a newer run is processed once, with the newer outcome.
  - A pending row left over from before a restart is picked up by the poll tick.
- **`push` device sweep:** deletes devices idle for more than 90 days and keeps the rest.
- **`push` APNs client:**
  - Deletes the device on 410, on 400 `BadDeviceToken` and on 400 `Unregistered`.
  - Keeps the device on 500, with exactly one retry.
  - Sends the correct headers (topic, collapse-id, push-type) and payload keys.
  - JWT is re-signed after 50 minutes.
- **`push` handlers:**
  - Device upsert moves ownership.
  - DELETE of another user's token returns 404.
  - Preferences GET defaults, and PATCH changes only the given fields.
- **`backtest`:** both notifiers are called for scheduled runs, and none for manual runs.
- **`api/auth`:** a token with a foreign `azp` is accepted.
- **`portfolio` view:** `nextRunAt` is null with an end date or no schedule, and correct for `@monthend`.

## CHANGELOG (Unreleased)

```
### Added
- `GET /portfolios/{slug}/target-allocation` returns the strategy's current target weights and an allocation ID that changes only when the weights do.
- Portfolios include `nextRunAt`, the strategy's next scheduled trade time.
- Push notifications for the native apps: device registration (`/devices`) and per-portfolio preferences (`/portfolios/{slug}/notification-preferences`) for allocation changes, failed runs and upcoming trades.
```

## New config keys

`push.apns.key_file`, `push.apns.key_id`, `push.apns.team_id`, `push.apns.bundle_id`, `push.apns.production_host`, `push.apns.sandbox_host`, `push.apns.workers`

## Resolved decisions

1. **Target weights in the response.** When saved targets exist, `items[].weight` is the strategy's target, not the post-trade weight. Targets are what a device should size orders against, and they carry no whole-share rounding from the backtest's account size.
2. **Rounding step for the post-trade fallback: 1%.** It applies only to snapshots without saved targets.
3. **runFailed fires only on the transition from success to failure**, tracked in `portfolio_push_state.last_run_succeeded`.
4. **Push work is queued in Postgres** (pending markers plus `SKIP LOCKED` workers), so the 8 PM burst can't drop jobs.
