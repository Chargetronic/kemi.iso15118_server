-- SPDX-License-Identifier: Apache-2.0
-- Copyright Contributors to the project. See NOTICE.

-- Power model (Imatra ADR-006, schema 004 there; 29.11.2026).
--
-- limits: a limit of 0 is a pause (the 6 A floor was the PWM rule of IEC
-- 61851-1 applied to digital sessions too); a limit may be given in watts
-- (limit_w, converted with the phases of each session), then limit_a is 0.
-- SQLite cannot drop a CHECK: the table is rebuilt with the same rows.
--
-- charging_profiles: the HEMS's schedules, OCPP 2.0.1 Smart Charging
-- (ChargingStationMaxProfile, TxDefaultProfile, TxProfile; stack levels;
-- Absolute / Recurring / Relative). One per (device, id); a new one with
-- the purpose and stack level of another replaces it (OCPP).
--
-- devices.plugged_at: start of the plug-in now (NULL: none), µs.

CREATE TABLE limits_new (
    command_id   INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id    TEXT NOT NULL REFERENCES devices (device_id) ON DELETE CASCADE,
    limit_a      REAL NOT NULL CHECK (limit_a >= 0),
    limit_w      REAL CHECK (limit_w IS NULL OR limit_w >= 0),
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
INSERT INTO limits_new (command_id, device_id, limit_a, starts_at, expires_at, source, created_at, cancelled_at,
                        applied_at, delivered_at, acked_at, ack_via, reaction_ms, priority)
    SELECT command_id, device_id, limit_a, starts_at, expires_at, source, created_at, cancelled_at,
           applied_at, delivered_at, acked_at, ack_via, reaction_ms, priority FROM limits;
DROP TABLE limits;
ALTER TABLE limits_new RENAME TO limits;
CREATE INDEX limits_active ON limits (device_id, priority DESC, command_id DESC) WHERE cancelled_at IS NULL;
CREATE INDEX limits_device_acked ON limits (device_id, acked_at) WHERE acked_at IS NOT NULL;

CREATE TABLE charging_profiles (
    device_id       TEXT NOT NULL REFERENCES devices (device_id) ON DELETE CASCADE,
    profile_id      INTEGER NOT NULL,
    stack_level     INTEGER NOT NULL CHECK (stack_level BETWEEN 0 AND 99),
    purpose         TEXT NOT NULL CHECK (purpose IN ('ChargingStationMaxProfile', 'TxDefaultProfile', 'TxProfile')),
    kind            TEXT NOT NULL CHECK (kind IN ('Absolute', 'Recurring', 'Relative')),
    recurrency_kind TEXT CHECK (recurrency_kind IN ('Daily', 'Weekly')),
    valid_from      INTEGER,
    valid_to        INTEGER,
    schedule        TEXT NOT NULL,
    source          TEXT NOT NULL DEFAULT 'hems',
    created_at      INTEGER NOT NULL DEFAULT (now_us()),
    PRIMARY KEY (device_id, profile_id)
);
CREATE UNIQUE INDEX charging_profiles_slot ON charging_profiles (device_id, purpose, stack_level);

ALTER TABLE devices ADD COLUMN plugged_at INTEGER;
