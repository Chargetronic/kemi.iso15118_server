// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Where the state of running V2G sessions lives: in Kemi's memory. One
// process serves the few devices of a home, so there is no shared working
// state (Imatra: Valkey, ADR-002) and no relay: the feed events a step
// produces get their per-device number (dseq, ADR-001) here and go to the
// feed writer (feed.go), which stores them in SQLite in order.
//
// Everything here is written through to SQLite on every change
// (working_sessions, working_devices; 28.11.2026) and read back at start
// (restore), so a restart of Kemi (an update of the HEMS) does not cut a
// running digital session: the EV's next request finds its state. A few
// writes a second for a home; the answer to the EV waits for one of them.
//
// The per-device record (Imatra's hs:<device>, pool.go) keeps what the
// engine needs without a query: the energy of the plug-in (the device's
// counter increments), its energy when the digital session started (the
// energy of v2g.ended), and the last limit.changed emitted (only a change
// is news).

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/events"
	"github.com/chargetronic/kemi.iso15118_server/internal/secc"
	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

var errConflict = errors.New("session state changed meanwhile")

// errEnded: the session was closed (EV unplugged or connection closed); a
// late request of it gets no answer.
var errEnded = errors.New("session already ended")

type stateStore interface {
	Load(ctx context.Context, device, conn string) (*store.Session, error) // nil, nil: none
	Create(ctx context.Context, device, conn string, st *secc.State) (*store.Session, error)
	// Save the state after a step together with the events it produced.
	Save(ctx context.Context, s *store.Session, evs ...events.Event) error // errConflict: reload and redo
	// Close and CloseAll end sessions; one that was still running gets its
	// v2g.ended event here.
	Close(ctx context.Context, device, conn, reason string) error
	CloseAll(ctx context.Context, device, reason string) (int64, error)
	Open(ctx context.Context, device string) ([]store.OpenSession, error) // "" = all devices
	// Emit writes events not tied to a session step.
	Emit(ctx context.Context, evs ...events.Event) error
	// Power: a metering report (power W, the device's energy counter Wh);
	// power.changed when the power moved by the threshold since the last
	// report and the reading is newer than the last one.
	Power(ctx context.Context, device, sessionID string, ord order, at time.Time, plug string, w, eWh float64) (bool, error)
}

// powerStep: threshold of power.changed, W (POWER_CHANGE_W).
var powerStep = envF("POWER_CHANGE_W", 300)

// order: of a device's meter readings, by its boot and its message number
// (ADR-003); a reading of another boot replaces the last one.
type order struct {
	boot string
	seq  int64
}

func powerEvent(device, sid string, at time.Time, plug string, w float64) events.Event {
	return events.Event{Type: events.PowerChanged, Device: device, SessionID: sid, Time: at, Plug: plug,
		Data: map[string]any{"power_w": math.Round(w), "quality": "measured"}}
}

type memSession struct {
	dev, conn string
	st        []byte // state JSON: a saved state is never shared with the caller
	ver       int64
	ended     bool
	fin       bool // v2g.ended written
}

// memDevice: the device's record (Imatra: pw:<device> and hs:<device>).
type memDevice struct {
	dseq int64

	boot  string // power: the last reading's boot and number (ADR-003)
	seq   int64
	w     float64
	wSet  bool
	elast float64 // the device's last energy counter, Wh
	eSet  bool

	plugAt time.Time // plug-in start; zero: not plugged in
	eplug  float64   // energy of this plug-in, Wh
	e2g    float64   // eplug when the digital session started
	in2g   bool

	lev string // the last limit.changed emitted
}

// devRec: memDevice as stored (working_devices.record).
type devRec struct {
	DSeq   int64     `json:"dseq"`
	Boot   string    `json:"boot,omitempty"`
	Seq    int64     `json:"seq,omitempty"`
	W      float64   `json:"w,omitempty"`
	WSet   bool      `json:"w_set,omitempty"`
	ELast  float64   `json:"elast,omitempty"`
	ESet   bool      `json:"e_set,omitempty"`
	PlugAt time.Time `json:"plug_at,omitzero"`
	EPlug  float64   `json:"eplug,omitempty"`
	E2G    float64   `json:"e2g,omitempty"`
	In2G   bool      `json:"in2g,omitempty"`
	Lev    string    `json:"lev,omitempty"`
}

