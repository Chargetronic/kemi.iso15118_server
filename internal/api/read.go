// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

// Reading: devices, plug-in sessions, the feed, debug.
//
// Data: the read tables the projector fills (device_live,
// session_summaries, device_attributes, sessions). Lists are keyset-paged:
// pass next_cursor back as cursor until it is null.

import (
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed schema/events.v1.json
var eventsSchema []byte

const liveCols = `l.online, l.cp, l.charging, l.control_mode, l.plugged_since, l.v2g_session_id, l.protocol,
	l.limit_a, l.limit_source, l.limit_until, l.command_id, l.limit_confirmed_at, l.power_w,
	l.power_quality, l.e_amount_wh, l.soc, l.departure_time_s, NULLIF(l.as_of, 0)`

type live struct {
	online, charging                           sql.NullBool
	cp, mode, v2g, proto, lsrc, pq             sql.NullString
	plugged, luntil, cmd, conf, soc, dep, asOf sql.NullInt64
	limitA, powerW, eAmount                    sql.NullFloat64
}

func (l *live) dest() []any {
	return []any{&l.online, &l.cp, &l.charging, &l.mode, &l.plugged, &l.v2g, &l.proto, &l.limitA, &l.lsrc, &l.luntil,
		&l.cmd, &l.conf, &l.powerW, &l.pq, &l.eAmount, &l.soc, &l.dep, &l.asOf}
}

func (l *live) json() map[string]any {
	return map[string]any{"online": nbool(l.online), "cp": nstr(l.cp), "charging": l.charging.Valid && l.charging.Bool,
		"control_mode": nstr(l.mode), "plugged_since": ts(l.plugged), "v2g_session_id": nstr(l.v2g),
		"protocol": nstr(l.proto), "limit_a": nnum(l.limitA), "limit_source": nstr(l.lsrc), "limit_until": ts(l.luntil),
		"command_id": nint(l.cmd), "limit_confirmed_at": ts(l.conf), "power_w": nnum(l.powerW),
		"power_quality": nstr(l.pq), "e_amount_wh": nnum(l.eAmount), "soc": nint(l.soc),
		"departure_time_s": nint(l.dep), "as_of": ts(l.asOf)}
}

func boolQ(r *http.Request, k string) (*bool, error) {
	v := r.URL.Query().Get(k)
	if v == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, errf(422, k+": true or false")
	}
	return &b, nil
}

func limitQ(r *http.Request, def, hi int) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > hi {
		return 0, errf(422, "limit: 1.."+strconv.Itoa(hi))
	}
	return n, nil
}

