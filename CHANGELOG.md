# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [3.16.0] - 2027-01-01

### Added
- `GET /wealth/percentiles` returns the net worth percentiles of U.S.
  households overall, by age range and by occupation; `GET /wealth/history`
  returns one group's percentiles in every survey since 1989.
- `POST /wealth/rank` returns the percentile a net worth reaches among all
  households, an age range or an occupation.

## [3.15.0] - 2027-01-01

### Added
- `GET /indicators` lists consumer price indexes for food, utilities,
  transportation and other categories, with each one's latest value, 12-month
  change and 3-year average change; `GET /indicators/{series}` adds its
  history.

## [3.14.0] - 2026-12-23

### Added
- `GET /market-hours` returns whether the U.S. stock market is open, when it
  next opens and closes, and each day's session, holidays and early closes
  included.

## [3.13.0] - 2026-12-22

### Added
- `GET /security/{compositeFigi}/prices` and `POST /security/prices` return
  the daily price history of one security or a batch.

## [3.12.0] - 2026-12-20

### Added
- `POST /style` places any list of securities on the style box, as if they
  were a portfolio.
- `expand` on `GET /portfolios/{slug}/style`, `POST /style` and
  `GET /security/{compositeFigi}/analytics` breaks ETFs and mutual funds out
  into what they hold, and `top` limits the list to the largest holdings.
- The same endpoints return the ellipse around the centroid that holds 75% of
  the scored weight; for a single security, only when it is a fund.
- `GET /schwab/callback` sends a Schwab sign-in back to the Penny Vault app when
  iOS doesn't catch the redirect itself.

## [3.11.0] - 2026-12-20

### Added
- `GET /portfolios/{slug}/style` places a portfolio and each of its holdings
  on a value-growth and small-large style box, and
  `GET /portfolios/{slug}/style/history` returns its position every month.
- `GET /security/{compositeFigi}/analytics` returns the month-end history of
  a security's calculated scores, such as its style and size.

## [3.10.0] - 2026-12-18

### Added
- `GET /portfolios/{slug}/securities/returns` returns monthly total returns,
  over the portfolio's whole history, for the securities it has held.

## [3.9.0] - 2026-12-17

### Added
- `GET /markets/{group}` returns calendar-year and year-to-date total
  returns for asset classes, U.S. sectors, countries, bond types,
  commodities and real estate, with the 10-year Treasury yield on the
  asset classes; `GET /markets` lists the groups and how they link.

## [3.8.0] - 2026-12-13

### Added
- `POST /security/fees` returns expense ratios and loads for a batch of
  funds, current, as known on a past date, or as a full history.
- `GET /security/{compositeFigi}/fees` and
  `GET /security/{compositeFigi}/fees/history` return the same for a
  single fund.

## [3.7.0] - 2026-12-11

### Added
- `GET /.well-known/apple-app-site-association` associates the API host with
  the Penny Vault Apple app, so the app can complete broker sign-in.

## [3.6.1] - 2026-12-07

### Fixed
- `GET /strategies` no longer lists a duplicate entry, named after the
  repository, for a strategy whose install once failed.
- The OpenAPI spec names a strategy describe's short code `shortcode`, as the
  API returns it.

## [3.6.0] - 2026-12-06

### Added
- `GET /portfolios/{slug}/target-allocation` returns the weights the strategy
  currently wants held, and an allocation ID that changes only when they do.
- Portfolios include `nextRunAt`, when the strategy next trades.
- `GET /portfolios/{slug}/prediction` returns `targets`, the weights the
  strategy asks for on the next trade date, before whole-share rounding.
- Push notifications for the native apps when a portfolio's allocation
  changes, its scheduled runs start failing, or it trades the next day.
  Devices register at `/devices`; each portfolio's notifications are turned
  on or off at `/portfolios/{slug}/notification-preferences`.

### Fixed
- Alert endpoints return 404 for a portfolio the caller does not own,
  instead of continuing as if it existed.

## [3.5.0] - 2026-12-06

### Added
- `GET /portfolios/{slug}/prediction` returns `portfolioValue` and `cash`, the
  whole portfolio's value and the cash left after the predicted trades.