func (x *memDevice) rec() devRec {
	return devRec{x.dseq, x.boot, x.seq, x.w, x.wSet, x.elast, x.eSet, x.plugAt, x.eplug, x.e2g, x.in2g, x.lev}
}

func (r devRec) dev() *memDevice {
	return &memDevice{r.DSeq, r.Boot, r.Seq, r.W, r.WSet, r.ELast, r.ESet, r.PlugAt, r.EPlug, r.E2G, r.In2G, r.Lev}
}

type memState struct {
	mu     sync.Mutex
	s      map[string]*memSession // session id ->
	byConn map[string]string      // device|conn -> session id
	open   map[string]string      // device -> newest open session id
	dev    map[string]*memDevice

	sink   func([]store.DomainRow) // the feed writer (feed.go); nil: kept in events (tests)
	events []events.Event

	db  *store.Store                  // write-through; nil: memory only (tests)
	log func(msg string, args ...any) // write errors
}

// persistTimeout: one write of the working state.
const persistTimeout = 5 * time.Second

// saveSession / saveDevice: under m.mu. A failed write is logged; memory
// stays right (only a restart would miss it).
func (m *memState) saveSession(id string) {
	x := m.s[id]
	if m.db == nil || x == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	if err := m.db.SaveWorkingSession(ctx, store.WorkingSession{ID: id, Device: x.dev, Conn: x.conn, State: x.st,
		Ver: x.ver, Ended: x.ended, Fin: x.fin}); err != nil && m.log != nil {
		m.log("working state: session", "session", id, "err", err)
	}
}

func (m *memState) saveDevice(d string) {
	x := m.dev[d]
	if m.db == nil || x == nil {
		return
	}
	b, _ := json.Marshal(x.rec())
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	if err := m.db.SaveWorkingDevice(ctx, d, b); err != nil && m.log != nil {
		m.log("working state: device", "device", d, "err", err)
	}
}