func (s *Server) devices(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	where, args := []string{"d.device_id > ?"}, []any{q.Get("cursor")}
	for _, c := range []struct{ k, col string }{{"online", "l.online"}, {"charging", "l.charging"}} {
		b, err := boolQ(r, c.k)
		if err != nil {
			return err
		}
		if b != nil {
			where, args = append(where, c.col+" = ?"), append(args, *b)
		}
	}
	if b, err := boolQ(r, "blocked"); err != nil {
		return err
	} else if b != nil {
		if *b {
			where = append(where, "d.blocked_at IS NOT NULL")
		} else {
			where = append(where, "d.blocked_at IS NULL")
		}
	}
	if m := q.Get("mode"); m != "" {
		if m != "iso" && m != "din" && m != "pwm" {
			return errf(422, "mode: iso, din or pwm")
		}
		where, args = append(where, "l.control_mode = ?"), append(args, m)
	}
	if t := q.Get("type"); t != "" {
		where, args = append(where, "d.device_type = ?"), append(args, t)
	}
	switch b := q.Get("binding"); b {
	case "":
	case "none":
		where = append(where, "d.bind_state IS NULL")
	case "bound", "unbound", "revoked":
		where, args = append(where, "d.bind_state = ?"), append(args, b)
	default:
		return errf(422, "binding: bound, unbound, revoked or none")
	}
	limit, err := limitQ(r, 1000, 1000)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT d.device_id, `+liveCols+`, a.firmware, a.connectivity, a.attrs,
		  d.lat, d.lon, d.blocked_at, d.bind_state, d.device_type, d.binding_ver, d.last_seen_at, d.rules
		FROM devices d LEFT JOIN device_live l USING (device_id) LEFT JOIN device_attributes a USING (device_id)
		WHERE `+strings.Join(where, " AND ")+` ORDER BY d.device_id LIMIT ?`, append(args, limit)...) // #nosec G202: constant fragments
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var (
			id                 string
			l                  live
			fw, link, attrs    sql.NullString
			lat, lon           sql.NullFloat64
			blocked, ver, seen sql.NullInt64
			bind, typ, rules   sql.NullString
		)
		dest := append([]any{&id}, l.dest()...)
		dest = append(dest, &fw, &link, &attrs, &lat, &lon, &blocked, &bind, &typ, &ver, &seen, &rules)
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		d := l.json()
		d["device_id"], d["blocked"], d["binding"], d["binding_ver"], d["type"] = id, blocked.Valid, nstr(bind), nint(ver), nstr(typ)
		d["rules"] = orEmpty(njson(rules))
		d["connected_ever"] = seen.Valid
		d["location"] = nil
		if lat.Valid && lon.Valid {
			d["location"] = map[string]any{"lat": lat.Float64, "lon": lon.Float64}
		}
		at := map[string]any{"firmware": nstr(fw), "connectivity": nstr(link)}
		if m, ok := njson(attrs).(map[string]any); ok {
			for k, v := range m {
				at[k] = v
			}
		}
		d["attributes"] = at
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var next any
	if len(out) == limit {
		next = out[len(out)-1]["device_id"]
	}
	if out == nil {
		out = []map[string]any{}
	}
	s.lag(r, w)
	writeJSON(w, 200, map[string]any{"devices": out, "next_cursor": next})
	return nil
}

func orEmpty(v any) any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

// device: one device: live state, attributes, limit in force, metering, the
// EV plugged in now, the running digital session, and the power estimate.
func (s *Server) device(w http.ResponseWriter, r *http.Request) error {
	device := r.PathValue("id")
	ctx := r.Context()
	if err := s.known(r, device); err != nil {
		return err
	}
	out := map[string]any{"device_id": device}
	var l live
	err := s.db.QueryRowContext(ctx, `SELECT `+liveCols+` FROM device_live l WHERE l.device_id = ?`, device).Scan(l.dest()...)
	var lv map[string]any
	if err == nil {
		lv = l.json()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	out["live"], out["as_of"] = lv, nil
	if lv != nil {
		out["as_of"] = lv["as_of"]
	}
	var fw, link, attrs sql.NullString
	var aUpd sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT firmware, connectivity, attrs, updated_at FROM device_attributes WHERE device_id = ?`,
		device).Scan(&fw, &link, &attrs, &aUpd)
	out["attributes"] = nil
	if err == nil {
		at := map[string]any{"firmware": nstr(fw), "connectivity": nstr(link), "updated_at": ts(aUpd)}
		if m, ok := njson(attrs).(map[string]any); ok {
			for k, v := range m {
				at[k] = v
			}
		}
		out["attributes"] = at
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var (
		lat, lon                           sql.NullFloat64
		bind, typ, tz, rules, blockedWhy   sql.NullString
		ver, bound, unbound, seen, blocked sql.NullInt64
		online                             bool
	)
	if err := s.db.QueryRowContext(ctx, `SELECT lat, lon, bind_state, binding_ver, device_type, bound_at, unbound_at, bound_tz,
		  last_seen_at, rules, online, blocked_at, blocked_reason FROM devices WHERE device_id = ?`, device).Scan(
		&lat, &lon, &bind, &ver, &typ, &bound, &unbound, &tz, &seen, &rules, &online, &blocked, &blockedWhy); err != nil {
		return err
	}
	out["online"] = online
	out["location"] = nil
	if lat.Valid && lon.Valid {
		out["location"] = map[string]any{"lat": lat.Float64, "lon": lon.Float64}
	}
	out["registry"] = map[string]any{"state": nstr(bind), "binding_ver": nint(ver), "type": nstr(typ), "bound_at": ts(bound),
		"unbound_at": ts(unbound), "tz": nstr(tz), "rules": orEmpty(njson(rules))}
	out["connected_ever"] = seen.Valid
	out["last_seen_at"] = ts(seen)
	out["blocked"] = nil
	if blocked.Valid {
		out["blocked"] = map[string]any{"at": ts(blocked), "reason": nstr(blockedWhy)}
	}
	// the last SoC an EV told
	var soc sql.NullFloat64
	var socAt sql.NullInt64
	var socMode sql.NullString
	out["last_soc"] = nil
	if err := s.db.QueryRowContext(ctx, `SELECT ev_soc_start, ended_at, mode FROM sessions WHERE device_id = ?
		AND ev_soc_start IS NOT NULL ORDER BY started_at DESC LIMIT 1`, device).Scan(&soc, &socAt, &socMode); err == nil {
		out["last_soc"] = map[string]any{"soc": soc.Float64, "at": ts(socAt), "source": nstr(socMode)}
	}
	// static station limit (settings, rules, the device's rating; a limit
	// above it is refused) and what holds the EV now: the lower of it and the
	// station's own PWM (ADR-006)
	ce, _, err := s.ceiling(r, device)
	station, _ := ce["ceiling_a"].(float64) // the estimate: what holds the EV now
	if err != nil {
		return err
	}
	for k, v := range ce {
		out[k] = v
	}
	limit, err := s.active(r, device)
	if err != nil {
		return err
	}
	out["limit"] = limit
	// device metering: current by phase (clamps), power and energy at the nominal voltage
	var ia string
	var pw float64
	var mAt int64
	out["metering"] = nil
	if err := s.db.QueryRowContext(ctx, `SELECT i_a, p_w, server_ts FROM telemetry WHERE device_id = ?
		ORDER BY server_ts DESC LIMIT 1`, device).Scan(&ia, &pw, &mAt); err == nil {
		var cur []float64
		_ = json.Unmarshal([]byte(ia), &cur)
		out["metering"] = map[string]any{"i_a": cur, "p_w": pw, "at": ts(sql.NullInt64{Int64: mAt, Valid: true})}
	}
	// the EV plugged in now: since when and the energy it has taken
	out["charge"] = nil
	var plugAt sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT max(server_ts) FROM events WHERE device_id = ? AND kind = 'ev.plugged'`,
		device).Scan(&plugAt); err == nil && plugAt.Valid {
		var later int
		_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE device_id = ? AND kind = 'ev.unplugged' AND server_ts > ?`,
			device, plugAt.Int64).Scan(&later)
		if later == 0 {
			wh, err := s.st.Energy(ctx, device, time.UnixMicro(plugAt.Int64))
			if err != nil {
				return err
			}
			out["charge"] = map[string]any{"plugged_at": ts(plugAt), "energy_wh": round(wh, 1)}
		}
	}
	// the running digital session
	out["session"] = nil
	var sid string
	var phase, evData sql.NullString
	var sStart int64
	evMax := 0.0
	if err := s.db.QueryRowContext(ctx, `SELECT session_id, phase, ev_data, started_at FROM sessions WHERE device_id = ?
		AND ended_at IS NULL ORDER BY started_at DESC LIMIT 1`, device).Scan(&sid, &phase, &evData, &sStart); err == nil {
		ev := njson(evData)
		out["session"] = map[string]any{"session_id": sid, "phase": nstr(phase), "ev": ev,
			"started_at": ts(sql.NullInt64{Int64: sStart, Valid: true})}
		if m, ok := ev.(map[string]any); ok {
			evMax, _ = m["ev_max_power_w"].(float64)
		}
	}
	out["power_estimate"] = s.estimate(r, device, lv, limit, station, evMax)
	s.lag(r, w)
	writeJSON(w, 200, out)
	return nil
}

