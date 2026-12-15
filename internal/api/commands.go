// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

// Commands of the HEMS: a limit per device (A or W; 0 = pause), its
// removal, a local block; charging profiles in profiles.go. Asynchronous: 202 with a command id; the engine applies the limit
// (a new Charging Loop answer in a digital session, power/set on the PWM
// side) and the device confirms it (cmd/ack): GET /v1/devices/{id} shows
// confirmed_at / reaction_ms, the feed has limit.applied.
//
// A grid limit (§14a EnWG and similar) is the HEMS's decision: it sends it
// as a limit like any other (D11 of docs/scope.md).

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// No 6 A floor (Imatra ADR-006): 0 is a pause; a value above 0 but below
// the EV's minimum is raised to it by the engine for each session; basic
// mode (PWM) raises it to 6 A, the PWM minimum, and pauses with the PWM off.
const maxDurationS = 86400 // one day

func (s *Server) known(r *http.Request, device string) error {
	var one int
	err := s.db.QueryRowContext(r.Context(), `SELECT 1 FROM devices WHERE device_id = ?`, device).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return errf(404, "unknown device")
	}
	return err
}

// active: the limit in force (as the engine picks it), nil when none.
func (s *Server) active(r *http.Request, device string) (map[string]any, error) {
	var (
		cmd, prio                          int64
		a                                  float64
		lw, appA                           sql.NullFloat64
		src                                string
		starts, expires                    int64
		applied, delivered, acked, reactMs sql.NullInt64
		via                                sql.NullString
	)
	now := time.Now().UnixMicro()
	err := s.db.QueryRowContext(r.Context(), `SELECT command_id, limit_a, source, starts_at, expires_at, applied_at,
		  delivered_at, acked_at, ack_via, reaction_ms, priority, limit_w, applied_a FROM limits
		WHERE device_id = ? AND cancelled_at IS NULL AND starts_at <= ? AND expires_at > ?
		ORDER BY priority DESC, command_id DESC LIMIT 1`, device, now, now).Scan(&cmd, &a, &src, &starts, &expires,
		&applied, &delivered, &acked, &via, &reactMs, &prio, &lw, &appA)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var limitW any
	if lw.Valid {
		limitW = lw.Float64
	}
	return map[string]any{"command_id": cmd, "limit_a": a, "limit_w": limitW, "pause": a == 0 && (!lw.Valid || lw.Float64 == 0),
		"source": src, "priority": prio,
		"starts_at": ts(sql.NullInt64{Int64: starts, Valid: true}), "expires_at": ts(sql.NullInt64{Int64: expires, Valid: true}),
		"applied_at": ts(applied), "delivered_at": ts(delivered), "confirmed_at": ts(acked),
		"confirmed_via": nstr(via), "reaction_ms": nint(reactMs),
		// the current the device applied (power ack), below limit_a when the station offers less
		"applied_a": nfloat(appA)}, nil
}