// restore: the working state as written before a restart. Sessions written
// more than keepState ago are dropped (no EV waits that long); an ended one
// is kept for keepEnded, so a late request of it is still dropped.
func (m *memState) restore(ctx context.Context) (sessions, open int, err error) {
	devs, err := m.db.WorkingDevices(ctx)
	if err != nil {
		return 0, 0, err
	}
	ss, err := m.db.WorkingSessions(ctx, keepState)
	if err != nil {
		return 0, 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for d, b := range devs {
		var r devRec
		if json.Unmarshal(b, &r) == nil {
			m.dev[d] = r.dev()
		}
	}
	for _, w := range ss {
		x := &memSession{dev: w.Device, conn: w.Conn, st: w.State, ver: w.Ver, ended: w.Ended, fin: w.Fin}
		m.s[w.ID] = x
		m.byConn[w.Device+"|"+w.Conn] = w.ID
		if w.Ended {
			m.forget(w.ID, x)
			continue
		}
		m.open[w.Device] = w.ID // oldest first: the newest open one stays
	}
	return len(ss), len(m.open), nil
}

// keepState: how old a written session may be to be restored.
var keepState = 48 * time.Hour

func newMemState() *memState {
	return &memState{s: map[string]*memSession{}, byConn: map[string]string{}, open: map[string]string{},
		dev: map[string]*memDevice{}}
}

func (m *memState) device(d string) *memDevice {
	x := m.dev[d]
	if x == nil {
		// dseq starts from the time in s x 1000, so it keeps growing over a
		// restart (as long as a device has fewer than 1000 events a second)
		x = &memDevice{dseq: time.Now().Unix() * 1000}
		m.dev[d] = x
	}
	return x
}

// put: the events into the feed; under m.mu.
func (m *memState) put(evs []events.Event) {
	if len(evs) == 0 {
		return
	}
	rows := make([]store.DomainRow, 0, len(evs))
	for _, ev := range evs {
		if ev.Time.IsZero() {
			ev.Time = time.Now().UTC()
		}
		var x *memDevice
		if ev.Device != "" {
			x = m.device(ev.Device)
			if !m.hot(x, &ev) {
				continue
			}
			x.dseq++
		}
		data, _ := json.Marshal(ev.Payload())
		if string(data) == "null" {
			data = []byte("{}")
		}
		row := store.DomainRow{ID: store.NewID(), Type: ev.Type, SchemaVer: events.SchemaVer, Device: ev.Device,
			SessionID: ev.SessionID, Time: ev.Time, Data: data}
		if x != nil {
			row.DSeq = x.dseq
		}
		m.events = append(m.events, ev)
		rows = append(rows, row)
	}
	if m.sink != nil && len(rows) > 0 {
		m.sink(rows)
	}
	saved := map[string]bool{}
	for _, r := range rows {
		if r.Device != "" && !saved[r.Device] {
			saved[r.Device] = true
			m.saveDevice(r.Device)
		}
	}
	if m.sink != nil {
		m.events = m.events[:0] // only tests keep them
	}
}

// hot: the device's record follows the event (Imatra: luaHot); false: the
// event is not news and is not written (a limit.changed that changes nothing).
func (m *memState) hot(x *memDevice, ev *events.Event) bool {
	d, _ := ev.Data.(map[string]any)
	switch ev.Type {
	case events.LimitChanged:
		raw, _ := json.Marshal(map[string]any{"a": d["limit_a"], "s": d["source"], "c": d["command_id"], "u": d["until"]})
		if x.lev == string(raw) {
			return false
		}
		x.lev = string(raw)
	case events.SessionStarted:
		x.plugAt, x.eplug, x.e2g, x.in2g = ev.Time, 0, 0, false
	case events.SessionEnded:
		x.plugAt, x.eplug, x.e2g, x.in2g = time.Time{}, 0, 0, false
	case events.V2GStarted:
		x.e2g, x.in2g = x.eplug, true
	case events.V2GEnded:
		if x.in2g && d != nil {
			if _, ok := d["energy_wh"]; !ok {
				c := make(map[string]any, len(d)+1)
				for k, v := range d {
					c[k] = v
				}
				c["energy_wh"] = math.Round((x.eplug-x.e2g)*100) / 100
				ev.Data = c
			}
		}
		x.in2g = false
	}
	return true
}

// plugEnergy: energy and duration of the device's plug-in so far, from
// memory; false when it is not known (no plug-in seen since the start).
func (m *memState) plugEnergy(device string) (wh float64, seconds int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.dev[device]
	if x == nil || x.plugAt.IsZero() {
		return 0, 0, false
	}
	return math.Round(x.eplug*100) / 100, int(time.Since(x.plugAt).Seconds()), true
}

// digitalEnergy: the energy since the device's digital session started
// (ISO 15118-20 MeterInfo); false when no digital session is known.
func (m *memState) digitalEnergy(device string) (float64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.dev[device]
	if x == nil || x.plugAt.IsZero() || !x.in2g {
		return 0, false
	}
	return math.Max(0, x.eplug-x.e2g), true
}

func (m *memState) session(id string, x *memSession) *store.Session {
	st := &secc.State{}
	_ = json.Unmarshal(x.st, st)
	return &store.Session{ID: id, State: st, Ver: x.ver}
}

func (m *memState) Load(_ context.Context, device, conn string) (*store.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byConn[device+"|"+conn]
	if !ok {
		return nil, nil
	}
	x := m.s[id]
	if x.ended {
		return nil, errEnded
	}
	return m.session(id, x), nil
}

func (m *memState) Create(_ context.Context, device, conn string, st *secc.State) (*store.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.byConn[device+"|"+conn]; ok {
		return m.session(id, m.s[id]), nil
	}
	raw, _ := json.Marshal(st)
	id := store.NewID()
	m.s[id] = &memSession{dev: device, conn: conn, st: raw, ver: 1}
	m.byConn[device+"|"+conn] = id
	m.open[device] = id
	m.saveSession(id)
	return m.session(id, m.s[id]), nil
}

func (m *memState) Save(_ context.Context, s *store.Session, evs ...events.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	x, ok := m.s[s.ID]
	if !ok || x.ver != s.Ver || x.ended {
		return errConflict
	}
	x.st, _ = json.Marshal(s.State)
	x.ver++
	s.Ver = x.ver
	if events.Ends(evs) {
		x.fin = true
	}
	m.saveSession(s.ID) // the state before the answer: a restart after it finds this step
	m.put(evs)
	return nil
}

// end: under m.mu. Ended sessions are forgotten after keepEnded.
func (m *memState) end(id, reason string) {
	x := m.s[id]
	if x == nil {
		return
	}
	x.ended = true
	x.ver++
	if !x.fin {
		x.fin = true
		m.put([]events.Event{{Type: events.V2GEnded, Device: x.dev, SessionID: id,
			Time: time.Now().UTC(), Data: map[string]any{"reason": reason}}})
	}
	if m.open[x.dev] == id {
		delete(m.open, x.dev)
	}
	m.saveSession(id)
	m.forget(id, x)
}

// forget the ended session after keepEnded (memory and database).
func (m *memState) forget(id string, x *memSession) {
	time.AfterFunc(keepEnded, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if y := m.s[id]; y == x {
			delete(m.s, id)
			if m.byConn[x.dev+"|"+x.conn] == id {
				delete(m.byConn, x.dev+"|"+x.conn)
			}
			if m.db != nil {
				ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
				_ = m.db.DeleteWorkingSession(ctx, id)
				cancel()
			}
		}
	})
}