// estimate: the power the device can be expected to draw now, W, and what it
// rests on: the current Kemi allows (the limit in force or the station's)
// x nominal voltage x phases, lowered by what the EV says it can take; 0
// when no EV is plugged in or it is not charging.
func (s *Server) estimate(r *http.Request, device string, lv map[string]any, limit map[string]any, station, evMax float64) map[string]any {
	if lv == nil || lv["plugged_since"] == nil {
		return map[string]any{"w": 0, "basis": "no EV plugged in"}
	}
	if c, _ := lv["charging"].(bool); !c {
		return map[string]any{"w": 0, "basis": "EV plugged in, not charging"}
	}
	a, basis := station, "station limit"
	if limit != nil {
		if la, ok := limit["limit_a"].(float64); ok && la < a {
			a, basis = la, "limit in force"
		}
	}
	phases := s.stationPhases(r, device)
	wv := a * s.def.NominalVoltageV * float64(phases)
	if evMax > 0 && evMax < wv {
		wv, basis = evMax, "EV maximum power"
	}
	return map[string]any{"w": round(wv, 0), "basis": basis, "current_a": a, "phases": phases,
		"nominal_voltage_v": s.def.NominalVoltageV}
}

const summaryCols = `summary_id, device_id, started_at, ended_at, mode, v2g_sessions, has_eamount, has_soc, e_amount_wh,
	soc_start, departure_time_s, charging_s, limits_applied, energy_wh, energy_quality, duration_s, end_reason,
	implicit_start, data_gap, updated_at`

