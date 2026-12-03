// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package projector

// device_live in memory per batch (taken from Imatra, 10.11.2026): the rows
// of the batch's devices are read once, the events change them in memory
// (last writer by event time, the current plug-in only, ADR-001), and each
// changed row is written once, with last_seq and as_of.

import (
	"context"
	"database/sql"
	"time"
)

// liveRow: the device_live columns; times as Unix microseconds.
type liveRow struct {
	online                        sql.NullBool
	cp, mode, v2g, proto          sql.NullString
	limitSrc, powerQ              sql.NullString
	charging                      bool
	plugged, plugDseq, limitUntil sql.NullInt64
	cmd, confirmed, soc, dep      sql.NullInt64
	onlineT, cpT, powerT          sql.NullInt64
	limitA, powerW, eAmount       sql.NullFloat64
	lastSeq                       int64
	asOf                          sql.NullInt64
	dirty                         bool // a column other than last_seq / as_of changed
}

const liveCols = `online, cp, charging, control_mode, plugged_since, plug_dseq, v2g_session_id, protocol,
	limit_a, limit_source, limit_until, command_id, limit_confirmed_at,
	power_w, power_quality, e_amount_wh, soc, departure_time_s,
	online_time, cp_time, power_time, last_seq, NULLIF(as_of, 0)`

// loadLive: the rows of the devices, created if missing.
func loadLive(ctx context.Context, tx *sql.Tx, devs []string) (map[string]*liveRow, error) {
	out := map[string]*liveRow{}
	for _, d := range devs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_live (device_id, as_of) VALUES (?, 0) ON CONFLICT DO NOTHING`, d); err != nil {
			return nil, err
		}
		r := &liveRow{}
		if err := tx.QueryRowContext(ctx, `SELECT `+liveCols+` FROM device_live WHERE device_id = ?`, d).Scan(
			&r.online, &r.cp, &r.charging, &r.mode, &r.plugged, &r.plugDseq, &r.v2g, &r.proto,
			&r.limitA, &r.limitSrc, &r.limitUntil, &r.cmd, &r.confirmed, &r.powerW, &r.powerQ, &r.eAmount, &r.soc, &r.dep,
			&r.onlineT, &r.cpT, &r.powerT, &r.lastSeq, &r.asOf); err != nil {
			return nil, err
		}
		out[d] = r
	}
	return out, nil
}

// saveLive: each touched row once; an unchanged one gets last_seq / as_of only.
func saveLive(ctx context.Context, tx *sql.Tx, live map[string]*liveRow, touched map[string]bool) error {
	for d := range touched {
		r := live[d]
		var err error
		if r.dirty {
			_, err = tx.ExecContext(ctx, `UPDATE device_live SET online = ?, cp = ?, charging = ?, control_mode = ?,
				plugged_since = ?, plug_dseq = ?, v2g_session_id = ?, protocol = ?, limit_a = ?, limit_source = ?,
				limit_until = ?, command_id = ?, limit_confirmed_at = ?, power_w = ?, power_quality = ?, e_amount_wh = ?,
				soc = ?, departure_time_s = ?, online_time = ?, cp_time = ?, power_time = ?, updated_at = now_us(),
				last_seq = ?, as_of = max(as_of, COALESCE(?, as_of))
				WHERE device_id = ?`,
				r.online, r.cp, r.charging, r.mode, r.plugged, r.plugDseq, r.v2g, r.proto, r.limitA, r.limitSrc,
				r.limitUntil, r.cmd, r.confirmed, r.powerW, r.powerQ, r.eAmount, r.soc, r.dep, r.onlineT, r.cpT, r.powerT,
				r.lastSeq, r.asOf, d)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE device_live SET last_seq = ?, as_of = max(as_of, COALESCE(?, as_of))
				WHERE device_id = ?`, r.lastSeq, r.asOf, d)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func micros(t time.Time) sql.NullInt64 { return sql.NullInt64{Int64: t.UnixMicro(), Valid: true} }

// later: the event time t (server's, ADR-003) is not older than the field's (nil = never set).
func later(field sql.NullInt64, t time.Time) bool {
	return !field.Valid || field.Int64 <= t.UnixMicro()
}

// curPlug: an event of the current plug-in, not a late one of an older plug-in.
func (r *liveRow) curPlug(t time.Time) bool {
	return !r.plugged.Valid || r.plugged.Int64 <= t.Add(plugSlack).UnixMicro()
}

