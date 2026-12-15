// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/control"
)

// Charging profiles (Imatra ADR-006): the HEMS's schedules as in OCPP 2.0.1.

// ChargingProfiles: the device's charging profiles, as the API stored them.
func (s *Store) ChargingProfiles(ctx context.Context, device string) ([]control.Profile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT profile_id, stack_level, purpose, kind, COALESCE(recurrency_kind, ''), valid_from, valid_to, schedule
		FROM charging_profiles WHERE device_id = ?`, device)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []control.Profile
	for rows.Next() {
		var p control.Profile
		var from, to NullTime
		var sched string
		if err := rows.Scan(&p.ID, &p.StackLevel, &p.Purpose, &p.Kind, &p.RecurrencyKind, &from, &to, &sched); err != nil {
			return nil, err
		}
		if from.Valid {
			p.ValidFrom = &from.Time
		}
		if to.Valid {
			p.ValidTo = &to.Time
		}
		if json.Unmarshal([]byte(sched), &p.Schedule) != nil || p.Validate() != nil {
			continue // written by the API after the same checks
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProfileRow: a stored profile with its bookkeeping (the API's view).
type ProfileRow struct {
	control.Profile
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
}

// ProfileRows: the device's profiles for the API, optionally of one purpose.
func (s *Store) ProfileRows(ctx context.Context, device, purpose string) ([]ProfileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT profile_id, stack_level, purpose, kind, COALESCE(recurrency_kind, ''), valid_from, valid_to, schedule,
		       source, created_at
		FROM charging_profiles WHERE device_id = ? AND (? = '' OR purpose = ?)
		ORDER BY purpose, stack_level DESC`, device, purpose, purpose)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProfileRow
	for rows.Next() {
		var p ProfileRow
		var from, to NullTime
		var sched string
		var created int64
		if err := rows.Scan(&p.ID, &p.StackLevel, &p.Purpose, &p.Kind, &p.RecurrencyKind, &from, &to, &sched,
			&p.Source, &created); err != nil {
			return nil, err
		}
		if from.Valid {
			p.ValidFrom = &from.Time
		}
		if to.Valid {
			p.ValidTo = &to.Time
		}
		_ = json.Unmarshal([]byte(sched), &p.Schedule)
		p.CreatedAt = FromUS(created)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetProfile: stores p, replacing the profile with the same id and the one
// with the same purpose and stack level (OCPP SetChargingProfile). replaced:
// the ids of other profiles removed.
func (s *Store) SetProfile(ctx context.Context, device string, p control.Profile, source string) (replaced []int64, err error) {
	sched, err := json.Marshal(p.Schedule)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
		DELETE FROM charging_profiles WHERE device_id = ? AND (profile_id = ? OR (purpose = ? AND stack_level = ?))
		RETURNING profile_id`, device, p.ID, p.Purpose, p.StackLevel)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		if id != p.ID {
			replaced = append(replaced, id)
		}
	}
	rows.Close()
	var from, to any
	if p.ValidFrom != nil {
		from = US(*p.ValidFrom)
	}
	if p.ValidTo != nil {
		to = US(*p.ValidTo)
	}
	var recur any
	if p.RecurrencyKind != "" {
		recur = p.RecurrencyKind
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO charging_profiles (device_id, profile_id, stack_level, purpose, kind, recurrency_kind,
			valid_from, valid_to, schedule, source) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		device, p.ID, p.StackLevel, p.Purpose, p.Kind, recur, from, to, string(sched), source); err != nil {
		return nil, err
	}
	return replaced, tx.Commit()
}

// ClearProfiles: profiles matching all filters given (id 0, purpose "",
// level -1: any). n: how many were removed.
func (s *Store) ClearProfiles(ctx context.Context, device string, id int64, purpose string, level int) (int64, error) {
	r, err := s.db.ExecContext(ctx, `
		DELETE FROM charging_profiles WHERE device_id = ? AND (? = 0 OR profile_id = ?)
		AND (? = '' OR purpose = ?) AND (? < 0 OR stack_level = ?)`,
		device, id, id, purpose, purpose, level, level)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// ClearTxProfiles: a TxProfile lives as long as the plug-in it was set in
// (OCPP: until the end of the transaction).
func (s *Store) ClearTxProfiles(ctx context.Context, device string) (int64, error) {
	return s.ClearProfiles(ctx, device, 0, control.PurposeTx, -1)
}

// SaveComposite: Imatra stores the composite schedule for its API (another
// process); Kemi's API computes it in the same process (control.Composite).
func (s *Store) SaveComposite(context.Context, string, time.Time, []control.Entry) error { return nil }

// PlugIn: when the EV now plugged in was plugged in; nil: none plugged in.
func (s *Store) PlugIn(ctx context.Context, device string) (*time.Time, error) {
	var t NullTime
	err := s.db.QueryRowContext(ctx, `SELECT plugged_at FROM devices WHERE device_id = ?`, device).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !t.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t.Time, nil
}

// SetPlugIn: the device's plug-in started at t, or ended (nil).
func (s *Store) SetPlugIn(ctx context.Context, device string, t *time.Time) error {
	var v any
	if t != nil {
		v = US(*t)
	}
	// a new plug-in (or none) clears the phases fallback of the one before;
	// the station's PWM belongs to the plug-in (cleared with the unplug)
	q := `UPDATE devices SET plugged_at = ?, phases_both = 0 WHERE device_id = ?`
	if t == nil {
		q = `UPDATE devices SET plugged_at = ?, phases_both = 0, station_max_a = NULL WHERE device_id = ?`
	}
	_, err := s.db.ExecContext(ctx, q, v, device)
	return err
}

// Facts: what the device reported about the station and itself (ADR-006,
// station ceiling): the station's current by its PWM in this plug-in, the
// rating and phases of a device with its own controller. Nil: not reported.
type Facts struct {
	StationMaxA *float64
	RatedA      *float64
	Phases      *int
}

// DeviceFacts reads them (all nil for an unknown device).
func (s *Store) DeviceFacts(ctx context.Context, device string) (Facts, error) {
	var f Facts
	var sm, ra sql.NullFloat64
	var ph sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT station_max_a, rated_a, device_phases FROM devices WHERE device_id = ?`,
		device).Scan(&sm, &ra, &ph)
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil
	}
	if sm.Valid {
		f.StationMaxA = &sm.Float64
	}
	if ra.Valid {
		f.RatedA = &ra.Float64
	}
	if ph.Valid {
		p := int(ph.Int64)
		f.Phases = &p
	}
	return f, err
}