func scanSummary(sc interface{ Scan(...any) error }) (map[string]any, int64, error) {
	var (
		id, dev                      string
		start                        int64
		end, soc, dep, dur, upd      sql.NullInt64
		mode, quality, reason        sql.NullString
		v2g, chg, lim                int64
		hasEA, hasSoC, implicit, gap bool
		ea, wh                       sql.NullFloat64
	)
	if err := sc.Scan(&id, &dev, &start, &end, &mode, &v2g, &hasEA, &hasSoC, &ea, &soc, &dep, &chg, &lim, &wh, &quality,
		&dur, &reason, &implicit, &gap, &upd); err != nil {
		return nil, 0, err
	}
	return map[string]any{"summary_id": id, "device_id": dev, "started_at": ts(sql.NullInt64{Int64: start, Valid: true}),
		"ended_at": ts(end), "mode": nstr(mode), "v2g_sessions": v2g, "has_eamount": hasEA, "has_soc": hasSoC,
		"e_amount_wh": nnum(ea), "soc_start": nint(soc), "departure_time_s": nint(dep), "charging_s": chg,
		"limits_applied": lim, "energy_wh": nnum(wh), "energy_quality": nstr(quality), "duration_s": nint(dur),
		"end_reason": nstr(reason), "implicit_start": implicit, "data_gap": gap, "updated_at": ts(upd)}, start, nil
}

