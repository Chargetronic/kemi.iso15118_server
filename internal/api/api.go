// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Package api is Kemi's local API /v1: the only interface between Kemi and
// the HEMS. The HEMS reads through it what each car needs (energy,
// departure, SoC, power, the session's result) and sends its control
// through it (a current limit per device). What the HEMS does with the
// data is none of Kemi's business.
//
// It is Imatra's operator API (Python, FastAPI) in Go, in Kemi's process,
// on the same SQLite store, with the same paths and fields, minus group
// activations. Keys: header X-API-Key, rights read / control / debug, kept
// as SHA-256 in api_keys; every call with the control right is audited.
//
// Reading comes from the read tables the projector fills: every answer has
// X-Data-Lag-Ms, every row its as_of. Lists page by cursor = the previous
// next_cursor until it is null. Commands are asynchronous (202 + command_id);
// the device confirms them and the feed carries limit.applied.
package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

// Edition: the name of this server build (the only place it appears in the
// API): the contracts are the same in every build.
const Edition = "kemi"

// Rights of a key.
var Rights = []string{"read", "control", "debug"}

// Defaults the engine uses too (environment, see cmd/kemi).
type Defaults struct {
	MaxCurrentA     float64
	Phases          int
	NominalVoltageV float64
	EVSEID          string // "" : derived from the device id
	TTLRenewS       int
	Device          map[string]any // device settings by default (name -> value)
}

// Server: the HTTP handler of /v1 and /health.
type Server struct {
	db    *sql.DB
	st    *store.Store
	log   *slog.Logger
	def   Defaults
	ready func() map[string]string // extra health checks ("mqtt": "ok" ...)

	mu    sync.Mutex
	cache map[[32]byte]keyHit
	used  map[string]time.Time
}

type keyHit struct {
	until  time.Time
	name   string
	rights []string
}

// New API server over the store.
func New(st *store.Store, log *slog.Logger, def Defaults, health func() map[string]string) *Server {
	return &Server{db: st.DB(), st: st, log: log, def: def, ready: health,
		cache: map[[32]byte]keyHit{}, used: map[string]time.Time{}}
}

// Handler: every route.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", s.health)
	m.HandleFunc("GET /v1/devices", s.need("read", s.devices))
	m.HandleFunc("GET /v1/devices/{id}", s.need("read", s.device))
	m.HandleFunc("POST /v1/devices/{id}/limit", s.need("control", s.setLimit))
	m.HandleFunc("DELETE /v1/devices/{id}/limit", s.need("control", s.clearLimit))
	m.HandleFunc("PUT /v1/devices/{id}/block", s.need("control", s.block))
	m.HandleFunc("PUT /v1/devices/{id}/charging-profiles", s.need("control", s.setProfile))
	m.HandleFunc("GET /v1/devices/{id}/charging-profiles", s.need("read", s.getProfiles))
	m.HandleFunc("DELETE /v1/devices/{id}/charging-profiles", s.need("control", s.clearProfiles))
	m.HandleFunc("GET /v1/devices/{id}/composite-schedule", s.need("read", s.composite))
	m.HandleFunc("DELETE /v1/devices/{id}/block", s.need("control", s.unblock))
	m.HandleFunc("GET /v1/config/fields", s.need("read", s.fields))
	m.HandleFunc("GET /v1/devices/{id}/config", s.need("read", s.getConfig))
	m.HandleFunc("PUT /v1/devices/{id}/config", s.need("control", s.putConfig))
	m.HandleFunc("GET /v1/sessions", s.need("read", s.sessions))
	m.HandleFunc("GET /v1/sessions/{id}", s.need("read", s.session))
	m.HandleFunc("GET /v1/events", s.need("read", s.feed))
	m.HandleFunc("GET /v1/events/schema", s.need("read", s.schema))
	m.HandleFunc("GET /v1/debug/sessions/{id}/messages", s.need("debug", s.debugMessages))
	m.HandleFunc("GET /v1/system", s.need("read", s.system))
	m.HandleFunc("GET /v1/openapi.json", s.openapi)
	return m
}

// ---- answers ----

type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

func errf(code int, msg string) error { return &httpError{code, msg} }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// fail answers an error as FastAPI did: {"detail": "..."}.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var he *httpError
	if errors.As(err, &he) {
		writeJSON(w, he.code, map[string]any{"detail": he.msg})
		return
	}
	s.log.Error("api", "err", err)
	writeJSON(w, 500, map[string]any{"detail": "internal error"})
}

// ---- keys ----

func hashKey(k string) [32]byte { return sha256.Sum256([]byte(k)) }

