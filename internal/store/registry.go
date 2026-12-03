// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"
)

// RegistryEntry: one message of the service layer's device registry
// (registry/dev/<id>, retained). Unknown fields are ignored by the caller.
type RegistryEntry struct {
	V          int      `json:"v"`
	Device     string   `json:"device_id"`
	State      string   `json:"state"` // bound | unbound | revoked
	Type       string   `json:"type"`
	Lat        *float64 `json:"lat"`
	Lon        *float64 `json:"lon"`
	BindingVer int64    `json:"binding_ver"`
	At         string   `json:"at"`
	TZ         string   `json:"tz"`
	// Rules: the device's business rules (internal/rules), the whole set as
	// the layer gives it; absent: the stored set stays.
	Rules json.RawMessage `json:"rules,omitempty"`
}

func round3(p *float64) any {
	if p == nil {
		return nil
	}
	return math.Round(*p*1000) / 1000
}

// ApplyRegistry stores the entry if its binding_ver is greater than the one
// stored; prev is the state before ("" when the device was not in the
// registry). applied=false: a repeat, a late message or one already seen.
func (s *Store) ApplyRegistry(ctx context.Context, e RegistryEntry, at time.Time) (applied bool, prev string, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var p sql.NullString
		var ver int64
		switch err := tx.QueryRowContext(ctx, `SELECT bind_state, binding_ver FROM devices WHERE device_id = ?`, e.Device).Scan(&p, &ver); {
		case err == sql.ErrNoRows:
			ver = -1
		case err != nil:
			return err
		}
		if ver >= e.BindingVer {
			return nil
		}
		var loc, bound, unbound any
		if e.Lat != nil {
			loc = US(at)
		}
		if e.State == "bound" {
			bound = US(at)
		} else {
			unbound = US(at)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO devices (device_id, online, bind_state, binding_ver, device_type, lat, lon, location_at,
			                     bound_at, unbound_at, bound_tz, registry_at, rules)
			VALUES (?1, 0, ?2, ?3, NULLIF(?4, ''), ?5, ?6, ?7, ?8, ?9, NULLIF(?10, ''), now_us(), COALESCE(?11, '{}'))
			ON CONFLICT (device_id) DO UPDATE SET
			  bind_state = excluded.bind_state, binding_ver = excluded.binding_ver,
			  device_type = COALESCE(excluded.device_type, devices.device_type),
			  lat = COALESCE(excluded.lat, devices.lat), lon = COALESCE(excluded.lon, devices.lon),
			  location_at = COALESCE(excluded.location_at, devices.location_at),
			  bound_at = COALESCE(excluded.bound_at, devices.bound_at),
			  unbound_at = CASE WHEN excluded.bind_state = 'bound' THEN NULL ELSE excluded.unbound_at END,
			  bound_tz = COALESCE(excluded.bound_tz, devices.bound_tz), registry_at = now_us(),
			  rules = CASE WHEN ?11 IS NULL THEN devices.rules ELSE ?11 END`,
			e.Device, e.State, e.BindingVer, e.Type, round3(e.Lat), round3(e.Lon), loc, bound, unbound, e.TZ, rulesArg(e.Rules)); err != nil {
			return err
		}
		applied, prev = true, p.String
		return nil
	})
	return applied, prev, err
}

// CancelLimits ends every limit of the device in force: it left this HEMS.
func (s *Store) CancelLimits(ctx context.Context, device string) (int64, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE limits SET cancelled_at = now_us()
		WHERE device_id = ? AND cancelled_at IS NULL AND expires_at > now_us()`, device)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	if n > 0 {
		s.Notify("limits", device)
	}
	return n, nil
}

// RevokeDevice: the layer revoked the device: the same barrier as a local block.
func (s *Store) RevokeDevice(ctx context.Context, device string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET blocked_at = COALESCE(blocked_at, now_us()),
		blocked_reason = COALESCE(blocked_reason, 'revoked by the service layer'), blocked_by = COALESCE(blocked_by, 'layer')
		WHERE device_id = ?`, device)
	if err == nil {
		s.Notify("blocked", device)
	}
	return err
}

// RegistryStats: devices bound, the greatest binding_ver, devices with no
// registry entry (admitted by their certificate alone).
func (s *Store) RegistryStats(ctx context.Context) (bound int64, maxVer int64, unknown int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE bind_state = 'bound'),
		COALESCE(max(binding_ver), 0), count(*) FILTER (WHERE bind_state IS NULL)
		FROM devices`).Scan(&bound, &maxVer, &unknown)
	return
}

// UnrevokeDevice: bound again after a revocation: the layer's block goes (a
// block set through the API stays).
func (s *Store) UnrevokeDevice(ctx context.Context, device string) error {
	r, err := s.db.ExecContext(ctx, `UPDATE devices SET blocked_at = NULL, blocked_reason = NULL, blocked_by = NULL
		WHERE device_id = ? AND blocked_by = 'layer'`, device)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n > 0 {
		s.Notify("blocked", device)
	}
	return nil
}

// rulesArg: the rules object as a query argument (nil: none given).
func rulesArg(b json.RawMessage) any {
	var m map[string]json.RawMessage
	if len(b) == 0 || json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	return string(b)
}

// DeviceRules: the device's business rules as stored ({} when none).
func (s *Store) DeviceRules(ctx context.Context, device string) ([]byte, error) {
	var b string
	err := s.db.QueryRowContext(ctx, `SELECT rules FROM devices WHERE device_id = ?`, device).Scan(&b)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return []byte(b), err
}

// NotifyConfig: the device's settings or rules changed; the engine reads
// them again (channel "config", as a change from the API).
func (s *Store) NotifyConfig(_ context.Context, device string) error {
	s.Notify("config", device)
	return nil
}

// AddSupplyLimit: a window of charging at limitA for the device's own
// battery (rule "supply"). Priority 0: any other limit in force wins.
func (s *Store) AddSupplyLimit(ctx context.Context, device string, limitA float64, d time.Duration) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO limits (device_id, limit_a, expires_at, source, priority)
		VALUES (?, ?, ?, 'device_supply', 0)`, device, limitA, time.Now().Add(d).UnixMicro())
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err == nil {
		s.Notify("limits", device)
	}
	return id, err
}

// PluggedIdle: the EV is plugged in and draws no current (read tables).
func (s *Store) PluggedIdle(ctx context.Context, device string) (bool, error) {
	var idle bool
	err := s.db.QueryRowContext(ctx, `SELECT plugged_since IS NOT NULL AND NOT COALESCE(charging, 0)
		FROM device_live WHERE device_id = ?`, device).Scan(&idle)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return idle, err
}
