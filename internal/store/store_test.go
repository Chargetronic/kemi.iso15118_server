// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "kemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateTwice(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kemi.db")
	for i := 0; i < 2; i++ {
		s, err := Open(p)
		if err != nil {
			t.Fatal(i, err)
		}
		s.Close()
	}
}

func TestRegistryVersion(t *testing.T) {
	s, ctx := open(t), context.Background()
	var got []string
	s.OnNotify(func(ch, p string) { got = append(got, ch+":"+p) })
	lat := 61.1234
	e := RegistryEntry{Device: "d1", State: "bound", Type: "adapter", Lat: &lat, BindingVer: 2,
		Rules: json.RawMessage(`{"rated_current_a":16}`)}
	ok, prev, err := s.ApplyRegistry(ctx, e, time.Now())
	if err != nil || !ok || prev != "" {
		t.Fatal(ok, prev, err)
	}
	e.BindingVer = 1 // late
	if ok, _, _ := s.ApplyRegistry(ctx, e, time.Now()); ok {
		t.Fatal("older version applied")
	}
	e.BindingVer, e.State, e.Rules = 3, "unbound", nil
	ok, prev, err = s.ApplyRegistry(ctx, e, time.Now())
	if err != nil || !ok || prev != "bound" {
		t.Fatal(ok, prev, err)
	}
	r, _ := s.DeviceRules(ctx, "d1")
	if string(r) != `{"rated_current_a":16}` {
		t.Fatal("rules kept:", string(r))
	}
	bound, maxVer, unknown, err := s.RegistryStats(ctx)
	if err != nil || bound != 0 || maxVer != 3 || unknown != 0 {
		t.Fatal(bound, maxVer, unknown, err)
	}
	if err := s.RevokeDevice(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.BlockedDevices(ctx); len(b) != 1 || len(got) != 1 || got[0] != "blocked:d1" {
		t.Fatal(b, got)
	}
}

func TestLimitsAndAcks(t *testing.T) {
	s, ctx := open(t), context.Background()
	if err := s.EnsureDevice(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	id, err := s.AddSupplyLimit(ctx, "d1", 8, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.ActiveLimit(ctx, "d1")
	if err != nil || l == nil || l.CommandID != id || l.LimitA != 8 || time.Until(l.ExpiresAt) < 50*time.Second {
		t.Fatalf("%+v %v", l, err)
	}
	at := time.Now()
	c, err := s.AckCommands(ctx, []Ack{{CommandID: id, Device: "d1", Via: "loop", Applied: true, At: at},
		{CommandID: id, Device: "d1", Via: "pwm", Applied: true, At: at.Add(time.Second)}})
	if err != nil || len(c) != 1 || c[0].Via != "loop" {
		t.Fatal(c, err)
	}
	if c, _ := s.AckCommands(ctx, []Ack{{CommandID: id, Device: "d1", Via: "loop", Applied: true, At: at}}); len(c) != 0 {
		t.Fatal("repeat counted")
	}
	if d, _ := s.LimitDevices(ctx); len(d) != 1 {
		t.Fatal(d)
	}
	if n, err := s.CancelLimits(ctx, "d1"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if l, _ := s.ActiveLimit(ctx, "d1"); l != nil {
		t.Fatal("cancelled limit active")
	}
}

func TestFeedAndEnergy(t *testing.T) {
	s, ctx := open(t), context.Background()
	_ = s.EnsureDevice(ctx, "d1")
	rows := []DomainRow{{ID: "a", Type: "x", Device: "d1", DSeq: 1, Time: time.Now()}, {ID: "b", Type: "y", Time: time.Now()}}
	if n, err := s.InsertDomainEvents(ctx, rows); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if n, _ := s.InsertDomainEvents(ctx, rows); n != 0 {
		t.Fatal("duplicates inserted")
	}
	t0 := time.Now().Add(-time.Minute)
	err := s.AddTelemetryBatch(ctx, []TelemetryRow{
		{Device: "d1", At: t0.Add(time.Second), IA: []float64{10, 10, 10}, PW: 6900, EWh: 100},
		{Device: "d1", At: t0.Add(2 * time.Second), IA: []float64{10}, PW: 6900, EWh: 150},
		{Device: "d1", At: t0.Add(3 * time.Second), IA: []float64{10}, PW: 6900, EWh: 5}, // counter reset
		{Device: "d1", At: t0.Add(4 * time.Second), IA: []float64{10}, PW: 6900, EWh: 25},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := s.Energy(ctx, "d1", t0); err != nil || e != 70 {
		t.Fatal(e, err)
	}
	if err := s.AddEvents(ctx, []EventRow{{Device: "d1", Kind: "ev.plugged", At: t0}}); err != nil {
		t.Fatal(err)
	}
	if p, err := s.PluggedSince(ctx, "d1"); err != nil || p.UnixMicro() != t0.UnixMicro() {
		t.Fatal(p, err)
	}
}