// keepEnded: how long an ended session is remembered (a late request of it
// is dropped, not taken for a new session). Imatra: the keys' 48 h; a few
// minutes cover any late message in a local network.
var keepEnded = 10 * time.Minute

func (m *memState) Close(_ context.Context, device, conn, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.byConn[device+"|"+conn]; ok {
		m.end(id, reason)
	}
	return nil
}

func (m *memState) CloseAll(_ context.Context, device, reason string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.open[device]
	if !ok {
		return 0, nil
	}
	m.end(id, reason)
	return 1, nil
}

func (m *memState) Open(_ context.Context, device string) ([]store.OpenSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.OpenSession
	for d, id := range m.open {
		if device != "" && d != device {
			continue
		}
		x := m.s[id]
		out = append(out, store.OpenSession{Device: d, Conn: x.conn, Session: *m.session(id, x)})
	}
	return out, nil
}

func (m *memState) Emit(_ context.Context, evs ...events.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(evs)
	return nil
}

func (m *memState) Power(_ context.Context, device, sid string, ord order, at time.Time, plug string, w, eWh float64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.device(device)
	if x.boot == ord.boot && x.seq >= ord.seq && (x.seq != 0 || x.boot != "") {
		return false, nil // an older reading of the same boot
	}
	x.boot, x.seq = ord.boot, ord.seq
	// the plug-in's energy grows by the counter's non-negative increments (it
	// restarts at 0 with the device)
	if x.eSet && eWh > x.elast && !x.plugAt.IsZero() {
		x.eplug += eWh - x.elast
	}
	x.elast, x.eSet = eWh, true
	w = math.Round(w)
	if x.wSet && math.Abs(x.w-w) < powerStep {
		m.saveDevice(device)
		return false, nil
	}
	x.w, x.wSet = w, true
	m.put([]events.Event{powerEvent(device, sid, at, plug, w)})
	return true, nil
}

// types of the events kept (tests: no sink).
func (m *memState) types() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.events {
		out = append(out, e.Type)
	}
	return out
}
