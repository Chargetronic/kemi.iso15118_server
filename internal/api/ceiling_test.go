// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

// ADR-006: the device's rating lowers the static ceiling (a limit above it:
// 422); the station's own PWM varies, so a limit above it is accepted and the
// device shows what holds; applied_a from the device's power ack.
func TestStationCeiling(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	dev := "dev-ceiling"
	if err := st.EnsureDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	r, p, pwm := 20.0, 1, 13.2
	if _, err := st.SetRating(ctx, dev, &r, &p); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetStationMax(ctx, dev, &pwm); err != nil {
		t.Fatal(err)
	}
	key, err := CreateKey(ctx, st.DB(), "t-control", []string{"read", "control"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		Defaults{MaxCurrentA: 32, Phases: 3, NominalVoltageV: 230}, nil).Handler())
	defer srv.Close()
	do := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-API-Key", key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	if c, _ := do("POST", "/v1/devices/"+dev+"/limit", `{"limit_a": 25, "duration_s": 60}`); c != 422 {
		t.Fatalf("above rated_a: %d", c)
	}
	c, out := do("POST", "/v1/devices/"+dev+"/limit", `{"limit_a": 16, "duration_s": 60}`)
	if c != 202 {
		t.Fatalf("above the station's PWM: %d %v", c, out)
	}
	if _, err := st.DB().Exec(`UPDATE limits SET applied_a = 13.2 WHERE device_id = ?`, dev); err != nil {
		t.Fatal(err)
	}
	_, d := do("GET", "/v1/devices/"+dev, "")
	if d["station_max_a"] != 20.0 || d["rated_a"] != 20.0 || d["phases"] != 1.0 || d["station_pwm_a"] != 13.2 ||
		d["ceiling_a"] != 13.2 || d["ceiling_source"] != "station_pwm" {
		t.Fatalf("device %v", d)
	}
	if l, _ := d["limit"].(map[string]any); l["limit_a"] != 16.0 || l["applied_a"] != 13.2 {
		t.Fatalf("limit %v", d["limit"])
	}
	if _, err := st.SetStationMax(ctx, dev, nil); err != nil {
		t.Fatal(err)
	}
	if _, d = do("GET", "/v1/devices/"+dev, ""); d["ceiling_a"] != 20.0 || d["ceiling_source"] != "rated_a" || d["station_pwm_a"] != nil {
		t.Fatalf("without the station's PWM %v", d)
	}
}
