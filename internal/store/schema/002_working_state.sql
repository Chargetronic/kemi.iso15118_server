-- SPDX-License-Identifier: Apache-2.0
-- Copyright Contributors to the project. See NOTICE.

-- The engine's working state, kept across a restart (28.11.2026): an update
-- of the HEMS or a restart of Kemi must not cut the digital sessions that
-- are running. Imatra keeps it in Valkey (ADR-002); Kemi in memory, written
-- through to these tables on every step (a few writes a second for a home).
--
-- working_sessions  one row per V2G session (one EV connection): the state
--                   machine as JSON, its version, ended / fin as in memory
-- working_devices   the device's record: feed number (dseq), the last meter
--                   reading, the plug-in's energy, the last limit.changed

CREATE TABLE working_sessions (
    session_id TEXT PRIMARY KEY,
    device_id  TEXT NOT NULL,
    conn_id    TEXT NOT NULL,
    state      TEXT NOT NULL,
    ver        INTEGER NOT NULL,
    ended      INTEGER NOT NULL DEFAULT 0,
    fin        INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT (now_us())
);
CREATE INDEX working_sessions_open ON working_sessions (device_id, updated_at) WHERE ended = 0;

CREATE TABLE working_devices (
    device_id  TEXT PRIMARY KEY,
    record     TEXT NOT NULL, -- JSON
    updated_at INTEGER NOT NULL DEFAULT (now_us())
);