// SetStationMax: the station's current by its PWM now (nil: none). True when
// it changed.
func (s *Store) SetStationMax(ctx context.Context, device string, a *float64) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE devices SET station_max_a = ?2 WHERE device_id = ?1 AND station_max_a IS NOT ?2`, device, a)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// SetRating: the rating and phases a device with its own controller reports
// with connect (nil: none). True when they changed.
func (s *Store) SetRating(ctx context.Context, device string, ratedA *float64, phases *int) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE devices SET rated_a = ?2, device_phases = ?3
		WHERE device_id = ?1 AND (rated_a IS NOT ?2 OR device_phases IS NOT ?3)`, device, ratedA, phases)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// PhasesBoth: the plug-in now is offered both phase modes (an EV left a
// one-phase offer in it; ADR-006). False for an unknown device.
func (s *Store) PhasesBoth(ctx context.Context, device string) (bool, error) {
	var b bool
	err := s.db.QueryRowContext(ctx, `SELECT phases_both FROM devices WHERE device_id = ?`, device).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return b, err
}

// SetPhasesBoth: offer both phase modes for the rest of the plug-in.
// changed: it was not set before (the event is sent once per plug-in).
func (s *Store) SetPhasesBoth(ctx context.Context, device string) (changed bool, err error) {
	r, err := s.db.ExecContext(ctx, `UPDATE devices SET phases_both = 1 WHERE device_id = ? AND phases_both = 0`, device)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}