func (s *Server) setLimit(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	var body struct {
		LimitA    *float64 `json:"limit_a"`
		LimitW    *float64 `json:"limit_w"`
		DurationS *int     `json:"duration_s"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (body.LimitA == nil) == (body.LimitW == nil) || body.DurationS == nil {
		return errf(422, "body: limit_a (A per phase) or limit_w (W), and duration_s (s); 0 = pause")
	}
	req := map[string]any{"limit_a": body.LimitA, "limit_w": body.LimitW, "duration_s": *body.DurationS}
	res, err := s.applyLimit(r, device, body.LimitA, body.LimitW, *body.DurationS, key)
	if err != nil {
		var he *httpError
		if errors.As(err, &he) {
			s.audit(r.Context(), key, "limit.set", he.code, device, 0, req)
		}
		return err
	}
	s.audit(r.Context(), key, "limit.set", 202, device, res["command_id"].(int64), req)
	writeJSON(w, 202, res)
	return nil
}

func (s *Server) applyLimit(r *http.Request, device string, limitAp, limitWp *float64, durationS int, source string) (map[string]any, error) {
	if err := s.known(r, device); err != nil {
		return nil, err
	}
	station, err := s.stationMax(r, device)
	if err != nil {
		return nil, err
	}
	limitA := 0.0
	var limitW any
	if limitAp != nil {
		limitA = *limitAp
	}
	if limitWp != nil {
		if *limitWp < 0 {
			return nil, errf(422, "limit must be 0 (pause) or more")
		}
		limitW = *limitWp
	}
	if limitA < 0 {
		return nil, errf(422, "limit must be 0 (pause) or more")
	}
	if limitA > station {
		return nil, errf(422, fmt.Sprintf("limit_a above the station limit %g A", station))
	}
	if durationS <= 0 || durationS > maxDurationS {
		return nil, errf(422, fmt.Sprintf("duration_s must be 1..%d", maxDurationS))
	}
	expires := time.Now().Add(time.Duration(durationS) * time.Second)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// replaces the previous limit (as Imatra's direct limit: a supply window too)
	if _, err := tx.ExecContext(r.Context(), `UPDATE limits SET cancelled_at = now_us() WHERE device_id = ?
		AND cancelled_at IS NULL`, device); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(r.Context(), `INSERT INTO limits (device_id, limit_a, limit_w, expires_at, source, priority)
		VALUES (?, ?, ?, ?, ?, 0)`, device, limitA, limitW, expires.UnixMicro(), source)
	if err != nil {
		return nil, err
	}
	cid, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.st.Notify("limits", device)
	out := map[string]any{"command_id": cid, "device_id": device, "limit_a": limitA,
		"expires_at": iso(expires), "status": "accepted"}
	if limitWp != nil {
		out["limit_w"] = *limitWp
	}
	if limitA == 0 && (limitWp == nil || *limitWp == 0) {
		out["pause"] = true
	}
	return out, nil
}

func (s *Server) clearLimit(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	if err := s.known(r, device); err != nil {
		s.audit(r.Context(), key, "limit.clear", 404, device, 0, nil)
		return err
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE limits SET cancelled_at = now_us() WHERE device_id = ?
		AND cancelled_at IS NULL AND expires_at > now_us()`, device)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	s.st.Notify("limits", device)
	s.audit(r.Context(), key, "limit.clear", 202, device, 0, nil)
	writeJSON(w, 202, map[string]any{"device_id": device, "cancelled": n, "status": "accepted"})
	return nil
}

// block: an immediate cut-off of one device in this Kemi: no V2G answers, no
// commands; charging goes on without Kemi (basic charging). Unblock with DELETE.
func (s *Server) block(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	var body struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return errf(422, "body: "+err.Error())
		}
	}
	if len(body.Reason) > 200 {
		return errf(422, "reason: at most 200 characters")
	}
	req := map[string]any{"reason": body.Reason}
	if err := s.known(r, device); err != nil {
		s.audit(r.Context(), key, "device.block", 404, device, 0, req)
		return err
	}
	var reason any
	if body.Reason != "" {
		reason = body.Reason
	}
	var at int64
	if err := s.db.QueryRowContext(r.Context(), `UPDATE devices SET blocked_at = COALESCE(blocked_at, now_us()), blocked_reason = ?,
		blocked_by = ? WHERE device_id = ? RETURNING blocked_at`, reason, key, device).Scan(&at); err != nil {
		return err
	}
	s.st.Notify("blocked", device)
	s.audit(r.Context(), key, "device.block", 200, device, 0, req)
	writeJSON(w, 200, map[string]any{"device_id": device, "blocked": true,
		"blocked_at": ts(sql.NullInt64{Int64: at, Valid: true}), "reason": reason})
	return nil
}

func (s *Server) unblock(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	if err := s.known(r, device); err != nil {
		s.audit(r.Context(), key, "device.unblock", 404, device, 0, nil)
		return err
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE devices SET blocked_at = NULL, blocked_reason = NULL, blocked_by = NULL
		WHERE device_id = ? AND blocked_at IS NOT NULL`, device)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	s.st.Notify("blocked", device)
	s.audit(r.Context(), key, "device.unblock", 200, device, 0, nil)
	writeJSON(w, 200, map[string]any{"device_id": device, "blocked": false, "changed": n > 0})
	return nil
}