func timeQ(r *http.Request, k string) (int64, bool, error) {
	v := r.URL.Query().Get(k)
	if v == "" {
		return 0, false, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return 0, false, errf(422, k+": an ISO 8601 time with offset")
	}
	return t.UnixMicro(), true, nil
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var where []string
	var args []any
	if d := q.Get("device"); d != "" {
		where, args = append(where, "device_id = ?"), append(args, d)
	}
	if t, ok, err := timeQ(r, "from"); err != nil {
		return err
	} else if ok {
		where, args = append(where, "started_at >= ?"), append(args, t)
	}
	if t, ok, err := timeQ(r, "to"); err != nil {
		return err
	} else if ok {
		where, args = append(where, "started_at < ?"), append(args, t)
	}
	if b, err := boolQ(r, "open"); err != nil {
		return err
	} else if b != nil {
		if *b {
			where = append(where, "ended_at IS NULL")
		} else {
			where = append(where, "ended_at IS NOT NULL")
		}
	}
	if c := q.Get("cursor"); c != "" {
		raw, err := base64.URLEncoding.DecodeString(c)
		t, id, ok := strings.Cut(string(raw), "|")
		n, err2 := strconv.ParseInt(t, 10, 64)
		if err != nil || !ok || err2 != nil {
			return errf(422, "bad cursor")
		}
		where, args = append(where, "(started_at, summary_id) < (?, ?)"), append(args, n, id)
	}
	limit, err := limitQ(r, 1000, 1000)
	if err != nil {
		return err
	}
	cond := ""
	if len(where) > 0 {
		cond = "WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT `+summaryCols+` FROM session_summaries `+cond+`
		ORDER BY started_at DESC, summary_id DESC LIMIT ?`, append(args, limit)...) // #nosec G202: constant fragments
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	var lastStart int64
	for rows.Next() {
		m, st, err := scanSummary(rows)
		if err != nil {
			return err
		}
		out, lastStart = append(out, m), st
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var next any
	if len(out) == limit {
		next = base64.URLEncoding.EncodeToString([]byte(strconv.FormatInt(lastStart, 10) + "|" + out[len(out)-1]["summary_id"].(string)))
	}
	s.lag(r, w)
	writeJSON(w, 200, map[string]any{"sessions": out, "next_cursor": next})
	return nil
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) error {
	m, _, err := scanSummary(s.db.QueryRowContext(r.Context(), `SELECT `+summaryCols+` FROM session_summaries WHERE summary_id = ?`,
		r.PathValue("id")))
	if errors.Is(err, sql.ErrNoRows) {
		return errf(404, "no such session")
	}
	if err != nil {
		return err
	}
	s.lag(r, w)
	writeJSON(w, 200, m)
	return nil
}

// feed: /v1/events by cursor (the last seq the HEMS has). Order within a
// device: dseq (ADR-001). One writer stores the feed in order, so no event
// becomes visible before an earlier one.
func (s *Server) feed(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	cursor := int64(0)
	if c := q.Get("cursor"); c != "" {
		n, err := strconv.ParseInt(c, 10, 64)
		if err != nil || n < 0 {
			return errf(422, "cursor: the last seq")
		}
		cursor = n
	}
	limit, err := limitQ(r, 500, 1000)
	if err != nil {
		return err
	}
	where, args := []string{"seq > ?"}, []any{cursor}
	if d := q.Get("device"); d != "" {
		where, args = append(where, "device_id = ?"), append(args, d)
	}
	var ors []string
	for _, t := range strings.Split(q.Get("types"), ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if p, ok := strings.CutSuffix(t, "*"); ok {
			ors, args = append(ors, "substr(type, 1, ?) = ?"), append(args, len(p), p)
		} else {
			ors, args = append(ors, "type = ?"), append(args, t)
		}
	}
	if len(ors) > 0 {
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT seq, id, type, schema_ver, device_id, session_id, dseq, time, data, recorded_at
		FROM domain_events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq LIMIT ?`, append(args, limit)...) // #nosec G202: constant fragments
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	next := cursor
	for rows.Next() {
		var (
			seq, ver, t, rec int64
			id, typ, data    string
			dev, sid         sql.NullString
			dseq             sql.NullInt64
		)
		if err := rows.Scan(&seq, &id, &typ, &ver, &dev, &sid, &dseq, &t, &data, &rec); err != nil {
			return err
		}
		var d any
		_ = json.Unmarshal([]byte(data), &d)
		out = append(out, map[string]any{"seq": seq, "id": id, "type": typ, "schema_ver": ver, "device_id": nstr(dev),
			"session_id": nstr(sid), "dseq": nint(dseq), "time": ts(sql.NullInt64{Int64: t, Valid: true}), "data": d,
			"recorded_at": ts(sql.NullInt64{Int64: rec, Valid: true})})
		next = seq
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("X-Data-Lag-Ms", "0") // the feed is stored by the process itself
	writeJSON(w, 200, map[string]any{"events": out, "next_cursor": next, "data_lag_ms": 0})
	return nil
}

func (s *Server) schema(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Content-Type", "application/json")
	_, err := w.Write(eventsSchema)
	return err
}

func (s *Server) debugMessages(w http.ResponseWriter, r *http.Request) error {
	sid := r.PathValue("id")
	limit, err := limitQ(r, 500, 5000)
	if err != nil {
		return err
	}
	var dev sql.NullString
	if err := s.db.QueryRowContext(r.Context(), `SELECT device_id FROM sessions WHERE session_id = ?`, sid).Scan(&dev); errors.Is(err, sql.ErrNoRows) {
		return errf(404, "no such digital session")
	} else if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT seq, direction, source, msg_type, decoded, payload_bytes, device_ts, server_ts
		FROM messages WHERE session_id = ? ORDER BY id LIMIT ?`, sid, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			seq, size, devTs, srvTs sql.NullInt64
			dir, src, typ, dec      sql.NullString
		)
		if err := rows.Scan(&seq, &dir, &src, &typ, &dec, &size, &devTs, &srvTs); err != nil {
			return err
		}
		out = append(out, map[string]any{"seq": nint(seq), "direction": nstr(dir), "source": nstr(src), "msg_type": nstr(typ),
			"decoded": njson(dec), "payload_bytes": nint(size), "device_ts": ts(devTs), "server_ts": ts(srvTs)})
	}
	var note any
	if len(out) == 0 {
		note = "empty: the full journal is off for this device (JOURNAL_MODE, debug flag)"
	}
	writeJSON(w, 200, map[string]any{"session_id": sid, "device_id": nstr(dev), "journal": note, "messages": out})
	return rows.Err()
}

// system: this Kemi: edition, the registry of the service layer as it
// arrived over the bridge, the state of the read tables.
func (s *Server) system(w http.ResponseWriter, r *http.Request) error {
	bound, maxVer, unknown, err := s.st.RegistryStats(r.Context())
	if err != nil {
		return err
	}
	var regAt sql.NullInt64
	_ = s.db.QueryRowContext(r.Context(), `SELECT max(registry_at) FROM devices`).Scan(&regAt)
	settings := map[string]any{}
	rows, err := s.db.QueryContext(r.Context(), `SELECT name, value FROM settings ORDER BY name`)
	if err == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				settings[k] = v
			}
		}
		rows.Close()
	}
	health := map[string]string{}
	if s.ready != nil {
		health = s.ready()
	}
	writeJSON(w, 200, map[string]any{"edition": Edition, "health": health, "settings": settings,
		"registry":      map[string]any{"bound": bound, "max_binding_ver": maxVer, "not_in_registry": unknown, "last_message_at": ts(regAt)},
		"tables_lag_ms": tablesLag(r.Context(), s.db)})
	return nil
}
