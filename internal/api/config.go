// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

// Device settings: /v1/devices/{id}/config (Imatra: api/app/device_config.py).
//
// Two sections, stored in versions in device_configs (a change is a new row;
// the latest is in force):
//   device   the device's own settings: published to the device as
//            dev/<id>/config with rev = that version; the device reports the
//            rev it applied in its heartbeat (config_rev).
//   station  the charger behind it: max current, phases (in force at once);
//            nominal voltage and EVSEID are server settings, read-only.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
)

type field struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"` // int | bool | choice | readonly
	Default  any     `json:"default"`
	Label    string  `json:"label"`
	Help     string  `json:"help"`
	Min      *int    `json:"min,omitempty"`
	Max      *int    `json:"max,omitempty"`
	Choices  [][]any `json:"choices,omitempty"`
	Applies  string  `json:"applies,omitempty"`
	Nullable bool    `json:"nullable,omitempty"`
}

func ip(v int) *int { return &v }

func (s *Server) sections() map[string]struct {
	Title  string  `json:"title"`
	Fields []field `json:"fields"`
} {
	d := s.def.Device
	dev := []field{
		{Name: "loop_sample_s", Type: "int", Default: d["loop_sample_s"], Label: "Loop sample period T, s",
			Help: "A cache hit is forwarded to Kemi at most once per T s (liveness, latency). 0 = every one (debugging).", Min: ip(0), Max: ip(600)},
		{Name: "ttl_s", Type: "int", Default: d["ttl_s"], Label: "TTL, s",
			Help: "How long the cache and limit commands hold without word from Kemi. On expiry: local termination (digital) or charger PWM (basic).", Min: ip(60), Max: ip(3600)},
		{Name: "heartbeat_s", Type: "int", Default: d["heartbeat_s"], Label: "Heartbeat period, s",
			Help: "Status message period; also the window of the loop-active flag.", Min: ip(10), Max: ip(600)},
		{Name: "term_backup_s", Type: "int", Default: d["term_backup_s"], Label: "Termination backup timer, s",
			Help: "If the EV does not follow the stop scenario within this time, the connection is dropped and the CP interruption recovers the EV.", Min: ip(2), Max: ip(30)},
		{Name: "trace", Type: "bool", Default: d["trace"], Label: "Per-frame trace",
			Help: "Timestamps of every frame (diagnostics). Off in production: only sampled requests reach Kemi."},
		{Name: "cache_enabled", Type: "bool", Default: d["cache_enabled"], Label: "Charging Loop cache",
			Help: "Off: every loop request goes to Kemi (comparison runs)."},
		{Name: "digital_mode", Type: "bool", Default: d["digital_mode"], Label: "Digital mode (5 % to the EV)",
			Help: "On: the device masks the charger PWM to 5 %, the EV starts ISO 15118 / DIN. Off: transit, basic charging on the charger PWM."},
		{Name: "hlc_wait_s", Type: "int", Default: d["hlc_wait_s"], Label: "Wait for HLC, s",
			Help: "Digital mode: an EV that starts no ISO 15118 / DIN session within this time after plug-in is charged in basic mode on the charger PWM (with the HEMS limit, if any). 0 = wait forever.", Min: ip(0), Max: ip(120)},
		{Name: "telemetry_s", Type: "int", Default: d["telemetry_s"], Label: "Metering period, s",
			Help: "Current and energy report while current flows; a change of 1 A or more is reported at once.", Min: ip(1), Max: ip(600)},
		{Name: "soc_final", Type: "bool", Default: d["soc_final"], Label: "Final SoC read", Applies: "cloud",
			Help: "An EV without ISO 15118-2 (its SoC read over DIN 70121 at plug-in) is read again when it stops charging by itself."},
		{Name: "soc_final_wait_s", Type: "int", Default: d["soc_final_wait_s"], Label: "Final SoC read after, s", Applies: "cloud",
			Help: "How long the EV must stay in B (stopped charging) before the final SoC read.", Min: ip(5), Max: ip(600)},
	}
	station := []field{
		{Name: "max_current_a", Type: "int", Default: int(s.def.MaxCurrentA), Label: "Max current, A", Applies: "cloud",
			Help: "The charger limit, i.e. its PWM. Kemi never offers the EV more (EVSEMaxCurrent) and rejects HEMS limits above it.", Min: ip(6), Max: ip(80)},
		{Name: "phases", Type: "choice", Default: s.def.Phases, Label: "Phases", Applies: "cloud",
			Help:    "A three-phase request from the EV is refused on a single-phase charger. Allowed power = current x nominal voltage x phases.",
			Choices: [][]any{{1, "1 phase"}, {3, "3 phases"}}},
		{Name: "nominal_voltage_v", Type: "readonly", Default: s.def.NominalVoltageV, Label: "Nominal voltage, V",
			Help: "No voltage measurement: power is computed at nominal voltage. Server setting (EVSE_NOMINAL_VOLTAGE_V)."},
		{Name: "evse_id", Type: "readonly", Default: nil, Label: "EVSEID",
			Help: "Sent in SessionSetupRes. Derived from the device name unless EVSE_ID is set on the server."},
	}
	type sec = struct {
		Title  string  `json:"title"`
		Fields []field `json:"fields"`
	}
	return map[string]sec{"station": {"Charger", station}, "device": {"Device", dev}}
}

