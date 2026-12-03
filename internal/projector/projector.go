// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Package projector builds the read tables of the local API from the feed:
//
//	device_live        one row per device: online, CP, charging, limit, power, EV need
//	session_summaries  one row per plug-in (session.started .. session.ended)
//	sessions           one row per digital V2G session
//	device_attributes  recalculated after each plug-in
//
// Taken from Imatra's projector (Postgres, a process of its own) and run
// in Kemi's process on SQLite. It reads the feed by seq from its own
// position (projector_state), one transaction per batch: the tables and the
// position move together, so a restart repeats nothing and loses nothing.
// Order (ADR-001): a device's events are matched by plug-in id (ADR-003)
// and device state is last-writer-by-time, so arrival order does not
// matter. One writer stores the feed (the engine's feed writer), so seq has
// no holes waiting to be filled; a gap in seq (feed retention) is passed.
package projector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const name = "operator"

type ev struct {
	Seq      int64
	ID       string
	Type     string
	Device   sql.NullString
	Session  sql.NullString
	DSeq     sql.NullInt64
	Time     time.Time
	Data     map[string]any
	Recorded time.Time
	skip     bool                // replaced by a newer state report in the same batch
	ended    map[string]bool     // devices whose plug-in ended in the batch
	replay   bool                // an orphan applied again when its plug-in appeared
	live     map[string]*liveRow // device_live rows of the batch, in memory (live.go)
}

// Projector: one per process.
type Projector struct {
	log   *slog.Logger
	db    *sql.DB
	batch int

	Applied atomic.Int64
	LagMs   atomic.Int64

	mu    sync.Mutex
	dirty map[string]bool // devices whose attributes wait for recalculation
}

// New projector over the database.
func New(db *sql.DB, log *slog.Logger) *Projector {
	return &Projector{log: log, db: db, batch: 1000, dirty: map[string]bool{}}
}

// Reset empties the read tables; the next Run replays the feed.
func (p *Projector) Reset(ctx context.Context) error {
	_, err := p.db.ExecContext(ctx, `
		DELETE FROM device_live; DELETE FROM session_summaries; DELETE FROM projector_orphans;
		DELETE FROM sessions; DELETE FROM device_attributes;
		INSERT INTO projector_state (name, cursor) VALUES ('operator', 0)
		  ON CONFLICT (name) DO UPDATE SET cursor = 0, as_of = NULL, updated_at = now_us()`)
	return err
}

// Run follows the feed until ctx ends: a batch whenever wake signals new
// events, at the latest every second.
func (p *Projector) Run(ctx context.Context, wake <-chan struct{}) {
	go p.attributesLoop(ctx)
	for ctx.Err() == nil {
		n, err := p.Step(ctx)
		if err != nil {
			p.log.Error("projector batch", "err", err)
			time.Sleep(2 * time.Second)
			continue
		}
		if n == p.batch {
			continue // more waiting
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(time.Second):
		}
	}
}

func scanEv(rows *sql.Rows) (ev, error) {
	var e ev
	var raw string
	var t, rec int64
	if err := rows.Scan(&e.Seq, &e.ID, &e.Type, &e.Device, &e.Session, &e.DSeq, &t, &raw, &rec); err != nil {
		return e, err
	}
	e.Time, e.Recorded = time.UnixMicro(t).UTC(), time.UnixMicro(rec).UTC()
	_ = json.Unmarshal([]byte(raw), &e.Data)
	if e.Data == nil {
		e.Data = map[string]any{}
	}
	return e, nil
}

const evCols = `seq, id, type, device_id, session_id, dseq, time, data, recorded_at`

