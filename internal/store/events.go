// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

// The event feed (domain_events), the twin timeline (events), command
// confirmations and history retention.
//
// Imatra: the engine writes the feed to a Valkey stream and a relay moves it
// to Postgres. Kemi: the engine's feed writer inserts it here directly, in
// the same process; seq follows commit order by construction (one writer).

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// DomainRow is one feed entry as stored.
type DomainRow struct {
	ID        string
	Type      string
	SchemaVer int
	Device    string
	SessionID string
	DSeq      int64
	Time      time.Time
	Data      json.RawMessage
}

// InsertDomainEvents stores a batch in order; entries already there (same
// id) are skipped. Returns how many were new.
func (s *Store) InsertDomainEvents(ctx context.Context, rows []DomainRow) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	var added int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `
			INSERT INTO domain_events (id, type, schema_ver, device_id, session_id, dseq, time, data)
			VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, 0), ?, ?)
			ON CONFLICT (id) DO NOTHING`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, r := range rows {
			data := string(r.Data)
			if data == "" {
				data = "{}"
			}
			ver := r.SchemaVer
			if ver == 0 {
				ver = 1
			}
			res, err := st.ExecContext(ctx, r.ID, r.Type, ver, r.Device, r.SessionID, r.DSeq, US(r.Time), data)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			added += n
		}
		return nil
	})
	return added, err
}

// PurgeDomainEvents keeps the feed to days.
func (s *Store) PurgeDomainEvents(ctx context.Context, days int) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM domain_events WHERE recorded_at < ?`,
		time.Now().Add(-time.Duration(days)*24*time.Hour).UnixMicro())
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// historyTables: tables kept to a retention period, with their time column.
var historyTables = map[string]string{"telemetry": "server_ts", "events": "server_ts", "messages": "server_ts"}

// PurgeHistory deletes rows of a history table (telemetry, events, messages)
// older than days, in batches of batch rows. Returns the rows deleted.
func (s *Store) PurgeHistory(ctx context.Context, table string, days, batch int) (int64, error) {
	col, ok := historyTables[table]
	if !ok {
		return 0, fmt.Errorf("purge: %q is not a history table", table)
	}
	before := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMicro()
	q := `DELETE FROM ` + table + ` WHERE rowid IN (SELECT rowid FROM ` + table + ` WHERE ` + col + ` < ? LIMIT ?)` // #nosec G202: fixed list above
	var total int64
	for ctx.Err() == nil {
		r, err := s.db.ExecContext(ctx, q, before, batch)
		if err != nil {
			return total, err
		}
		n, _ := r.RowsAffected()
		total += n
		if n < int64(batch) {
			break
		}
	}
	return total, ctx.Err()
}

// NewID: a random UUID (v4).
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// EventRow: one row of the twin timeline (table events), for batched writes.
type EventRow struct {
	Device, SessionID, Kind string
	Data                    any
	At                      time.Time
}

// AddEvents writes twin events in one transaction (server_ts is the time
// they happened, not the flush).
func (s *Store) AddEvents(ctx context.Context, rows []EventRow) error {
	if len(rows) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO events (device_id, session_id, kind, data, server_ts)
			VALUES (?, NULLIF(?, ''), ?, ?, COALESCE(?, now_us()))`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, r := range rows {
			raw, _ := json.Marshal(r.Data)
			if _, err := st.ExecContext(ctx, r.Device, r.SessionID, r.Kind, string(raw), usArg(r.At)); err != nil {
				return err
			}
		}
		return nil
	})
}

// MarkAppliedBatch: commands sent (MarkApplied for many, with their times).
func (s *Store) MarkAppliedBatch(ctx context.Context, ids []int64, at []time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for i, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE limits SET applied_at = CASE
				WHEN applied_at IS NULL OR applied_at > ? THEN ? ELSE applied_at END WHERE command_id = ?`,
				US(at[i]), US(at[i]), id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Ack: a device confirmation, for AckCommands.
type Ack struct {
	CommandID int64
	Device    string
	Via       string    // loop | pwm | cp_report
	Applied   bool      // installed / applied; false: held (the device has it)
	At        time.Time // when its ack reached the server (ADR-003)
	Plug      string    // plug-in id the device was in
	AppliedA  *float64  // power: the current the device actually applied
}

// Confirmed: the first confirmation of a command (rule 4 of ADR-001).
type Confirmed struct {
	CommandID  int64
	Device     string
	Via        string
	ReactionMs int64
}

// AckCommands records a batch of confirmations; returns the commands
// confirmed for the first time (repeats, unknown commands and another
// device's commands give nothing). Of several acks of one command in the
// batch the earliest counts.
func (s *Store) AckCommands(ctx context.Context, acks []Ack) ([]Confirmed, error) {
	type key struct {
		c int64
		d string
	}
	held, applied := map[key]Ack{}, map[key]Ack{}
	for _, a := range acks {
		k := key{a.CommandID, a.Device}
		m := held
		if a.Applied {
			m = applied
		}
		if b, ok := m[k]; !ok || a.At.Before(b.At) {
			m[k] = a
		}
	}
	var out []Confirmed
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, a := range acks { // in order: the newest report of a command wins
			if a.AppliedA != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE limits SET applied_a = ? WHERE command_id = ? AND device_id = ?`,
					*a.AppliedA, a.CommandID, a.Device); err != nil {
					return err
				}
			}
		}
		for _, a := range held {
			if _, err := tx.ExecContext(ctx, `UPDATE limits SET delivered_at = COALESCE(delivered_at, ?)
				WHERE command_id = ? AND device_id = ?`, US(a.At), a.CommandID, a.Device); err != nil {
				return err
			}
		}
		for _, a := range applied {
			t := US(a.At)
			var ms int64
			err := tx.QueryRowContext(ctx, `
				UPDATE limits SET delivered_at = COALESCE(delivered_at, ?1), acked_at = ?1, ack_via = ?2,
				  applied_at = COALESCE(applied_at, ?1), reaction_ms = max(0, (?1 - created_at) / 1000)
				WHERE command_id = ?3 AND device_id = ?4 AND acked_at IS NULL
				RETURNING reaction_ms`, t, a.Via, a.CommandID, a.Device).Scan(&ms)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			out = append(out, Confirmed{CommandID: a.CommandID, Device: a.Device, Via: a.Via, ReactionMs: ms})
		}
		return nil
	})
	return out, err
}