### Changed
- Upgrade pvbt to v0.15.0.

### Fixed
- Predicted holding weights are a share of the whole portfolio, cash
  included, so a short position no longer inflates the other weights past
  100%.

## [3.4.1] - 2026-12-04

### Fixed
- Portfolio statistics, summary and metrics no longer fail when a metric has
  no value (e.g. Profit Factor before any position is sold); it shows as empty.

## [3.4.0] - 2026-12-03

### Added
- `GET /security?q=` searches securities by ticker or name.

## [3.3.0] - 2026-12-02

### Added
- Strategy parameters report their allowed `choices` and `min`/`max` limits.

### Changed
- Buy-and-hold portfolios upgrade automatically when `holdings` becomes a
  weighted asset list.

### Fixed
- Boolean strategy parameters set to `false` are no longer run as `true`.
- Strategies list their presets, which were always missing.

## [3.2.0] - 2026-12-02

### Added
- `GET /portfolios/{slug}/securities` lists every security a portfolio has
  held, with holding days, average weight while held, and first/last held
  dates.
- `GET /portfolios/{slug}/performance` and `GET /portfolios/{slug}/drawdowns`
  accept a `securities` filter that shows the chosen securities' own return or
  their contribution to portfolio return.
- `GET /portfolios/{slug}/holdings-impact` reports each holding's own return,
  and lists every holding with `top=all`.

### Fixed
- Holdings impact credits profit to the right holdings; purchases were counted
  as gains.
- Holdings impact periods include their first trading day.
- Portfolios can be created with an `initialCash` amount, and their backtests
  start with it instead of always starting with $100,000.

## [3.1.2] - 2026-07-14

### Added
- `GET /portfolios/{slug}/prediction` now includes `annotations`, the
  key/value labels the strategy recorded during the prediction run, in
  recording order (requires a snapshot written by pvbt v0.12.2 or later;
  empty for older snapshots).

### Fixed
- Backtest runs no longer fail with a "read kpis" date-parse error on
  snapshots where pvbt writes `run.start`/`run.end` as full timestamps.

## [3.1.1] - 2026-07-14

### Security
- Replaced the deprecated Docker Engine Go SDK (`github.com/docker/docker`,
  five open advisories, no patched release) with the supported
  `github.com/moby/moby` client and api modules.
- Updated the email-template toolchain past its advisories (mjml 5.4.0
  stable, js-yaml 4.3.0).

## [3.1.0] - 2026-07-14

### Added
- `GET /portfolios/{slug}/prediction` returns the strategy's predicted
  transactions and resulting holdings for its next scheduled trade date
  (requires a snapshot written by pvbt v0.12.0 or later; 404 for older
  snapshots).
- Live progress (`pct`, `step`, `eta`) on `GET /portfolios/{slug}/runs`
  and `GET /portfolios/{slug}/runs/{runId}`, so polling clients can show
  progress without opening the SSE stream.
- `GET /portfolios/{slug}/statistics` now includes CAGR, Calmar, Information
  Ratio, Upside/Downside Capture, Win Rate, and Profit Factor.
- `GET /portfolios/{slug}/trailing-returns` now also returns `portfolio-tax`
  and `benchmark-tax` rows.
- `GET /portfolios/{slug}/metrics` accepts `window=10yr` and exposes
  pvbt's benchmark and after-tax metrics (`BenchmarkTWRR`, `BenchmarkCAGR`,
  `AfterTaxTWRR`, `AfterTaxCAGR`, and the rest of the `Benchmark*` family).
- Periodic orphan-snapshot sweep removes any `<snapshots_dir>/<portfolio_id>/<run_id>.sqlite`
  that no DB row references, plus per-portfolio dirs whose portfolio has
  been deleted. Runs at startup and every `backtest.orphan_gc_interval`
  (default 7d; <0 disables the periodic sweep).

### Changed
- `PortfolioStatistic.value` is nullable. Metrics absent from the snapshot
  return `null` instead of `0`, so clients can distinguish missing from zero.