var sectionOrder = []string{"station", "device"}

func (s *Server) evseID(device string) string {
	if v := os.Getenv("EVSE_ID"); v != "" {
		return v
	}
	return "FI*CTR*E" + strings.ToUpper(strings.ReplaceAll(device, "-", ""))
}

func (s *Server) defaults(section, device string) map[string]any {
	out := map[string]any{}
	for _, f := range s.sections()[section].Fields {
		out[f.Name] = f.Default
	}
	if section == "station" {
		out["evse_id"] = s.evseID(device)
	}
	return out
}

// effective: every section of a device, stored values over defaults
// (read-only fields always from the server).
func (s *Server) effective(device string, cfg map[string]map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for name, sec := range s.sections() {
		d := s.defaults(name, device)
		for k, v := range cfg[name] {
			if _, ok := d[k]; ok {
				d[k] = v
			}
		}
		for _, f := range sec.Fields {
			if f.Type == "readonly" {
				d[f.Name] = s.defaults(name, device)[f.Name]
			}
		}
		out[name] = d
	}
	return out
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// check: the validated value, or the message for the user.
func check(f field, v any) (any, error) {
	n := f.Name
	switch f.Type {
	case "readonly":
		return nil, fmt.Errorf("%s is set on the server, not here", n)
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s must be true or false", n)
		}
		return b, nil
	case "choice":
		x, ok := num(v)
		for _, c := range f.Choices {
			if cv, _ := num(c[0]); ok && cv == x {
				return int(x), nil
			}
		}
		var allowed []string
		for _, c := range f.Choices {
			allowed = append(allowed, fmt.Sprint(c[0]))
		}
		return nil, fmt.Errorf("%s must be one of %s", n, strings.Join(allowed, ", "))
	}
	if v == nil {
		return nil, fmt.Errorf("%s is mandatory", n)
	}
	x, ok := num(v)
	if _, isBool := v.(bool); isBool || !ok || x < float64(*f.Min) || x > float64(*f.Max) {
		return nil, fmt.Errorf("%s must be %d..%d", n, *f.Min, *f.Max)
	}
	return int(x), nil
}

func (s *Server) latestConfig(r *http.Request, device string) (int, map[string]map[string]any, error) {
	var rev int
	var raw string
	err := s.db.QueryRowContext(r.Context(), `SELECT version, config FROM device_configs WHERE device_id = ?
		ORDER BY version DESC LIMIT 1`, device).Scan(&rev, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, map[string]map[string]any{}, nil
	}
	if err != nil {
		return 0, nil, err
	}
	cfg := map[string]map[string]any{}
	_ = json.Unmarshal([]byte(raw), &cfg)
	return rev, cfg, nil
}

// ruleA: a current limit of the business rules (docs/rules.md), or false.
func ruleA(rules map[string]any, k string) (float64, bool) {
	v, ok := rules[k].(float64)
	return v, ok && v >= 6 && v <= 1000
}

