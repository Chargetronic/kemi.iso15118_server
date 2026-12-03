// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/events"
	"github.com/chargetronic/kemi.iso15118_server/internal/secc"
	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

// The working state numbers a device's feed events, drops a limit.changed
// that changes nothing, and gives v2g.ended the energy of the digital session.
func TestMemStateFeed(t *testing.T) {
	m := newMemState()
	var rows []store.DomainRow
	m.sink = func(r []store.DomainRow) { rows = append(rows, r...) }
	ctx, now := context.Background(), time.Now()
	lim := map[string]any{"limit_a": 10.0, "source": "hems", "command_id": 7.0}
	_ = m.Emit(ctx, events.Event{Type: events.SessionStarted, Device: "d", Time: now, Plug: "b-1", Data: map[string]any{"cp": "B"}})
	_ = m.Emit(ctx, events.Event{Type: events.LimitChanged, Device: "d", Data: lim})
	_ = m.Emit(ctx, events.Event{Type: events.LimitChanged, Device: "d", Data: lim}) // the same: not news
	_ = m.Emit(ctx, events.Event{Type: events.V2GStarted, Device: "d", SessionID: "s", Data: map[string]any{"protocol": "iso15118-2"}})
	_, _ = m.Power(ctx, "d", "s", order{boot: "b", seq: 1}, now, "b-1", 6900, 100)
	_, _ = m.Power(ctx, "d", "s", order{boot: "b", seq: 2}, now, "b-1", 6900, 150.5)
	_, _ = m.Power(ctx, "d", "s", order{boot: "b", seq: 1}, now, "b-1", 0, 900) // older reading: ignored
	if wh, ok := m.digitalEnergy("d"); !ok || wh != 50.5 {                      // ISO 15118-20 MeterInfo
		t.Fatalf("digital energy %v %v, want 50.5", wh, ok)
	}
	_ = m.Emit(ctx, events.Event{Type: events.V2GEnded, Device: "d", SessionID: "s", Data: map[string]any{"reason": "SessionStop"}})
	var types []string
	for i, r := range rows {
		types = append(types, r.Type)
		if i > 0 && r.DSeq != rows[i-1].DSeq+1 {
			t.Fatalf("dseq not consecutive: %d after %d", r.DSeq, rows[i-1].DSeq)
		}
	}
	want := []string{"session.started", "limit.changed", "v2g.started", "power.changed", "v2g.ended"}
	if len(types) != len(want) {
		t.Fatalf("events %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events %v, want %v", types, want)
		}
	}
	var d map[string]any
	_ = json.Unmarshal(rows[len(rows)-1].Data, &d)
	if d["energy_wh"] != 50.5 {
		t.Fatalf("v2g.ended energy %v, want 50.5", d["energy_wh"])
	}
	if _, ok := m.digitalEnergy("d"); ok {
		t.Fatal("digital energy after the digital session ended")
	}
	if wh, _, ok := m.plugEnergy("d"); !ok || wh != 50.5 {
		t.Fatalf("plug energy %v %v", wh, ok)
	}
	var first map[string]any
	_ = json.Unmarshal(rows[0].Data, &first)
	if first["plug"] != "b-1" {
		t.Fatalf("plug id not in the payload: %v", first)
	}
}

// A restart finds the running session (state and version) and the device's
// record (the feed numbering goes on, the plug-in's energy is kept).
func TestMemStateRestore(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/kemi.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, now := context.Background(), time.Now()
	m := newMemState()
	m.db, m.sink = db, func([]store.DomainRow) {}
	_ = m.Emit(ctx, events.Event{Type: events.SessionStarted, Device: "d", Time: now, Plug: "b-1"})
	s, _ := m.Create(ctx, "d", "c1", secc.NewState(now))
	s.State.Phase = "Charging"
	if err := m.Save(ctx, s, events.Event{Type: events.V2GStarted, Device: "d", SessionID: s.ID, Data: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	_, _ = m.Power(ctx, "d", s.ID, order{boot: "b", seq: 1}, now, "b-1", 7000, 10)
	_, _ = m.Power(ctx, "d", s.ID, order{boot: "b", seq: 2}, now, "b-1", 7000, 30)
	ended, _ := m.Create(ctx, "d2", "c9", secc.NewState(now))
	_ = m.Close(ctx, "d2", "c9", "closed")
	dseq := m.dev["d"].dseq

	r := newMemState()
	r.db = db
	n, open, err := r.restore(ctx)
	if err != nil || n != 2 || open != 1 {
		t.Fatalf("restored %d sessions, %d open, err %v; want 2, 1", n, open, err)
	}
	got, err := r.Load(ctx, "d", "c1")
	if err != nil || got == nil || got.ID != s.ID || got.Ver != s.Ver || got.State.Phase != "Charging" {
		t.Fatalf("session after restore: %+v, %v", got, err)
	}
	if _, err := r.Load(ctx, "d2", "c9"); err != errEnded {
		t.Fatalf("ended session %s: %v, want errEnded", ended.ID, err)
	}
	if r.dev["d"].dseq != dseq {
		t.Fatalf("dseq %d after restore, want %d", r.dev["d"].dseq, dseq)
	}
	if wh, _, ok := r.plugEnergy("d"); !ok || wh != 20 {
		t.Fatalf("plug energy after restore %v %v, want 20", wh, ok)
	}
}