- `GET /portfolios/{slug}/summary` is now a strict passthrough of pvbt's
  metrics table. Every metric field (`ytdReturn`, `oneYearReturn`,
  `cagrSinceInception`, `sharpe`, `sortino`, `beta`, `alpha`, `stdDev`,
  `maxDrawDown`, `taxCostRatio`, `ulcerIndex`) is nullable, returning
  `null` when pvbt did not emit the value for the snapshot.
- `GET /portfolios/{slug}/trailing-returns` benchmark and after-tax rows
  are now sourced from pvbt rather than recomputed locally. The buy-and-hold
  15% LTCG approximation has been replaced by pvbt's lot-level tax model.
- Default CORS allowlist now includes `https://pennyvault.com` and
  `https://www.pennyvault.com` alongside the localhost dev origins.
- Open-ended portfolios re-run at 8:00 PM America/New_York on NYSE trading
  days only; weekends and market holidays no longer trigger a run.
- `scheduled_run` ("every run") alert emails now fire on the portfolio's
  strategy rebalance days rather than on every calendar-day run.

### Removed
- `PortfolioSummary.benchmarkYtdReturn`. Use
  `GET /portfolios/{slug}/trailing-returns` for benchmark windowed returns.

### Fixed
- Holdings history (`GET /portfolios/{slug}/holdings/history`) now includes
  the cash sleeve (`$CASH`) in each batch's holdings. Previously cash was
  omitted because it never flows through a transaction, so weeks split
  between an asset and cash appeared to hold only the asset, and an all-cash
  week returned no holdings at all.
- Alert emails no longer arrive on weekends or NYSE holidays. The portfolio
  update that triggers them no longer runs on a closed-market day, so no
  update with a spurious one-day return computed off stale data is sent.
- Snapshot reads no longer loop in `recalculating` forever. Each backtest
  run now writes its own snapshot file under
  `<snapshots_dir>/<portfolio_id>/<run_id>.sqlite`, so pruning older runs
  no longer deletes the active snapshot.
- Auto-recompute on a `failed` portfolio now stops after one consecutive
  failed retry (previously every read enqueued a new doomed run); the
  response is `503` with `last_error` in the body. Use `POST
  /portfolios/{slug}/runs` to retry explicitly.
- Snapshot subdirectory is removed when a portfolio is deleted.
- Server restart no longer leaves portfolios stuck recalculating: orphaned
  `queued`/`running` backtest runs are flipped to `failed` at startup, and
  a queue-full `Submit` no longer leaves a phantom `queued` row behind.
- Alert emails render correctly on mobile: the returns grid no longer
  attaches labels to the wrong values when columns stack, and trades-table
  headers and dollar amounts no longer wrap mid-word or mid-number.
- Alert email dates and the "since" label now use US/Eastern, so the run
  date no longer reads as tomorrow for a US reader after late-evening UTC
  rollover and "since Thursday" no longer appears on a Thursday.
- Alert email WTD return now spans the prior week's close, so Monday's
  move is included (previously WTD was anchored at Monday's close, so it
  equaled zero on Monday and omitted Monday from the rest of the week).
