// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Station settings with the limit in force: in the engine's memory
// (caches.go). Imatra keeps a shared record per device in Valkey for its
// several instances and for activation sends; one Kemi process needs
// neither.

import (
	"context"

	"github.com/chargetronic/kemi.iso15118_server/internal/secc"
	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

// whyResend: refresh reason of a pair sent again on purpose (Imatra: an
// activation resent); kept for the code taken from Imatra.
const whyResend = "resend"

// configAndOpen: the station settings; the open session is read by the caller.
func (e *engine) configAndOpen(ctx context.Context, device, _ string) (secc.Config, []store.OpenSession, bool) {
	return e.stationConfig(ctx, device), nil, false
}

// plugEnergy: energy and duration of the plug-in ending now (memory).
func (e *engine) plugEnergy(_ context.Context, device string) (wh float64, seconds int, ok bool) {
	if m, is := e.st.(*memState); is {
		return m.plugEnergy(device)
	}
	return 0, 0, false
}

func b01(b bool) int {
	if b {
		return 1
	}
	return 0
}