// ceiling: the station ceiling as the engine uses it (ADR-006): the static
// one (the settings, lowered by the device's rating and the business rules)
// and the station's own PWM of this plug-in, which varies (a cap on the
// limit, not part of the static ceiling).
func (s *Server) ceiling(r *http.Request, device string) (map[string]any, float64, error) {
	_, cfg, err := s.latestConfig(r, device)
	if err != nil {
		return nil, 0, err
	}
	c := s.def.MaxCurrentA
	if v, ok := num(cfg["station"]["max_current_a"]); ok && v > 0 {
		c = v
	}
	src := "settings"
	var raw sql.NullString
	var rated, pwm sql.NullFloat64
	var phases sql.NullInt64
	if err := s.db.QueryRowContext(r.Context(), `SELECT rules, rated_a, station_max_a, device_phases FROM devices WHERE device_id = ?`,
		device).Scan(&raw, &rated, &pwm, &phases); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, err
	}
	if rated.Valid && rated.Float64 > 0 && rated.Float64 < c {
		c, src = rated.Float64, "rated_a"
	}
	rules := map[string]any{}
	_ = json.Unmarshal([]byte(raw.String), &rules)
	for _, k := range []string{"rated_current_a", "install_max_current_a"} {
		if l, ok := ruleA(rules, k); ok && l < c {
			c, src = l, k
		}
	}
	out := map[string]any{"station_max_a": c, "station_pwm_a": nfloat(pwm), "rated_a": nfloat(rated),
		"phases": nint(phases), "ceiling_a": c, "ceiling_source": src}
	if pwm.Valid && pwm.Float64 < c {
		out["ceiling_a"], out["ceiling_source"] = pwm.Float64, "station_pwm"
	}
	return out, c, nil
}

// stationMax: the static station limit: the settings, lowered by the
// device's rating and the installation's limit (rules). A limit above it is
// refused; the station's own PWM varies within a plug-in, so a limit above it
// is accepted and held to it (limit.capped).
func (s *Server) stationMax(r *http.Request, device string) (float64, error) {
	_, c, err := s.ceiling(r, device)
	return c, err
}

// stationPhases: phases of the station (settings, rules).
func (s *Server) stationPhases(r *http.Request, device string) int {
	_, cfg, _ := s.latestConfig(r, device)
	p := s.def.Phases
	if v, ok := num(cfg["station"]["phases"]); ok && (v == 1 || v == 3) {
		p = int(v)
	}
	var raw sql.NullString
	_ = s.db.QueryRowContext(r.Context(), `SELECT rules FROM devices WHERE device_id = ?`, device).Scan(&raw)
	rules := map[string]any{}
	_ = json.Unmarshal([]byte(raw.String), &rules)
	if v, ok := rules["phases"].(float64); ok && (v == 1 || v == 3) && int(v) < p {
		p = int(v)
	}
	return p
}

func (s *Server) fields(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, 200, map[string]any{"sections": s.sections(), "ttl_renew_s": s.def.TTLRenewS})
	return nil
}