// Step applies the next batch; returns how many events.
func (p *Projector) Step(ctx context.Context) (int, error) {
	var cursor int64
	if err := p.db.QueryRowContext(ctx, `SELECT cursor FROM projector_state WHERE name = ?`, name).Scan(&cursor); errors.Is(err, sql.ErrNoRows) {
		if _, err := p.db.ExecContext(ctx, `INSERT INTO projector_state (name) VALUES (?) ON CONFLICT DO NOTHING`, name); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	rows, err := p.db.QueryContext(ctx, `SELECT `+evCols+` FROM domain_events WHERE seq > ? ORDER BY seq LIMIT ?`, cursor, p.batch)
	if err != nil {
		return 0, err
	}
	var batch []ev
	for rows.Next() {
		e, err := scanEv(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(batch) == 0 {
		return 0, nil
	}

	// Device state (CP, power, presence) is last-writer-by-time: of a
	// device's reports of one kind in this batch only the newest can win.
	newest := map[string]int{}
	for i := range batch {
		e := &batch[i]
		if canSkip(e) {
			k := e.Type + "|" + e.Device.String
			if j, ok := newest[k]; !ok || !batch[j].Time.After(e.Time) {
				newest[k] = i
			}
		}
	}
	var part, global []*ev
	for i := range batch {
		e := &batch[i]
		if !e.Device.Valid {
			global = append(global, e)
			continue
		}
		if canSkip(e) && newest[e.Type+"|"+e.Device.String] != i {
			e.skip = true
		}
		part = append(part, e)
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ended, err := p.applyPart(ctx, tx, part)
	if err != nil {
		return 0, err
	}
	for _, e := range global {
		if err := p.apply(ctx, tx, e); err != nil {
			return 0, fmt.Errorf("event %d (%s): %w", e.Seq, e.Type, err)
		}
	}
	last := batch[len(batch)-1]
	lag := time.Since(last.Recorded).Milliseconds()
	if _, err := tx.ExecContext(ctx, `UPDATE projector_state SET cursor = ?, as_of = ?, lag_ms = ?, updated_at = now_us() WHERE name = ?`,
		last.Seq, last.Recorded.UnixMicro(), lag, name); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	// Only now: the attributes read the committed summaries.
	p.mu.Lock()
	for d := range ended {
		p.dirty[d] = true
	}
	p.mu.Unlock()
	p.Applied.Add(int64(len(batch)))
	p.LagMs.Store(lag)
	return len(batch), nil
}

// applyPart: the device events of the batch, in feed order.
func (p *Projector) applyPart(ctx context.Context, tx *sql.Tx, part []*ev) (map[string]bool, error) {
	ended := map[string]bool{}
	if len(part) == 0 {
		return ended, nil
	}
	var devs []string
	seen := map[string]bool{}
	for _, e := range part {
		if !seen[e.Device.String] {
			seen[e.Device.String] = true
			devs = append(devs, e.Device.String)
		}
	}
	live, err := loadLive(ctx, tx, devs)
	if err != nil {
		return nil, err
	}
	done := map[string]int64{}
	for d, r := range live {
		done[d] = r.lastSeq
	}
	lastSeq, asOf := map[string]int64{}, map[string]time.Time{}
	for _, e := range part {
		e.ended, e.live = ended, live
		dev := e.Device.String
		if e.Seq <= done[dev] {
			continue // applied before a restart
		}
		if !e.skip {
			if err := p.apply(ctx, tx, e); err != nil {
				return nil, fmt.Errorf("event %d (%s): %w", e.Seq, e.Type, err)
			}
		}
		lastSeq[dev] = e.Seq
		if e.Recorded.After(asOf[dev]) {
			asOf[dev] = e.Recorded
		}
	}
	touched := map[string]bool{}
	for d, q := range lastSeq {
		if r := live[d]; r != nil {
			r.lastSeq, r.asOf, touched[d] = q, micros(asOf[d]), true
		}
	}
	return ended, saveLive(ctx, tx, live, touched)
}

func str(d map[string]any, k string) any {
	if v, ok := d[k].(string); ok && v != "" {
		return v
	}
	return nil
}

func num(d map[string]any, k string) any {
	if v, ok := d[k].(float64); ok {
		return v
	}
	return nil
}

// slack: events without a plug-in id (a device before 0.3.2) belong to the
// plug-in from slack before its start to slack after its end. With the id
// (ADR-003) no window is used.
const plugSlack = 5 * time.Second

var slackUS = plugSlack.Microseconds()

// secs: whole seconds between two stored times (SQL).
func secs(a, b string) string {
	return `CAST(round((` + a + ` - ` + b + `) / 1000000.0) AS INTEGER)`
}

// plugIn: the summary of the plug-in an event of device dev belongs to; ""
// when it does not exist yet (the event waits as an orphan).
//
//   - plug id given: the summary with that id. None, and the device's open
//     plug-in has an id of another boot (the device's software restarted
//     with the EV plugged in): that plug-in takes the new id.
//   - no id: the time window (slack).
func (p *Projector) plugIn(ctx context.Context, tx *sql.Tx, dev, plug string, t time.Time) (string, error) {
	var id string
	tu := t.UnixMicro()
	if plug == "" {
		err := tx.QueryRowContext(ctx, `SELECT summary_id FROM session_summaries WHERE device_id = ?1
			AND started_at <= ?2 + ?3 AND (ended_at IS NULL OR ended_at >= ?2 - ?3)
			ORDER BY started_at DESC LIMIT 1`, dev, tu, slackUS).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return id, err
	}
	err := tx.QueryRowContext(ctx, `SELECT summary_id FROM session_summaries WHERE device_id = ? AND plug_id = ?`, dev, plug).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	var had string
	err = tx.QueryRowContext(ctx, `SELECT summary_id, COALESCE(plug_id, '') FROM session_summaries
		WHERE device_id = ? AND ended_at IS NULL ORDER BY started_at DESC LIMIT 1`, dev).Scan(&id, &had)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && plugBoot(had) == plugBoot(plug)) {
		return "", nil // same boot: a plug-in not seen yet
	}
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE session_summaries SET plug_id = ? WHERE summary_id = ?`, plug, id)
	return id, err
}

// plugBoot: the boot part of a plug-in id "<boot>-<n>".
func plugBoot(plug string) string {
	if i := strings.LastIndexByte(plug, '-'); i >= 0 {
		return plug[:i]
	}
	return plug
}

// plugScoped: events that belong to a plug-in; one that arrives before its
// plug-in exists waits (projector_orphans) and is applied when it appears.
var plugScoped = map[string]bool{"v2g.started": true, "ev.parameters": true, "charging.started": true,
	"charging.stopped": true, "limit.applied": true}

// orphan: keep the event until its plug-in appears (adopt).
func orphan(ctx context.Context, tx *sql.Tx, e *ev, plug string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO projector_orphans (device_id, seq, time, plug) VALUES (?, ?, ?, NULLIF(?, ''))
		ON CONFLICT DO NOTHING`, e.Device.String, e.Seq, e.Time.UnixMicro(), plug)
	return err
}

func parseTime(v any) any {
	s, _ := v.(string)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMicro()
	}
	return nil
}

// apply one event inside the batch transaction.
func (p *Projector) apply(ctx context.Context, tx *sql.Tx, e *ev) error {
	ex := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	if e.Type == "system.events_gap" {
		// Plug-ins overlapping the interval: their totals may miss events.
		from, to := parseTime(e.Data["from"]), parseTime(e.Data["to"])
		if err := ex(`UPDATE session_summaries SET data_gap = 1, updated_at = now_us()
			WHERE started_at <= ?2 AND (ended_at IS NULL OR ended_at >= ?1)`, from, to); err != nil {
			return err
		}
		// device presence from the devices table, which the engine keeps directly
		return ex(`UPDATE device_live SET online = (SELECT d.online FROM devices d WHERE d.device_id = device_live.device_id),
			online_time = now_us(), updated_at = now_us()`)
	}
	if !e.Device.Valid {
		return nil
	}
	dev, dseq, t := e.Device.String, e.DSeq.Int64, e.Time
	tu := t.UnixMicro()
	plug, _ := e.Data["plug"].(string) // ADR-003; "" from a device before 0.3.2
	// summary: update the plug-in of the event; none yet -> the event waits.
	// ?1 the summary, ?2 the event time, ?3... args
	summary := func(set string, args ...any) error {
		id, err := p.plugIn(ctx, tx, dev, plug, t)
		if err != nil {
			return err
		}
		if id == "" && plug != "" && !e.replay {
			if id, err = p.implicitStart(ctx, tx, e, plug); err != nil {
				return err
			}
		}
		if id == "" {
			if plugScoped[e.Type] && !e.replay {
				return orphan(ctx, tx, e, plug)
			}
			return nil
		}
		return ex(`UPDATE session_summaries SET `+set+`, updated_at = now_us() WHERE summary_id = ?1 AND ?2 IS NOT NULL`,
			append([]any{id, tu}, args...)...)
	}

	if err := p.digital(ctx, tx, e); err != nil {
		return err
	}
	if r := e.live[dev]; r != nil {
		r.applyLive(e)
	}
	switch e.Type {
	case "device.online":
		fw, link := str(e.Data, "fw"), str(e.Data, "link")
		if fw == nil {
			fw = str(e.Data, "firmware")
		}
		return ex(`INSERT INTO device_attributes (device_id, firmware, connectivity) VALUES (?1, ?2, ?3)
			ON CONFLICT (device_id) DO UPDATE SET
			  firmware = COALESCE(?2, firmware), connectivity = COALESCE(?3, connectivity), updated_at = now_us()`, dev, fw, link)
	case "cp.changed":
		cp := str(e.Data, "ev")
		mode, _ := e.Data["mode"].(string)
		pwmSide := mode == "basic" || mode == "transit"
		// Charging on the station PWM (no digital session, or a DIN SoC read
		// handed over to it): the CP is the only sign; C charges, B/A not.
		set := `charging_since = CASE WHEN NOT (mode IS NULL OR mode LIKE '%pwm' OR ?4) THEN charging_since
			  WHEN ?3 = 'C' THEN COALESCE(charging_since, ?2) ELSE NULL END,
			charging_s = charging_s + CASE WHEN (mode IS NULL OR mode LIKE '%pwm' OR ?4) AND ?3 <> 'C' AND charging_since IS NOT NULL
			  THEN max(0, ` + secs("?2", "charging_since") + `) ELSE 0 END`
		if pwmSide {
			// a DIN SoC read handed over to the station PWM: the plug-in goes on in basic charging
			set += `, mode = CASE WHEN mode IS NULL THEN NULL WHEN mode NOT LIKE '%pwm' THEN mode || ' -> pwm' ELSE mode END`
		}
		return summary(set, cp, pwmSide)
	case "session.started":
		// The plug-in opened already by an event of its id (implicitStart,
		// issue #15): this start joins it, the start moves back.
		sid := e.ID
		if plug != "" {
			err := tx.QueryRowContext(ctx, `UPDATE session_summaries SET started_at = min(started_at, ?3),
				  start_dseq = min(start_dseq, ?4), implicit_start = 0,
				  charging_since = CASE WHEN ?5 = 'C' AND (charging_since IS NULL OR charging_since > ?3) AND ended_at IS NULL
				    THEN ?3 ELSE charging_since END, updated_at = now_us()
				WHERE device_id = ?1 AND plug_id = ?2 RETURNING summary_id`, dev, plug, tu, dseq, str(e.Data, "cp")).Scan(&sid)
			if errors.Is(err, sql.ErrNoRows) {
				sid = e.ID
			} else if err != nil {
				return err
			}
		}
		if sid == e.ID {
			// EV plugged in already in C (basic charging at once): charging from the start
			if err := ex(`INSERT INTO session_summaries (summary_id, device_id, start_dseq, started_at, charging_since, plug_id)
				VALUES (?1, ?2, ?3, ?4, CASE WHEN ?5 = 'C' THEN ?4 END, NULLIF(?6, ''))
				ON CONFLICT (summary_id) DO NOTHING`, e.ID, dev, dseq, tu, str(e.Data, "cp"), plug); err != nil {
				return err
			}
		}
		// an older plug-in that never got its end: closed by this one;
		// "superseded" when the device said so (issue #15)
		why := "no unplug seen"
		if str(e.Data, "supersedes") != nil {
			why = "superseded"
		}
		if err := ex(`UPDATE session_summaries SET ended_at = COALESCE(ended_at, ?3), end_reason = COALESCE(end_reason, ?4),
			  updated_at = now_us() WHERE device_id = ?1 AND started_at < ?3 AND ended_at IS NULL AND summary_id <> ?2`,
			dev, sid, tu, why); err != nil {
			return err
		}
		return p.adopt(ctx, tx, dev, plug, t, e.live)
	case "session.ended":
		return p.sessionEnded(ctx, tx, e, plug)
	case "v2g.started":
		proto, _ := e.Data["protocol"].(string)
		return summary(`v2g_sessions = v2g_sessions + 1,
			  mode = CASE WHEN mode IS NULL THEN ?3 WHEN mode LIKE '%' || ?3 THEN mode ELSE mode || ' -> ' || ?3 END`, proto)
	case "ev.parameters":
		ea, soc, dep := num(e.Data, "e_amount_wh"), num(e.Data, "soc"), num(e.Data, "departure_time_s")
		return summary(`has_eamount = has_eamount OR ?3 IS NOT NULL,
			  has_soc = has_soc OR ?4 IS NOT NULL, e_amount_wh = COALESCE(?3, e_amount_wh),
			  soc_start = COALESCE(soc_start, ?4), departure_time_s = COALESCE(?5, departure_time_s)`, ea, soc, dep)
	case "charging.started":
		return summary(`charging_since = COALESCE(charging_since, ?2)`)
	case "charging.stopped":
		return summary(`charging_s = charging_s + CASE WHEN charging_since IS NULL THEN 0
			  ELSE max(0, ` + secs("?2", "charging_since") + `) END, charging_since = NULL`)
	case "limit.changed":
		// The device's confirmation may come before the limit.changed of its
		// command (the ack is written within ms, the limit.changed in the next
		// feed batch): the confirmation is taken from the command itself.
		if r := e.live[dev]; r != nil && r.cmd.Valid && !r.confirmed.Valid {
			var acked sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT acked_at FROM limits WHERE command_id = ? AND device_id = ?`, r.cmd.Int64, dev).Scan(&acked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if acked.Valid {
				r.confirmed, r.dirty = acked, true
			}
		}
		return nil
	case "limit.applied":
		return summary(`limits_applied = limits_applied + 1`)
	}
	return nil
}

// sessionEnded: the end of a plug-in. The end is the arrival, or the start
// plus the plug-in's duration by the device's own count (plugged_ms),
// whichever is earlier; the start moves back to the end minus the duration
// if that is earlier. So a plug-in or unplug report delivered late keeps
// its real span (ADR-003).
func (p *Projector) sessionEnded(ctx context.Context, tx *sql.Tx, e *ev, plug string) error {
	dev, t := e.Device.String, e.Time
	var id string
	if plug == "" {
		err := tx.QueryRowContext(ctx, `SELECT summary_id FROM session_summaries WHERE device_id = ? AND ended_at IS NULL
			AND started_at <= ? ORDER BY started_at DESC LIMIT 1`, dev, t.UnixMicro()+slackUS).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	} else {
		var err error
		if id, err = p.plugIn(ctx, tx, dev, plug, t); err != nil {
			return err
		}
		if id == "" && !e.replay { // its session.started not seen: opened now (issue #15)
			if id, err = p.implicitStart(ctx, tx, e, plug); err != nil {
				return err
			}
		}
		if id == "" { // the unplug handled before its plug-in: waits for it
			if !e.replay {
				return orphan(ctx, tx, e, plug)
			}
			return nil
		}
	}
	var started int64
	if err := tx.QueryRowContext(ctx, `SELECT started_at FROM session_summaries WHERE summary_id = ?`, id).Scan(&started); err != nil {
		return err
	}
	end, d := t.UnixMicro(), int64(0)
	if ms, ok := e.Data["plugged_ms"].(float64); ok {
		d = int64(ms) * 1000
		end = min(end, started+d)
	}
	start := min(started, end-d)
	var dur any = num(e.Data, "duration_s")
	if dur == nil {
		dur = int64(math.Round(float64(end-start) / 1e6))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_summaries SET end_dseq = ?1, ended_at = ?2, started_at = ?3,
		  energy_wh = ?4, energy_quality = ?5, duration_s = ?6, end_reason = ?7, mode = COALESCE(mode, 'pwm'),
		  charging_s = charging_s + CASE WHEN charging_since IS NULL THEN 0 ELSE max(0, `+secs("?2", "charging_since")+`) END,
		  charging_since = NULL, updated_at = now_us()
		WHERE summary_id = ?8`,
		e.DSeq.Int64, end, start, num(e.Data, "energy_wh"), str(e.Data, "energy_quality"), dur, str(e.Data, "reason"), id); err != nil {
		return err
	}
	if e.ended != nil {
		e.ended[dev] = true // attributes: recalculated in the background once this commits
	}
	return nil
}

// implicitStart (issue #15): an event of a plug-in id that no summary has
// and no open plug-in takes opens that plug-in at the time of the event,
// marked implicit_start. A device has one EV connector: the plug-in still
// open that started before ends here, "superseded"; one that started after
// (this event was handled late) ends this one at its start. Events waiting
// for this id are applied to it.
func (p *Projector) implicitStart(ctx context.Context, tx *sql.Tx, e *ev, plug string) (string, error) {
	dev, tu := e.Device.String, e.Time.UnixMicro()
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_summaries (summary_id, device_id, start_dseq, started_at, plug_id, implicit_start)
		VALUES (?, ?, ?, ?, ?, 1) ON CONFLICT (summary_id) DO NOTHING`, e.ID, dev, e.DSeq.Int64, tu, plug); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_summaries SET ended_at = ?3, end_reason = 'superseded', updated_at = now_us()
		WHERE device_id = ?1 AND summary_id <> ?2 AND ended_at IS NULL AND started_at <= ?3`, dev, e.ID, tu); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_summaries SET ended_at = (SELECT min(started_at) FROM session_summaries
		  WHERE device_id = ?1 AND summary_id <> ?2 AND started_at > ?3), end_reason = 'superseded', updated_at = now_us()
		WHERE summary_id = ?2 AND ended_at IS NULL AND EXISTS (SELECT 1 FROM session_summaries
		  WHERE device_id = ?1 AND summary_id <> ?2 AND started_at > ?3)`, dev, e.ID, tu); err != nil {
		return "", err
	}
	p.log.Warn("plug-in opened without its session.started", "device", dev, "plug", plug, "seq", e.Seq, "type", e.Type)
	return e.ID, p.adopt(ctx, tx, dev, plug, e.Time, e.live)
}

// adopt: events of the device that came before their plug-in existed now
// belong to it: those with its plug-in id, or, without ids, those in its
// window (applied to its summary only).
func (p *Projector) adopt(ctx context.Context, tx *sql.Tx, dev, plug string, started time.Time, live map[string]*liveRow) error {
	q, arg := `o.plug = ?2`, any(plug)
	if plug == "" {
		q, arg = `o.plug IS NULL AND o.time >= ?2`, started.UnixMicro()-slackUS
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT e.seq, e.id, e.type, e.device_id, e.session_id, e.dseq, e.time, e.data, e.recorded_at
		FROM projector_orphans o JOIN domain_events e ON e.seq = o.seq
		WHERE o.device_id = ?1 AND `+q+` ORDER BY e.seq`, dev, arg)
	if err != nil {
		return err
	}
	var list []ev
	for rows.Next() {
		e, err := scanEv(rows)
		if err != nil {
			rows.Close()
			return err
		}
		e.replay, e.live = true, live
		list = append(list, e)
	}
	rows.Close()
	for i := range list {
		e := &list[i]
		if err := p.apply(ctx, tx, e); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM projector_orphans WHERE seq = ?`, e.Seq); err != nil {
			return err
		}
	}
	// orphans no plug-in will take
	_, err = tx.ExecContext(ctx, `DELETE FROM projector_orphans WHERE device_id = ? AND time < ?`,
		dev, time.Now().Add(-time.Hour).UnixMicro())
	return err
}

// cp.changed is not collapsed: the CP transitions give the charging time of
// basic (PWM) charging.
var collapsible = map[string]bool{"power.changed": true, "device.online": true, "device.offline": true}

// canSkip: a state report that a newer one in the batch replaces.
func canSkip(e *ev) bool { return collapsible[e.Type] && e.Device.Valid }

// attributesLoop recalculates the attributes of devices whose plug-in
// ended, off the feed's path.
func (p *Projector) attributesLoop(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		p.mu.Lock()
		devs := p.dirty
		p.dirty = map[string]bool{}
		p.mu.Unlock()
		for dev := range devs {
			if err := p.attributes(ctx, dev); err != nil {
				p.log.Warn("attributes", "device", dev, "err", err)
			}
		}
	}
}

// percentile: the smallest value whose cumulative share reaches q
// (percentile_disc), of sorted values.
func percentile(v []int64, q float64) int64 {
	i := int(math.Ceil(q*float64(len(v)))) - 1
	return v[max(0, min(i, len(v)-1))]
}

// attributes: recalculated after each plug-in.
func (p *Projector) attributes(ctx context.Context, dev string) error {
	since := time.Now().Add(-30 * 24 * time.Hour).UnixMicro()
	rows, err := p.db.QueryContext(ctx, `SELECT reaction_ms FROM limits
		WHERE device_id = ? AND acked_at > ? AND reaction_ms IS NOT NULL ORDER BY reaction_ms`, dev, since)
	if err != nil {
		return err
	}
	var rx []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		rx = append(rx, v)
	}
	rows.Close()
	var n, ea, soc int64
	var last sql.NullString
	if err := p.db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(has_eamount), 0), COALESCE(sum(has_soc), 0),
		(SELECT mode FROM session_summaries WHERE device_id = ?1 AND ended_at > ?2 ORDER BY start_dseq DESC LIMIT 1)
		FROM session_summaries WHERE device_id = ?1 AND ended_at > ?2`, dev, since).Scan(&n, &ea, &soc, &last); err != nil {
		return err
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT attrs FROM device_attributes WHERE device_id = ?`, dev).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	attrs := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &attrs)
	for _, k := range []string{"reaction_ms", "sessions_30d", "ev_eamount_ratio", "ev_soc_ratio", "last_mode"} {
		delete(attrs, k)
	}
	if len(rx) > 0 {
		sort.Slice(rx, func(i, j int) bool { return rx[i] < rx[j] })
		attrs["reaction_ms"] = map[string]any{"p50": percentile(rx, 0.5), "p95": percentile(rx, 0.95), "n": len(rx)}
	}
	attrs["sessions_30d"] = n
	if n > 0 {
		attrs["ev_eamount_ratio"] = math.Round(float64(ea)/float64(n)*100) / 100
		attrs["ev_soc_ratio"] = math.Round(float64(soc)/float64(n)*100) / 100
	}
	if last.Valid {
		attrs["last_mode"] = last.String
	}
	b, _ := json.Marshal(attrs)
	if _, err := tx.ExecContext(ctx, `INSERT INTO device_attributes (device_id, attrs) VALUES (?1, ?2)
		ON CONFLICT (device_id) DO UPDATE SET attrs = ?2, updated_at = now_us()`, dev, string(b)); err != nil {
		return err
	}
	return tx.Commit()
}

// digital: the sessions table (one row per digital V2G session) from the
// feed. Idempotent: an event applied again (orphan replay, rebuild) changes
// nothing.
func (p *Projector) digital(ctx context.Context, tx *sql.Tx, e *ev) error {
	dev, tu := e.Device.String, e.Time.UnixMicro()
	ex := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	// plug-in boundaries: a digital session still open is over
	closeOpen := func(why string, before int64) error {
		return ex(`UPDATE sessions SET ended_at = ?2, end_reason = COALESCE(end_reason, ?3), phase = 'Ended', updated_at = now_us()
			WHERE device_id = ?1 AND ended_at IS NULL AND started_at <= ?4`, dev, tu, why, before)
	}
	switch e.Type {
	case "session.started":
		if str(e.Data, "supersedes") != nil {
			return nil // the plug-in id changed, the EV was not unplugged: its V2G session goes on (issue #15)
		}
		// not a session of this plug-in whose first request came before the CP report
		return closeOpen("no end seen", tu-slackUS)
	case "session.ended":
		return closeOpen("EV unplugged", tu)
	}
	sid := e.Session.String
	if !e.Session.Valid || sid == "" {
		return nil
	}
	set := func(cols string, args ...any) error {
		if err := ex(`INSERT INTO sessions (session_id, device_id, started_at) VALUES (?, ?, ?)
			ON CONFLICT (session_id) DO NOTHING`, sid, dev, tu); err != nil {
			return err
		}
		return ex(`UPDATE sessions SET `+cols+`, updated_at = now_us() WHERE session_id = ?1`, append([]any{sid}, args...)...)
	}
	switch e.Type {
	case "v2g.started":
		proto, mode := "", ""
		switch str(e.Data, "protocol") {
		case "iso15118-2":
			proto, mode = "urn:iso:15118:2:2013:MsgDef", "iso15118-2-ac"
		case "din70121":
			proto, mode = "urn:din:70121:2012:MsgDef", "din70121-soc"
		case "iso15118-20":
			proto, mode = "urn:iso:std:iso:15118:-20:AC", "iso15118-20-ac"
		}
		evcc, _ := str(e.Data, "evcc_id").(string)
		return set(`protocol = COALESCE(protocol, NULLIF(?2, '')), mode = COALESCE(mode, NULLIF(?3, '')),
			evcc_id = COALESCE(evcc_id, NULLIF(?4, '')), started_at = min(started_at, ?5),
			phase = CASE WHEN phase IS NULL OR phase LIKE 'Wait%' THEN 'WaitServiceDiscovery' ELSE phase END`,
			proto, mode, evcc, tu)
	case "ev.parameters":
		raw, _ := json.Marshal(e.Data)
		return set(`ev_data = json_patch(COALESCE(ev_data, '{}'), ?2), ev_soc_start = COALESCE(ev_soc_start, ?3)`,
			string(raw), num(e.Data, "soc"))
	case "charging.started":
		return set(`phase = CASE WHEN ended_at IS NULL THEN 'Charging' ELSE phase END`)
	case "charging.stopped":
		return set(`phase = CASE WHEN ended_at IS NULL THEN 'ChargingStopped' ELSE phase END`)
	case "v2g.ended":
		// The session's energy comes with the event (the engine's record of the
		// plug-in); without it (a restart in the middle) from the telemetry.
		reason, _ := str(e.Data, "reason").(string)
		wh := num(e.Data, "energy_wh")
		if wh == nil {
			var start int64
			if err := tx.QueryRowContext(ctx, `SELECT started_at FROM sessions WHERE session_id = ?`, sid).Scan(&start); err == nil {
				v, err := energy(ctx, tx, dev, start, tu+2_000_000)
				if err != nil {
					return err
				}
				wh = math.Round(v*100) / 100
			}
		}
		return set(`ended_at = COALESCE(ended_at, ?2), end_reason = COALESCE(end_reason, NULLIF(?3, '')), phase = 'Ended',
			energy_wh = ?4`, tu, reason, wh)
	}
	return nil
}

// energy of the device between t0 and t1 (µs), Wh: the counter's increments.
func energy(ctx context.Context, tx *sql.Tx, dev string, t0, t1 int64) (float64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e_wh FROM telemetry WHERE device_id = ? AND server_ts >= ? AND server_ts <= ?
		ORDER BY server_ts, id`, dev, t0, t1)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var sum, prev float64
	first := true
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			return 0, err
		}
		if !first && v > prev {
			sum += v - prev
		}
		prev, first = v, false
	}
	return sum, rows.Err()
}
