// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

// The engine's working state written through to SQLite (002_working_state.sql),
// read back at start.

import (
	"context"
	"time"
)

// WorkingSession: one V2G session as the engine keeps it.
type WorkingSession struct {
	ID, Device, Conn string
	State            []byte
	Ver              int64
	Ended, Fin       bool
	Updated          time.Time
}

// SaveWorkingSession writes the session (insert or replace).
func (s *Store) SaveWorkingSession(ctx context.Context, w WorkingSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO working_sessions (session_id, device_id, conn_id, state, ver, ended, fin, updated_at)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, now_us())
		ON CONFLICT (session_id) DO UPDATE SET state = ?4, ver = ?5, ended = ?6, fin = ?7, updated_at = now_us()`,
		w.ID, w.Device, w.Conn, string(w.State), w.Ver, w.Ended, w.Fin)
	return err
}

// DeleteWorkingSession forgets an ended session.
func (s *Store) DeleteWorkingSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM working_sessions WHERE session_id = ?`, id)
	return err
}

// WorkingSessions: the sessions written within maxAge, oldest first; older
// rows are deleted (an EV does not wait that long).
func (s *Store) WorkingSessions(ctx context.Context, maxAge time.Duration) ([]WorkingSession, error) {
	cut := time.Now().Add(-maxAge).UnixMicro()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM working_sessions WHERE updated_at < ?`, cut); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, device_id, conn_id, state, ver, ended, fin, updated_at
		FROM working_sessions ORDER BY updated_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkingSession
	for rows.Next() {
		var w WorkingSession
		var st string
		var upd int64
		if err := rows.Scan(&w.ID, &w.Device, &w.Conn, &st, &w.Ver, &w.Ended, &w.Fin, &upd); err != nil {
			return nil, err
		}
		w.State, w.Updated = []byte(st), FromUS(upd)
		out = append(out, w)
	}
	return out, rows.Err()
}

// SaveWorkingDevice writes a device's record (JSON).
func (s *Store) SaveWorkingDevice(ctx context.Context, device string, record []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO working_devices (device_id, record, updated_at) VALUES (?1, ?2, now_us())
		ON CONFLICT (device_id) DO UPDATE SET record = ?2, updated_at = now_us()`, device, string(record))
	return err
}

// WorkingDevices: every device's record.
func (s *Store) WorkingDevices(ctx context.Context) (map[string][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id, record FROM working_devices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var d, r string
		if err := rows.Scan(&d, &r); err != nil {
			return nil, err
		}
		out[d] = []byte(r)
	}
	return out, rows.Err()
}
