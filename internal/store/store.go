// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Package store keeps a Kemi instance's devices, commands, journal, event
// feed and read tables in SQLite (one file).
//
// It is Imatra's store (Postgres) with the same methods the engine calls,
// minus group activations. Differences:
//   - times are INTEGER microseconds since the epoch, UTC (us, fromUS);
//   - JSON is TEXT;
//   - Postgres NOTIFY becomes a callback in the same process (Notify): the
//     API and the engine share one store.
//
// One writer at a time (SQLite); WAL lets readers go on meanwhile. For the
// 2-20 devices of a home that is far more than needed.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"

	"github.com/chargetronic/kemi.iso15118_server/internal/secc"
)

//go:embed schema/*.sql
var schemaFS embed.FS

const driver = "kemi_sqlite3"

func init() {
	sql.Register(driver, &sqlite3.SQLiteDriver{ConnectHook: func(c *sqlite3.SQLiteConn) error {
		// now_us(): the time of the statement, microseconds since the epoch
		return c.RegisterFunc("now_us", func() int64 { return time.Now().UnixMicro() }, false)
	}})
}

// Store: one SQLite database.
type Store struct {
	db *sql.DB

	mu     sync.RWMutex
	notify func(channel, payload string)
}

// Open opens (creates) the database file and applies the schema.
func Open(path string) (*Store, error) {
	q := url.Values{}
	q.Set("_journal_mode", "WAL")
	q.Set("_busy_timeout", "10000")
	q.Set("_foreign_keys", "on")
	q.Set("_synchronous", "NORMAL")
	q.Set("_txlock", "immediate") // a transaction takes the write lock at its start: no upgrade deadlocks
	dsn := "file:" + path + "?" + q.Encode()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	s := &Store{db: db}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// DB: the database, for the API and the projector of the same process.
func (s *Store) DB() *sql.DB { return s.db }

// Close the database.
func (s *Store) Close() error { return s.db.Close() }

// OnNotify sets the receiver of change notifications (Imatra: Postgres
// NOTIFY on the channels limits, config, blocked).
func (s *Store) OnNotify(f func(channel, payload string)) {
	s.mu.Lock()
	s.notify = f
	s.mu.Unlock()
}

// Notify a change to the receiver set with OnNotify (none: nothing).
func (s *Store) Notify(channel, payload string) {
	s.mu.RLock()
	f := s.notify
	s.mu.RUnlock()
	if f != nil {
		f(channel, payload)
	}
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL DEFAULT (now_us()))`); err != nil {
		return err
	}
	names, err := fs.Glob(schemaFS, "schema/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		base := strings.TrimPrefix(n, "schema/")
		var one int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE name = ?`, base).Scan(&one)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		body, err := schemaFS.ReadFile(n)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", base, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name) VALUES (?)`, base); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Stats of the connection pool (metrics).
func (s *Store) Stats() sql.DBStats { return s.db.Stats() }

// ---- time ----

// US: t in microseconds since the epoch (the stored form); zero time: 0.
func US(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMicro()
}

// usArg: t as a query argument; zero time: NULL.
func usArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMicro()
}

// FromUS: a stored time back (0: zero time), UTC.
func FromUS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMicro(v).UTC()
}

// NullTime scans a stored time (NULL: Valid false).
type NullTime struct {
	Time  time.Time
	Valid bool
}

func (n *NullTime) Scan(v any) error {
	switch x := v.(type) {
	case nil:
		n.Time, n.Valid = time.Time{}, false
	case int64:
		n.Time, n.Valid = FromUS(x), true
	case float64:
		n.Time, n.Valid = FromUS(int64(x)), true
	default:
		return fmt.Errorf("store: time from %T", v)
	}
	return nil
}

// ---- engine ----

// Session is the engine's view of one V2G session (one TCP connection).
type Session struct {
	ID    string // session id (uuid)
	State *secc.State
	// Ver: version of the state in the working-state store, for the
	// compare-and-set save (ADR-001).
	Ver int64
}

// OpenSession is a session whose EV connection is still up.
type OpenSession struct {
	Device, Conn string
	Session
}

