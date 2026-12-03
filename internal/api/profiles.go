// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

// Charging profiles (Imatra ADR-006): the HEMS's schedules as in OCPP 2.0.1
// Smart Charging, the same paths and fields as Imatra's /v1. A
// ChargingStationMaxProfile caps everything, a TxProfile (the current
// plug-in only; removed when the EV is unplugged) overrides a
// TxDefaultProfile, the highest stack level of a purpose wins, a period limit
// of 0 is a pause, number_phases asks for one or three phases (offered to the
// EV at the start of a session). The direct limit (POST .../limit) sits on top.
// The composite schedule is computed here with the engine's own package.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/control"
)

func (s *Server) setProfile(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	var p control.Profile
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		return errf(422, "body: "+err.Error())
	}
	fail := func(err error) error {
		var he *httpError
		if errors.As(err, &he) {
			s.audit(r.Context(), key, "profile.set", he.code, device, 0, p)
		}
		return err
	}
	if p.ID < 1 {
		return fail(errf(422, "id: 1 or more"))
	}
	if err := p.Validate(); err != nil {
		return fail(errf(422, err.Error()))
	}
	if err := s.known(r, device); err != nil {
		return fail(err)
	}
	if p.Purpose == control.PurposeTx {
		at, err := s.st.PlugIn(r.Context(), device)
		if err != nil {
			return err
		}
		if at == nil {
			return fail(errf(409, "a TxProfile needs an EV plugged in (OCPP: a transaction)"))
		}
	}
	replaced, err := s.st.SetProfile(r.Context(), device, p, key)
	if err != nil {
		return err
	}
	s.st.Notify("limits", device)
	s.audit(r.Context(), key, "profile.set", 200, device, 0, p)
	if replaced == nil {
		replaced = []int64{}
	}
	writeJSON(w, 200, map[string]any{"device_id": device, "id": p.ID, "status": "accepted", "replaced": replaced})
	return nil
}

func (s *Server) getProfiles(w http.ResponseWriter, r *http.Request) error {
	device := r.PathValue("id")
	if err := s.known(r, device); err != nil {
		return err
	}
	rows, err := s.st.ProfileRows(r.Context(), device, r.URL.Query().Get("purpose"))
	if err != nil {
		return err
	}
	if rows == nil {
		writeJSON(w, 200, map[string]any{"device_id": device, "profiles": []any{}})
		return nil
	}
	writeJSON(w, 200, map[string]any{"device_id": device, "profiles": rows})
	return nil
}

func (s *Server) clearProfiles(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	q := r.URL.Query()
	req := map[string]any{"id": q.Get("id"), "purpose": q.Get("purpose"), "stack_level": q.Get("stack_level")}
	fail := func(err error) error {
		var he *httpError
		if errors.As(err, &he) {
			s.audit(r.Context(), key, "profile.clear", he.code, device, 0, req)
		}
		return err
	}
	if err := s.known(r, device); err != nil {
		return fail(err)
	}
	var id int64
	if v := q.Get("id"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return fail(errf(422, "id: a number"))
		}
		id = n
	}
	purpose := q.Get("purpose")
	switch purpose {
	case "", control.PurposeStationMax, control.PurposeTxDefault, control.PurposeTx:
	default:
		return fail(errf(422, "purpose: ChargingStationMaxProfile, TxDefaultProfile or TxProfile"))
	}
	level := -1
	if v := q.Get("stack_level"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 99 {
			return fail(errf(422, "stack_level: 0..99"))
		}
		level = n
	}
	n, err := s.st.ClearProfiles(r.Context(), device, id, purpose, level)
	if err != nil {
		return err
	}
	s.st.Notify("limits", device)
	s.audit(r.Context(), key, "profile.clear", 200, device, 0, req)
	writeJSON(w, 200, map[string]any{"device_id": device, "cleared": n, "status": "accepted"})
	return nil
}

// composite: the composite schedule of the next 24 h (OCPP
// GetCompositeSchedule) from the profiles; the direct limit is not part of
// it (GET /v1/devices/{id} shows it).
func (s *Server) composite(w http.ResponseWriter, r *http.Request) error {
	device := r.PathValue("id")
	if err := s.known(r, device); err != nil {
		return err
	}
	ps, err := s.st.ChargingProfiles(r.Context(), device)
	if err != nil {
		return err
	}
	plugIn, err := s.st.PlugIn(r.Context(), device)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	entries := []control.Entry{}
	var at any
	if len(ps) > 0 {
		entries, at = control.Composite(ps, now, 24*time.Hour, plugIn), iso(now)
	}
	writeJSON(w, 200, map[string]any{"device_id": device, "computed_at": at, "entries": entries})
	return nil
}