// lookup: the key's name and rights ("" : unknown or revoked). A key found
// is cached for 30 s, so a revoked key stops working within that time;
// last_used_at is written at most once a minute per key.
func (s *Server) lookup(ctx context.Context, key string) (string, []string, error) {
	h := hashKey(key)
	now := time.Now()
	s.mu.Lock()
	hit, ok := s.cache[h]
	s.mu.Unlock()
	if ok && hit.until.After(now) {
		return hit.name, hit.rights, nil
	}
	var name, rights string
	err := s.db.QueryRowContext(ctx, `SELECT name, rights FROM api_keys WHERE hash = ? AND revoked_at IS NULL`, h[:]).Scan(&name, &rights)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	r := strings.Split(rights, ",")
	if name != "" {
		s.mu.Lock()
		due := now.Sub(s.used[name]) > time.Minute
		if due {
			s.used[name] = now
		}
		s.mu.Unlock()
		if due {
			_, _ = s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = now_us() WHERE name = ?`, name)
		}
	}
	s.mu.Lock()
	s.cache[h] = keyHit{until: now.Add(30 * time.Second), name: name, rights: r}
	s.mu.Unlock()
	return name, r, nil
}

type keyName struct{}

// who: the name of the key of the request.
func who(r *http.Request) string { n, _ := r.Context().Value(keyName{}).(string); return n }

func (s *Server) need(right string, h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-API-Key")
		if key == "" {
			s.fail(w, errf(401, "missing X-API-Key"))
			return
		}
		name, rights, err := s.lookup(r.Context(), key)
		if err != nil {
			s.fail(w, err)
			return
		}
		if name == "" {
			s.fail(w, errf(401, "invalid or revoked X-API-Key"))
			return
		}
		ok := false
		for _, x := range rights {
			ok = ok || x == right
		}
		if !ok {
			s.fail(w, errf(403, "this key has no '"+right+"' right"))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), keyName{}, name))
		if err := h(w, r); err != nil {
			s.fail(w, err)
		}
	}
}

// audit: one row in audit_log (a failure is logged, the call stands).
func (s *Server) audit(ctx context.Context, key, action string, status int, device string, command int64, req any) {
	var raw any
	if req != nil {
		b, _ := json.Marshal(req)
		raw = string(b)
	}
	var dev, cmd any
	if device != "" {
		dev = device
	}
	if command != 0 {
		cmd = command
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit_log (key_name, action, device_id, command_id, request, status)
		VALUES (?, ?, ?, ?, ?, ?)`, key, action, dev, cmd, raw, status); err != nil {
		s.log.Error("audit", "key", key, "action", action, "device", device, "err", err)
	}
}

// ---- values ----

// ts: a stored time (µs) as ISO 8601, nil when NULL.
func ts(v sql.NullInt64) any {
	if !v.Valid || v.Int64 == 0 {
		return nil
	}
	return iso(store.FromUS(v.Int64))
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z07:00") }

func nstr(v sql.NullString) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

func nnum(v sql.NullFloat64) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}

func nfloat(v sql.NullFloat64) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}

func nint(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func nbool(v sql.NullBool) any {
	if !v.Valid {
		return nil
	}
	return v.Bool
}

func njson(v sql.NullString) any {
	if !v.Valid || v.String == "" {
		return nil
	}
	var x any
	if json.Unmarshal([]byte(v.String), &x) != nil {
		return nil
	}
	return x
}

func round(v float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.Round(v*p) / p
}

// ---- lag and health ----

// tablesLag: how far the read tables trail the feed, ms: the age of the
// oldest event the projector has not applied (the feed itself trails the
// engine by the writer's batch, ~100 ms).
func tablesLag(ctx context.Context, db *sql.DB) int64 {
	var cursor int64
	if err := db.QueryRowContext(ctx, `SELECT cursor FROM projector_state WHERE name = 'operator'`).Scan(&cursor); err != nil {
		return 0
	}
	var rec int64
	if err := db.QueryRowContext(ctx, `SELECT recorded_at FROM domain_events WHERE seq > ? ORDER BY seq LIMIT 1`, cursor).Scan(&rec); err != nil {
		return 0
	}
	return max(0, time.Since(store.FromUS(rec)).Milliseconds())
}

func (s *Server) lag(r *http.Request, w http.ResponseWriter) {
	w.Header().Set("X-Data-Lag-Ms", itoa(tablesLag(r.Context(), s.db)))
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

const lagDegradedMs = 5000

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	checks := map[string]any{"db": "ok"}
	ok := true
	if err := s.db.PingContext(r.Context()); err != nil {
		checks["db"], ok = "error: "+err.Error(), false
	}
	if s.ready != nil {
		for k, v := range s.ready() {
			checks[k] = v
			ok = ok && v == "ok"
		}
	}
	lag := tablesLag(r.Context(), s.db)
	status := "ok"
	if !ok {
		status = "error"
	} else if lag > lagDegradedMs {
		status = "degraded"
	}
	checks["status"], checks["edition"], checks["events_lag_ms"] = status, Edition, lag
	code := 200
	if !ok {
		code = 503
	}
	writeJSON(w, code, checks)
}