// EnsureDevice registers a device seen on the tunnel. A known one is left alone.
func (s *Store) EnsureDevice(ctx context.Context, device string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO devices (device_id, last_seen_at, online) VALUES (?, now_us(), 1)
		ON CONFLICT (device_id) DO NOTHING`, device)
	return err
}

// Message is one journal row.
type Message struct {
	SessionID                    string
	Conn                         string
	Seq                          uint32
	Direction                    string // ev_to_server | server_to_ev
	Source                       string // device | server
	Type                         string
	EXI                          []byte
	Decoded                      any
	Payload                      int
	Wire                         int
	TEVRx, TUpTx, TSrvRx, TSrvTx int64
	PairID                       *int64
}

func nz(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func (s *Store) AddMessage(ctx context.Context, m *Message) (int64, error) {
	dec, _ := json.Marshal(m.Decoded)
	r, err := s.db.ExecContext(ctx, `
		INSERT INTO messages (session_id, conn_id, seq, direction, source, msg_type, exi, decoded,
		                      payload_bytes, wire_bytes, t_ev_rx, t_up_tx, t_srv_rx, t_srv_tx, pair_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.SessionID, m.Conn, m.Seq, m.Direction, m.Source, m.Type, m.EXI, string(dec),
		m.Payload, m.Wire, nz(m.TEVRx), nz(m.TUpTx), nz(m.TSrvRx), nz(m.TSrvTx), m.PairID)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// AddTrace completes the timing of a response with the device's report.
func (s *Store) AddTrace(ctx context.Context, sessionID string, seq uint32, downRx, evTx int64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE messages SET t_down_rx = ?, t_ev_tx = ?
		WHERE session_id = ? AND seq = ? AND direction = 'server_to_ev'`, nz(downRx), nz(evTx), sessionID, seq)
	return err
}

func (s *Store) latestConfig(ctx context.Context, device string) (int, []byte, error) {
	var raw string
	var rev int
	err := s.db.QueryRowContext(ctx, `
		SELECT version, config FROM device_configs WHERE device_id = ?
		ORDER BY version DESC LIMIT 1`, device).Scan(&rev, &raw)
	return rev, []byte(raw), err
}

// DeviceConfig returns the station configuration of a device: the latest
// version in device_configs, merged over defaults.
func (s *Store) DeviceConfig(ctx context.Context, device string, def secc.Config) (secc.Config, error) {
	_, raw, err := s.latestConfig(ctx, device)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	var wrap struct {
		Station *secc.Config `json:"station"`
	}
	cfg := def
	wrap.Station = &cfg
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return def, err
	}
	return cfg, nil
}

// DeviceSettings merges the "device" section of the latest device
// configuration over def and returns that configuration's version (0: none).
func (s *Store) DeviceSettings(ctx context.Context, device string, def any) (int, error) {
	rev, raw, err := s.latestConfig(ctx, device)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var wrap struct {
		Device any `json:"device"`
	}
	wrap.Device = def
	return rev, json.Unmarshal(raw, &wrap)
}

// PluggedSince: time of the last ev.plugged event, zero if none.
func (s *Store) PluggedSince(ctx context.Context, device string) (time.Time, error) {
	var t NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT max(server_ts) FROM events WHERE device_id = ? AND kind = 'ev.plugged'`, device).Scan(&t)
	return t.Time, err
}

// EventsSince: how many events of a kind the device has since t, and the time of the first.
func (s *Store) EventsSince(ctx context.Context, device, kind string, since time.Time) (int, time.Time, error) {
	var n int
	var t NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*), min(server_ts) FROM events WHERE device_id = ? AND kind = ? AND server_ts >= ?`,
		device, kind, US(since)).Scan(&n, &t)
	return n, t.Time, err
}

// Energy of the device between t0 and now, Wh: the sum of the counter's
// increments in the telemetry (a counter reset adds nothing).
func (s *Store) Energy(ctx context.Context, device string, t0 time.Time) (float64, error) {
	return s.energyBetween(ctx, device, t0, time.Now())
}

func (s *Store) energyBetween(ctx context.Context, device string, t0, t1 time.Time) (float64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e_wh FROM telemetry
		WHERE device_id = ? AND server_ts >= ? AND server_ts <= ? ORDER BY server_ts, id`, device, US(t0), US(t1))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var sum, prev float64
	first := true
	for rows.Next() {
		var e float64
		if err := rows.Scan(&e); err != nil {
			return 0, err
		}
		if !first && e > prev {
			sum += e - prev
		}
		prev, first = e, false
	}
	return sum, rows.Err()
}