func nstr(v any) sql.NullString {
	s, ok := v.(string)
	return sql.NullString{String: s, Valid: ok && s != ""}
}

func nnum(v any) sql.NullFloat64 {
	f, ok := v.(float64)
	return sql.NullFloat64{Float64: f, Valid: ok}
}

func nint(v any) sql.NullInt64 {
	f, ok := v.(float64)
	return sql.NullInt64{Int64: int64(f), Valid: ok}
}

func ntime(v any) sql.NullInt64 {
	s, ok := v.(string)
	if !ok || s == "" {
		return sql.NullInt64{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return sql.NullInt64{}
	}
	return micros(t)
}

// applyLive: what the event changes in the device's row (in memory).
func (r *liveRow) applyLive(e *ev) {
	t, dseq := e.Time, e.DSeq.Int64
	switch e.Type {
	case "device.online", "device.offline":
		if later(r.onlineT, t) {
			r.online, r.onlineT, r.dirty = sql.NullBool{Bool: e.Type == "device.online", Valid: true}, micros(t), true
		}
	case "cp.changed":
		mode, _ := e.Data["mode"].(string)
		pwmSide := mode == "basic" || mode == "transit"
		if later(r.cpT, t) {
			cp := nstr(e.Data["ev"])
			if r.mode.String == "pwm" && r.mode.Valid || pwmSide {
				r.charging = cp.Valid && cp.String == "C"
			}
			r.cp, r.cpT, r.dirty = cp, micros(t), true
		}
	case "power.changed":
		if later(r.powerT, t) {
			r.powerW, r.powerQ, r.powerT, r.dirty = nnum(e.Data["power_w"]), nstr(e.Data["quality"]), micros(t), true
		}
	case "session.started":
		if !r.plugDseq.Valid || r.plugDseq.Int64 < dseq {
			// the plug-in id changed without an unplug (issue #15): the same
			// EV, its V2G session and parameters stay
			_, same := e.Data["supersedes"].(string)
			same = same && r.plugged.Valid
			r.plugged, r.plugDseq = micros(t), sql.NullInt64{Int64: dseq, Valid: true}
			if !same {
				r.mode, r.charging = sql.NullString{String: "pwm", Valid: true}, false
				r.v2g, r.proto, r.eAmount, r.soc, r.dep = sql.NullString{}, sql.NullString{}, sql.NullFloat64{}, sql.NullInt64{}, sql.NullInt64{}
			}
			r.dirty = true
		}
	case "session.ended":
		if !r.plugDseq.Valid || r.plugDseq.Int64 <= dseq {
			r.plugged, r.charging, r.v2g, r.dirty = sql.NullInt64{}, false, sql.NullString{}, true
		}
	case "v2g.started":
		if r.curPlug(t) {
			proto, _ := e.Data["protocol"].(string)
			cm := "iso"
			if proto == "din70121" {
				cm = "din"
			}
			r.v2g, r.proto, r.mode = nstr(e.Session.String), nstr(proto), sql.NullString{String: cm, Valid: true}
			r.dirty = true
		}
	case "v2g.ended":
		if r.curPlug(t) && e.Session.String != "" && r.v2g.Valid && r.v2g.String == e.Session.String {
			r.v2g, r.dirty = sql.NullString{}, true
		}
	case "ev.parameters":
		if r.curPlug(t) {
			if v := nnum(e.Data["e_amount_wh"]); v.Valid {
				r.eAmount = v
			}
			if v := nint(e.Data["soc"]); v.Valid {
				r.soc = v
			}
			if v := nint(e.Data["departure_time_s"]); v.Valid {
				r.dep = v
			}
			r.dirty = true
		}
	case "charging.started", "charging.stopped":
		if r.curPlug(t) {
			r.charging, r.dirty = e.Type == "charging.started", true
		}
	case "limit.changed":
		r.limitA, r.limitSrc, r.limitUntil = nnum(e.Data["limit_a"]), nstr(e.Data["source"]), ntime(e.Data["until"])
		r.cmd, r.confirmed, r.dirty = nint(e.Data["command_id"]), sql.NullInt64{}, true
	case "limit.applied":
		if !e.replay {
			if c := nint(e.Data["command_id"]); c.Valid && r.cmd.Valid && r.cmd.Int64 == c.Int64 {
				r.confirmed, r.dirty = micros(t), true
			}
		}
	}
}
