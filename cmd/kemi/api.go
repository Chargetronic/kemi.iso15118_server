// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// The local API /v1 in this process (internal/api), on KEMI_API_ADDR
// (:8080). Plain HTTP in the home's network with a key per client; a HEMS
// maker who exposes it further puts its own TLS in front.

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/api"
	"github.com/chargetronic/kemi.iso15118_server/internal/projector"
)

func (e *engine) serveAPI(proj *projector.Projector) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if n, err := api.TakeOverEnvKeys(ctx, e.db.DB(), os.Getenv("KEMI_API_KEYS"), e.log); err != nil {
		e.log.Error("KEMI_API_KEYS", "err", err)
	} else if n > 0 {
		e.log.Warn("API keys taken over from KEMI_API_KEYS (all rights)", "n", n)
	}
	cancel()
	dev := map[string]any{"loop_sample_s": e.dev.SampleS, "ttl_s": e.dev.TTLS, "heartbeat_s": e.dev.HeartbeatS,
		"term_backup_s": e.dev.TermBackupS, "trace": e.dev.Trace, "cache_enabled": e.dev.CacheEnabled,
		"digital_mode": e.dev.DigitalMode, "hlc_wait_s": e.dev.HLCWaitS, "telemetry_s": e.dev.TelemetryS,
		"soc_final": e.dev.SoCFinal, "soc_final_wait_s": e.dev.SoCFinalWaitS}
	def := api.Defaults{MaxCurrentA: e.def.MaxCurrentA, Phases: e.def.Phases, NominalVoltageV: e.def.NominalVoltageV,
		EVSEID: os.Getenv("EVSE_ID"), TTLRenewS: int(e.renew.Seconds()), Device: dev}
	health := func() map[string]string {
		m := map[string]string{"mqtt": "ok"}
		if e.client == nil || !e.client.IsConnectionOpen() {
			m["mqtt"] = "error: not connected to the broker"
		}
		return m
	}
	srv := api.New(e.db, e.log, def, health)
	addr := env("KEMI_API_ADDR", ":8080")
	e.log.Info("local API", "addr", addr)
	if err := (&http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}).ListenAndServe(); err != nil {
		e.log.Error("local API", "err", err)
		os.Exit(1)
	}
}