func (s *Store) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// LimitDevices: devices with an active limit (their TTL is renewed) or a
// charging profile (their schedule is followed).
func (s *Store) LimitDevices(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT device_id FROM limits
		WHERE cancelled_at IS NULL AND starts_at <= now_us() AND expires_at > now_us()
		UNION SELECT device_id FROM charging_profiles`)
}

func (s *Store) AddEvent(ctx context.Context, device, sessionID, kind string, data any) error {
	raw, _ := json.Marshal(data)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO events (device_id, session_id, kind, data) VALUES (?, NULLIF(?, ''), ?, ?)`,
		device, sessionID, kind, string(raw))
	return err
}

// DeviceExists: the device is known to this instance.
func (s *Store) DeviceExists(ctx context.Context, device string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM devices WHERE device_id = ?`, device).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Limit is the active limit command of a device. LimitA and LimitW both 0:
// a pause.
type Limit struct {
	CommandID int64
	LimitA    float64
	LimitW    float64
	Source    string
	ExpiresAt time.Time
	Applied   bool
	Priority  int
}

// ActiveLimit returns the limit of the device in force now (highest
// priority, then the newest), or nil.
func (s *Store) ActiveLimit(ctx context.Context, device string) (*Limit, error) {
	var l Limit
	var exp int64
	var applied NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT command_id, limit_a, COALESCE(limit_w, 0), source, expires_at, applied_at, priority FROM limits
		WHERE device_id = ? AND cancelled_at IS NULL AND starts_at <= now_us() AND expires_at > now_us()
		ORDER BY priority DESC, command_id DESC LIMIT 1`, device).Scan(&l.CommandID, &l.LimitA, &l.LimitW, &l.Source, &exp, &applied, &l.Priority)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l.ExpiresAt, l.Applied = FromUS(exp), applied.Valid
	return &l, nil
}

// MarkApplied records when a limit first reached the device.
func (s *Store) MarkApplied(ctx context.Context, commandID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE limits SET applied_at = COALESCE(applied_at, now_us()) WHERE command_id = ?`, commandID)
	return err
}

// Presence: one status report of a device (the latest of a batch counts).
type Presence struct {
	Device string
	Online bool
	Status []byte
	At     time.Time
}

// SetPresenceBatch writes the latest presence of many devices in one transaction.
func (s *Store) SetPresenceBatch(ctx context.Context, ps []Presence) error {
	if len(ps) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, p := range ps {
			var st any
			if p.Online {
				st = string(p.Status)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO devices (device_id, last_seen_at, online, status) VALUES (?, ?, ?, ?)
				ON CONFLICT (device_id) DO UPDATE SET last_seen_at = excluded.last_seen_at, online = excluded.online,
				  status = COALESCE(excluded.status, devices.status)`, p.Device, usArg(p.At), p.Online, st); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SetPresence(ctx context.Context, device string, online bool, status []byte) error {
	return s.SetPresenceBatch(ctx, []Presence{{Device: device, Online: online, Status: status, At: time.Now()}})
}

// TelemetryRow is one metering report for AddTelemetryBatch.
type TelemetryRow struct {
	Device, SessionID string
	DeviceUS          int64     // the device's wall clock: diagnostics only (device_ts)
	At                time.Time // arrival at the server: the reading's time (server_ts, ADR-003)
	IA                []float64
	PW, EWh           float64
	Data              []byte
}

// AddTelemetryBatch stores many metering reports in one transaction.
func (s *Store) AddTelemetryBatch(ctx context.Context, rows []TelemetryRow) error {
	if len(rows) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO telemetry (device_id, session_id, device_ts, i_a, p_w, e_wh, data, server_ts)
			VALUES (?, NULLIF(?, ''), ?, ?, ?, ?, ?, COALESCE(?, now_us()))`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, r := range rows {
			ia, _ := json.Marshal(r.IA)
			var dev any
			if r.DeviceUS > 0 {
				dev = r.DeviceUS
			}
			var data any
			if len(r.Data) > 0 {
				data = string(r.Data)
			}
			if _, err := st.ExecContext(ctx, r.Device, r.SessionID, dev, string(ia), r.PW, r.EWh, data, usArg(r.At)); err != nil {
				return err
			}
		}
		return nil
	})
}

// JournalDevices: devices whose V2G messages are journalled in
// JOURNAL_MODE=flag (devices.debug_journal).
func (s *Store) JournalDevices(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT device_id FROM devices WHERE debug_journal`)
}

// BlockedDevices: devices the HEMS blocked or the layer revoked.
func (s *Store) BlockedDevices(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT device_id FROM devices WHERE blocked_at IS NOT NULL ORDER BY device_id`)
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
