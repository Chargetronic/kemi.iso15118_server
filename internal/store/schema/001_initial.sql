-- SPDX-License-Identifier: Apache-2.0
-- Copyright Contributors to the project. See NOTICE.

-- Schema of one Kemi instance (SQLite), first release. Derived from Imatra's
-- api/migrations 001-003 (Postgres) without group activations, the relay and
-- the Valkey-specific parts.
--
-- Times are INTEGER: microseconds since the Unix epoch, UTC (now_us() is a
-- function the store registers on every connection). JSON is TEXT.
--
-- devices, device_configs     devices and their settings
-- limits                      HEMS limits per device (the API) and the
--                             device's own supply windows
-- events, messages, telemetry the twin journal, V2G journal, metering
-- domain_events               the event feed (/v1/events)
-- device_live, session_summaries, sessions, device_attributes,
-- projector_state, projector_orphans
--                             read tables, built from the feed in-process
-- api_keys, audit_log         local API keys and the audit of control calls
--
-- Registry of the service layer (devices.bind_state ... registry_at): as in
-- Imatra; the messages arrive in Kemi's broker over the MQTT bridge.

CREATE TABLE devices (
    device_id      TEXT PRIMARY KEY,
    description    TEXT,
    created_at     INTEGER NOT NULL DEFAULT (now_us()),
    last_seen_at   INTEGER,
    online         INTEGER NOT NULL DEFAULT 0,
    status         TEXT,
    debug_journal  INTEGER NOT NULL DEFAULT 0,
    event_seq      INTEGER NOT NULL DEFAULT 0,
    lat            REAL CHECK (lat IS NULL OR (lat >= -90 AND lat <= 90)),
    lon            REAL CHECK (lon IS NULL OR (lon >= -180 AND lon <= 180)),
    location_at    INTEGER,
    blocked_at     INTEGER,
    blocked_reason TEXT,
    blocked_by     TEXT,
    rules          TEXT NOT NULL DEFAULT '{}',
    bind_state     TEXT CHECK (bind_state IS NULL OR bind_state IN ('bound', 'unbound', 'revoked')),
    binding_ver    INTEGER NOT NULL DEFAULT 0,
    device_type    TEXT,
    bound_at       INTEGER,
    unbound_at     INTEGER,
    bound_tz       TEXT,
    registry_at    INTEGER
);
CREATE INDEX devices_blocked ON devices (device_id) WHERE blocked_at IS NOT NULL;
CREATE INDEX devices_bind_state ON devices (bind_state);

CREATE TABLE device_configs (
    device_id  TEXT NOT NULL REFERENCES devices (device_id) ON DELETE CASCADE,
    version    INTEGER NOT NULL,
    config     TEXT NOT NULL,
    created_at INTEGER NOT NULL DEFAULT (now_us()),
    created_by TEXT,
    note       TEXT,
    PRIMARY KEY (device_id, version)
);

CREATE TABLE limits (
    command_id   INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id    TEXT NOT NULL REFERENCES devices (device_id) ON DELETE CASCADE,
    limit_a      REAL NOT NULL CHECK (limit_a >= 6),
    starts_at    INTEGER NOT NULL DEFAULT (now_us()),
    expires_at   INTEGER NOT NULL,
    source       TEXT NOT NULL,
    created_at   INTEGER NOT NULL DEFAULT (now_us()),
    cancelled_at INTEGER,
    applied_at   INTEGER,
    delivered_at INTEGER,
    acked_at     INTEGER,
    ack_via      TEXT,
    reaction_ms  INTEGER,
    priority     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX limits_active ON limits (device_id, priority DESC, command_id DESC) WHERE cancelled_at IS NULL;
CREATE INDEX limits_device_acked ON limits (device_id, acked_at) WHERE acked_at IS NOT NULL;

CREATE TABLE events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  TEXT REFERENCES devices (device_id),
    session_id TEXT,
    kind       TEXT NOT NULL,
    data       TEXT,
    device_ts  INTEGER,
    server_ts  INTEGER NOT NULL DEFAULT (now_us())
);
CREATE INDEX events_device_kind ON events (device_id, kind, server_ts DESC);
CREATE INDEX events_time ON events (server_ts);

CREATE TABLE messages (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id    TEXT,
    seq           INTEGER,
    direction     TEXT NOT NULL CHECK (direction IN ('ev_to_server', 'server_to_ev')),
    source        TEXT NOT NULL,
    msg_type      TEXT,
    exi           BLOB,
    decoded       TEXT,
    payload_bytes INTEGER,
    wire_bytes    INTEGER,
    device_ts     INTEGER,
    server_ts     INTEGER NOT NULL DEFAULT (now_us()),
    conn_id       TEXT,
    t_ev_rx       INTEGER,
    t_up_tx       INTEGER,
    t_srv_rx      INTEGER,
    t_srv_tx      INTEGER,
    t_down_rx     INTEGER,
    t_ev_tx       INTEGER,
    pair_id       INTEGER
);
CREATE INDEX messages_seq ON messages (session_id, seq);
CREATE INDEX messages_time ON messages (server_ts);

CREATE TABLE telemetry (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  TEXT NOT NULL REFERENCES devices (device_id) ON DELETE CASCADE,
    session_id TEXT,
    device_ts  INTEGER,
    server_ts  INTEGER NOT NULL DEFAULT (now_us()),
    i_a        TEXT NOT NULL, -- JSON array of the phase currents, A
    p_w        REAL NOT NULL,
    e_wh       REAL NOT NULL,
    data       TEXT
);
CREATE INDEX telemetry_device_ts ON telemetry (device_id, server_ts DESC);
CREATE INDEX telemetry_time ON telemetry (server_ts);

