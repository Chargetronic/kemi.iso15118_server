// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package store

import (
	"context"
	"testing"
	"time"
)

func TestPhasesBoth(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	dev := "t-phases-1"
	if err := s.EnsureDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.SetPlugIn(ctx, dev, &now); err != nil {
		t.Fatal(err)
	}
	if b, err := s.PhasesBoth(ctx, dev); err != nil || b {
		t.Fatalf("new plug-in: %v %v", b, err)
	}
	if ch, err := s.SetPhasesBoth(ctx, dev); err != nil || !ch {
		t.Fatalf("first set: %v %v", ch, err)
	}
	if ch, _ := s.SetPhasesBoth(ctx, dev); ch {
		t.Fatal("second set reported as a change")
	}
	if b, _ := s.PhasesBoth(ctx, dev); !b {
		t.Fatal("not set")
	}
	if err := s.SetPlugIn(ctx, dev, nil); err != nil { // unplugged
		t.Fatal(err)
	}
	if b, _ := s.PhasesBoth(ctx, dev); b {
		t.Fatal("kept after the unplug")
	}
	if b, err := s.PhasesBoth(ctx, "t-phases-none"); err != nil || b {
		t.Fatalf("unknown device: %v %v", b, err)
	}
}