func (s *Server) deviceRow(r *http.Request, device string) (online bool, status map[string]any, err error) {
	var st sql.NullString
	err = s.db.QueryRowContext(r.Context(), `SELECT online, status FROM devices WHERE device_id = ?`, device).Scan(&online, &st)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, errf(404, "unknown device")
	}
	status = map[string]any{}
	_ = json.Unmarshal([]byte(st.String), &status)
	return online, status, err
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) error {
	device := r.PathValue("id")
	online, status, err := s.deviceRow(r, device)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT version, created_at, created_by, note, config FROM device_configs
		WHERE device_id = ? ORDER BY version DESC LIMIT 21`, device)
	if err != nil {
		return err
	}
	type row struct {
		rev      int
		at       sql.NullInt64
		by, note sql.NullString
		cfg      map[string]map[string]any
	}
	var list []row
	for rows.Next() {
		var x row
		var raw string
		if err := rows.Scan(&x.rev, &x.at, &x.by, &x.note, &raw); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(raw), &x.cfg)
		list = append(list, x)
	}
	rows.Close()
	var history []map[string]any
	for i, x := range list {
		if i == 20 {
			break
		}
		var older map[string]map[string]any
		known := true
		if i+1 < len(list) {
			older = list[i+1].cfg
		} else if x.rev == 1 {
			older = map[string]map[string]any{}
		} else {
			known = false // the version before is outside the window
		}
		changes := map[string]any{}
		for _, sec := range sectionOrder {
			if !known {
				changes[sec] = nil
				continue
			}
			diff := map[string]any{}
			for k, v := range x.cfg[sec] {
				if ov, ok := older[sec][k]; !ok || fmt.Sprint(ov) != fmt.Sprint(v) {
					diff[k] = v
				}
			}
			if len(diff) > 0 {
				changes[sec] = diff
			}
		}
		history = append(history, map[string]any{"rev": x.rev, "created_at": ts(x.at), "by": nstr(x.by),
			"note": nstr(x.note), "changes": changes})
	}
	rev, cfg := 0, map[string]map[string]any{}
	if len(list) > 0 {
		rev, cfg = list[0].rev, list[0].cfg
	}
	defs := map[string]any{}
	for _, sec := range sectionOrder {
		defs[sec] = s.defaults(sec, device)
	}
	writeJSON(w, 200, map[string]any{"device_id": device, "rev": rev, "sections": s.effective(device, cfg),
		"defaults": defs, "applied_rev": status["config_rev"], "device_online": online, "history": history})
	return nil
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) error {
	device, key := r.PathValue("id"), who(r)
	var body struct {
		Device  map[string]any `json:"device"`
		Station map[string]any `json:"station"`
		Note    *string        `json:"note"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil {
		return errf(422, "body: "+err.Error())
	}
	given := map[string]map[string]any{}
	if len(body.Device) > 0 {
		given["device"] = body.Device
	}
	if len(body.Station) > 0 {
		given["station"] = body.Station
	}
	req := map[string]any{"device": body.Device, "station": body.Station, "note": body.Note}
	if len(given) == 0 {
		s.audit(r.Context(), key, "device.config", 422, device, 0, req)
		return errf(422, "nothing to save")
	}
	if _, _, err := s.deviceRow(r, device); err != nil {
		s.audit(r.Context(), key, "device.config", 404, device, 0, req)
		return err
	}
	rev, cfg, err := s.latestConfig(r, device)
	if err != nil {
		return err
	}
	eff := s.effective(device, cfg)
	var errs []string
	secs := s.sections()
	names := make([]string, 0, len(given))
	for k := range given {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, sec := range names {
		byName := map[string]field{}
		for _, f := range secs[sec].Fields {
			byName[f.Name] = f
		}
		clean := map[string]any{}
		keys := make([]string, 0, len(given[sec]))
		for k := range given[sec] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			f, ok := byName[k]
			if !ok {
				errs = append(errs, "unknown setting "+sec+"."+k)
				continue
			}
			v, err := check(f, given[sec][k])
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			clean[k] = v
		}
		if sec == "device" {
			ttl, _ := num(eff["device"]["ttl_s"])
			if v, ok := num(clean["ttl_s"]); ok {
				ttl = v
			}
			if ttl < float64(2*s.def.TTLRenewS) {
				errs = append(errs, "ttl_s must be at least twice the renewal period ("+strconv.Itoa(s.def.TTLRenewS)+
					" s), or the TTL may expire while Kemi is fine")
			}
		}
		if cfg[sec] == nil {
			cfg[sec] = map[string]any{}
		}
		for k, v := range clean {
			cfg[sec][k] = v
		}
	}
	if len(errs) > 0 {
		s.audit(r.Context(), key, "device.config", 422, device, 0, req)
		return errf(422, strings.Join(errs, "; "))
	}
	raw, _ := json.Marshal(cfg)
	var note any
	if body.Note != nil {
		note = *body.Note
	}
	if _, err := s.db.ExecContext(r.Context(), `INSERT INTO device_configs (device_id, version, config, created_by, note)
		VALUES (?, ?, ?, ?, ?)`, device, rev+1, string(raw), key, note); err != nil {
		return err
	}
	s.st.Notify("config", device) // the engine republishes dev/<id>/config and refreshes the cache pair
	s.audit(r.Context(), key, "device.config", 200, device, 0, req)
	writeJSON(w, 200, map[string]any{"device_id": device, "rev": rev + 1, "sections": s.effective(device, cfg)})
	return nil
}