- Alert email now shows the benchmark as its own row in the returns grid
  (Portfolio and, e.g., Benchmark (SPY) across Day/WTD/MTD/YTD/1Y) instead
  of the confusing standalone "vs Benchmark" comparison. The benchmark row
  is always populated from the snapshot, so it no longer disappears or
  reads 0% on the first email or after a weekend. On phones the grid flips
  so each row is a window and each column is a series, which fits a narrow
  screen better (Apple Mail / iOS Mail; Gmail's app shows the wide table).
- Alert email returns that round to zero now render as a neutral "0.0%"
  rather than a green "+0.0%", so a flat day isn't shown as a gain.
- Scheduled portfolio runs and their alert emails now fire at 8:00 PM
  US/Eastern regardless of the server's timezone. On a UTC host they were
  firing at 8:00 PM UTC (4:00 PM Eastern, before the market close).
- A manual "Run now" no longer sends an alert email, and no longer counts as
  the day's scheduled run, so it can no longer suppress the evening scheduled
  update or its alert email.

## [3.0.0] - 2026-05-03

A complete rewrite of pv-api on Fiber v3, structured around a strategy
registry, portfolio CRUD, and an asynchronous backtest dispatcher. Almost
nothing from 0.1.0 carries forward; treat this as a new product.

### Added

#### Foundation & infrastructure
- Fiber v3 server scaffold with a Cobra `server` subcommand, zerolog
  structured logging, and `/healthz`.
- Auth0-issued JWT authentication middleware (RS256, JWKS).
- OpenAPI 3.0.3 contract checked into the repo (`openapi/openapi.yaml`);
  Go request/response types generated via `oapi-codegen`.
- Postgres migration harness (`golang-migrate`); schema versioned per
  migration file.
- Multi-arch (amd64 + arm64) Docker image published to Docker Hub on
  every `main` commit.
- Embedded Redoc (`/openapi`), Scalar (`/openapi/scalar`), and Swagger
  UI (`/openapi/swagger`) for API exploration.

#### Strategy registry
- `GET /strategies` and `GET /strategies/{shortCode}` backed by a sync
  goroutine that mirrors `pvbt/library` results into the local registry.
- Two artifact-production modes: host-mode `Install` (clone + `go build`
  → on-disk binary) and Docker-mode `InstallDocker` (clone + `ImageBuild`
  → tagged image, via a narrow `dockercli.Client` wrapper around the
  engine SDK).
- Version pinning via `git ls-remote --tags`; failed installs retry only
  on upstream change (`last_attempted_ver` + `install_error`).
- Daily stats refresher: each installed strategy is backtested and the
  resulting KPIs (`cagr`, `max_drawdown`, `sharpe`, `sortino`,
  `ulcer_index`, `beta`, `alpha`, `std_dev`, `tax_cost_ratio`,
  `one_year_return`, `ytd_return`, `benchmark_ytd_return`) are surfaced
  on the `/strategies` views.

#### Portfolio CRUD + lifecycle
- `POST/GET/PATCH/DELETE /portfolios` and `GET /portfolios/{slug}`
  (config-only).
- Slug generation (FNV-1a + preset-name match); ownership scoping via
  Auth0 sub.
- Optional `startDate`/`endDate` per portfolio; configurable
  `runRetention` (default 2).
- KPI columns surfaced on list/detail (`currentValue`, `ytdReturn`,
  `maxDrawdown`, `sharpe`, `cagrSinceInception`).
- `POST /portfolios/{slug}/upgrade`: bump to a newer strategy version;
  auto-merges parameter changes when compatible, 409s with a diff body
  when not, accepts an explicit `parameters` body for resubmit.
- **Auto-recompute on read:** snapshot-data endpoints return 202 with
  `RecalculatingResponse` when the run database is missing or
  unreadable; the handler opportunistically reuses any in-flight run.
  A partial unique index on `backtest_runs(portfolio_id) WHERE status
  IN ('queued','running')` enforces at-most-one-in-flight at the
  database layer, closing the race window between concurrent reads.

#### Backtests + snapshots
- `backtest.Runner` interface with `HostRunner` and `DockerRunner`
  implementations.
- `POST /portfolios/{slug}/run` async dispatch via a bounded worker
  pool (`Dispatcher`).
- Atomic snapshot writes (tmp + fsync + rename) to
  `<snapshots-dir>/<portfolio-id>.sqlite`.
- Eleven derived-data endpoints: `/summary`, `/drawdowns`,
  `/statistics`, `/metrics`, `/trailing-returns`, `/holdings`,
  `/holdings/{date}`, `/holdings/history`, `/holdings-impact`,
  `/performance`, `/transactions`.
- Per-ticker contribution analysis at `/holdings-impact` across YTD,
  1Y, 3Y, 5Y, and inception with top-N + rest bucket.
- SSE progress stream at `/portfolios/{slug}/runs/{runId}/progress`.
- Run history at `/portfolios/{slug}/runs` and
  `/portfolios/{slug}/runs/{runId}`.
- Automatic prune of old `backtest_runs` rows and their snapshot files
  honoring per-portfolio `run_retention`.

#### Unofficial strategies
- `GET /strategies/describe?cloneUrl=...` clones, builds, and runs
  `describe` against an arbitrary HTTPS GitHub repository without
  persisting anything.
- `POST /portfolios` accepts `strategyCloneUrl` (mutually exclusive
  with `strategyCode`); unofficial portfolios re-clone HEAD on every
  backtest via `EphemeralBuild` / `EphemeralImageBuild`.
- Strict URL allowlist (`^https://github\.com/...$`); bounded
  build/clone via `[strategy].ephemeral_install_timeout`.

#### Scheduler
- In-process scheduler ticks every 60 s, claims due portfolios via
  `SELECT FOR UPDATE SKIP LOCKED`, and dispatches through the same
  worker pool that serves `POST /run`.

#### Alerts + email
- Per-portfolio alert configuration
  (`POST/GET/PATCH/DELETE /portfolios/{slug}/alerts`).
- Mailgun delivery with MJML-compiled HTML templates (success and
  failure variants), benchmark delta, returns grid
  (Day / WTD / MTD / YTD / 1Y), holdings, and trades sourced from the
  transactions table.
- HMAC-SHA256 unsubscribe tokens with a one-click
  `/api/alerts/unsubscribe?token=...` endpoint.
- On-demand summary email at `/portfolios/{slug}/email-summary`.

### Changed
- Upgraded the HTTP framework from Fiber v2 to Fiber v3.
- Schema reset to v1; every 0.1.0 migration was replaced.
- OpenAPI document pinned to 3.0.3 (down from 3.1.0) for client-tooling
  compatibility.

### Removed
- Plaid link-token endpoint (an experimental 0.1.0 feature; not part of
  3.0).
- Legacy mode-based scheduling (`continuous` / `one_shot`); replaced by
  `start_date` / `end_date` columns on portfolios.

## [0.1.0] - 2024-12-14
### Added
- Tests for postgresql schema and functions

[Unreleased]: https://github.com/penny-vault/pv-api/compare/v3.16.0...HEAD
[3.16.0]: https://github.com/penny-vault/pv-api/compare/v3.15.0...v3.16.0
[3.15.0]: https://github.com/penny-vault/pv-api/compare/v3.14.0...v3.15.0
[3.14.0]: https://github.com/penny-vault/pv-api/compare/v3.13.0...v3.14.0
[3.13.0]: https://github.com/penny-vault/pv-api/compare/v3.12.0...v3.13.0
[3.12.0]: https://github.com/penny-vault/pv-api/compare/v3.11.0...v3.12.0
[3.11.0]: https://github.com/penny-vault/pv-api/compare/v3.10.0...v3.11.0
[3.10.0]: https://github.com/penny-vault/pv-api/compare/v3.9.0...v3.10.0
[3.9.0]: https://github.com/penny-vault/pv-api/compare/v3.8.0...v3.9.0
[3.8.0]: https://github.com/penny-vault/pv-api/compare/v3.7.0...v3.8.0
[3.7.0]: https://github.com/penny-vault/pv-api/compare/v3.6.1...v3.7.0
[3.6.1]: https://github.com/penny-vault/pv-api/compare/v3.6.0...v3.6.1
[3.6.0]: https://github.com/penny-vault/pv-api/compare/v3.5.0...v3.6.0
[3.5.0]: https://github.com/penny-vault/pv-api/compare/v3.4.1...v3.5.0
[3.4.1]: https://github.com/penny-vault/pv-api/compare/v3.4.0...v3.4.1
[3.4.0]: https://github.com/penny-vault/pv-api/compare/v3.3.0...v3.4.0
[3.3.0]: https://github.com/penny-vault/pv-api/compare/v3.2.0...v3.3.0
[3.2.0]: https://github.com/penny-vault/pv-api/compare/v3.1.2...v3.2.0
[3.1.2]: https://github.com/penny-vault/pv-api/compare/v3.1.1...v3.1.2
[3.1.1]: https://github.com/penny-vault/pv-api/compare/v3.1.0...v3.1.1
[3.1.0]: https://github.com/penny-vault/pv-api/compare/v3.0.0...v3.1.0
[3.0.0]: https://github.com/penny-vault/pv-api/compare/v0.1.0...v3.0.0
[0.1.0]: https://github.com/penny-vault/pv-api/releases/tag/v0.1.0