CREATE TABLE domain_events (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    id          TEXT NOT NULL UNIQUE,
    type        TEXT NOT NULL,
    schema_ver  INTEGER NOT NULL DEFAULT 1,
    device_id   TEXT,
    session_id  TEXT,
    dseq        INTEGER,
    time        INTEGER NOT NULL,
    data        TEXT NOT NULL DEFAULT '{}',
    recorded_at INTEGER NOT NULL DEFAULT (now_us())
);
CREATE INDEX domain_events_device ON domain_events (device_id, dseq);
CREATE INDEX domain_events_recorded ON domain_events (recorded_at);
CREATE INDEX domain_events_type ON domain_events (type, seq);

CREATE TABLE device_live (
    device_id          TEXT PRIMARY KEY,
    online             INTEGER,
    cp                 TEXT,
    charging           INTEGER NOT NULL DEFAULT 0,
    control_mode       TEXT,
    plugged_since      INTEGER,
    plug_dseq          INTEGER,
    v2g_session_id     TEXT,
    protocol           TEXT,
    limit_a            REAL,
    limit_source       TEXT,
    limit_until        INTEGER,
    command_id         INTEGER,
    limit_confirmed_at INTEGER,
    power_w            REAL,
    power_quality      TEXT,
    e_amount_wh        REAL,
    soc                INTEGER,
    departure_time_s   INTEGER,
    online_time        INTEGER,
    cp_time            INTEGER,
    power_time         INTEGER,
    as_of              INTEGER NOT NULL,
    last_seq           INTEGER NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL DEFAULT (now_us())
);

CREATE TABLE session_summaries (
    summary_id       TEXT PRIMARY KEY,
    device_id        TEXT NOT NULL,
    start_dseq       INTEGER NOT NULL,
    end_dseq         INTEGER,
    started_at       INTEGER NOT NULL,
    ended_at         INTEGER,
    mode             TEXT,
    v2g_sessions     INTEGER NOT NULL DEFAULT 0,
    has_eamount      INTEGER NOT NULL DEFAULT 0,
    has_soc          INTEGER NOT NULL DEFAULT 0,
    e_amount_wh      REAL,
    soc_start        INTEGER,
    departure_time_s INTEGER,
    charging_s       INTEGER NOT NULL DEFAULT 0,
    limits_applied   INTEGER NOT NULL DEFAULT 0,
    energy_wh        REAL,
    energy_quality   TEXT,
    duration_s       INTEGER,
    end_reason       TEXT,
    data_gap         INTEGER NOT NULL DEFAULT 0,
    charging_since   INTEGER,
    updated_at       INTEGER NOT NULL DEFAULT (now_us()),
    plug_id          TEXT,
    implicit_start   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX session_summaries_device ON session_summaries (device_id, start_dseq DESC);
CREATE INDEX session_summaries_plug ON session_summaries (device_id, plug_id) WHERE plug_id IS NOT NULL;
CREATE INDEX session_summaries_time ON session_summaries (started_at DESC);

CREATE TABLE sessions (
    session_id            TEXT PRIMARY KEY,
    device_id             TEXT,
    started_at            INTEGER NOT NULL DEFAULT (now_us()),
    ended_at              INTEGER,
    mode                  TEXT,
    end_reason            TEXT,
    evcc_id               TEXT,
    ev_soc_start          REAL,
    ev_params_start       TEXT,
    device_config_version INTEGER,
    energy_wh             REAL,
    conn_id               TEXT,
    protocol              TEXT,
    v2g_session_id        TEXT,
    phase                 TEXT,
    engine_state          TEXT,
    ev_data               TEXT,
    updated_at            INTEGER NOT NULL DEFAULT (now_us()),
    hot_ver               INTEGER
);
CREATE INDEX sessions_open ON sessions (device_id, started_at DESC) WHERE ended_at IS NULL;
CREATE INDEX sessions_started ON sessions (started_at DESC);

CREATE TABLE device_attributes (
    device_id    TEXT PRIMARY KEY,
    firmware     TEXT,
    connectivity TEXT,
    attrs        TEXT NOT NULL DEFAULT '{}',
    updated_at   INTEGER NOT NULL DEFAULT (now_us())
);

CREATE TABLE projector_state (
    name       TEXT PRIMARY KEY,
    cursor     INTEGER NOT NULL DEFAULT 0,
    as_of      INTEGER,
    lag_ms     INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT (now_us())
);

CREATE TABLE projector_orphans (
    device_id TEXT NOT NULL,
    seq       INTEGER PRIMARY KEY,
    time      INTEGER NOT NULL,
    plug      TEXT
);
CREATE INDEX projector_orphans_device ON projector_orphans (device_id, time);

CREATE TABLE api_keys (
    key_id       INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT NOT NULL UNIQUE,
    prefix       TEXT NOT NULL,
    hash         BLOB NOT NULL UNIQUE,
    rights       TEXT NOT NULL, -- comma-separated: read, control, debug
    source       TEXT NOT NULL DEFAULT 'cli',
    created_at   INTEGER NOT NULL DEFAULT (now_us()),
    revoked_at   INTEGER,
    last_used_at INTEGER
);

CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    at         INTEGER NOT NULL DEFAULT (now_us()),
    key_name   TEXT NOT NULL,
    action     TEXT NOT NULL,
    device_id  TEXT,
    command_id INTEGER,
    request    TEXT,
    status     INTEGER NOT NULL
);
CREATE INDEX audit_log_at ON audit_log (at DESC);
CREATE INDEX audit_log_device ON audit_log (device_id, at DESC);

-- Kemi's own settings (the connection code, the state of the bridge).
CREATE TABLE settings (
    name       TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at INTEGER NOT NULL DEFAULT (now_us())
);
