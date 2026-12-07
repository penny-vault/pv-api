-- APNs device tokens registered by the native apps. A token belongs to the
-- user who last registered it; re-registering from another account moves it.
CREATE TABLE devices (
    token         TEXT PRIMARY KEY CHECK (token ~ '^[0-9a-f]{64,200}$'),
    owner_sub     TEXT NOT NULL,
    platform      TEXT NOT NULL CHECK (platform IN ('ios', 'ipados', 'macos')),
    environment   TEXT NOT NULL CHECK (environment IN ('sandbox', 'production')),
    app_version   TEXT NOT NULL,
    locale        TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_devices_owner ON devices (owner_sub);
CREATE INDEX idx_devices_last_seen ON devices (last_seen_at);

-- Per-portfolio push preferences. A missing row means every kind is on.
CREATE TABLE portfolio_notification_preferences (
    portfolio_id        UUID PRIMARY KEY REFERENCES portfolios(id) ON DELETE CASCADE,
    allocation_changed  BOOLEAN NOT NULL DEFAULT TRUE,
    run_failed          BOOLEAN NOT NULL DEFAULT TRUE,
    upcoming_trades     BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- What the push worker last saw for a portfolio, plus the pending marker run
-- completion leaves for the worker to claim.
CREATE TABLE portfolio_push_state (
    portfolio_id              UUID PRIMARY KEY REFERENCES portfolios(id) ON DELETE CASCADE,
    last_allocation_id        TEXT,
    last_allocation_weights   JSONB,
    last_upcoming_trade_date  DATE,
    last_run_succeeded        BOOLEAN,
    pending_run_id            UUID,
    pending_success           BOOLEAN,
    pending_at                TIMESTAMPTZ,
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_push_state_pending ON portfolio_push_state (pending_at)
    WHERE pending_run_id IS NOT NULL;
