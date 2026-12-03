// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Presence writer (10.11.2026, ADR-002): a device's status report (connect,
// heartbeat, last will) updated devices.online / status / last_seen_at with
// one database write on the device's worker; a mass reconnect then held every
// worker on Postgres, like the unplugs did. Now the latest report of each
// device is kept here and written in one statement every PRESENCE_FLUSH_MS
// (500 ms) . The feed events device.online /
// device.offline go to the feed at once, as before.
//
// Only what is news is written: online / offline, a (re)connect, another
// software or settings version; a heartbeat that only says "still here"
// moves last_seen_at at most every PRESENCE_SEEN_S (300 s). At 20 000
// devices that is a few writes a second instead of ~330. Devices with the debug journal: every report, as before.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

type presenceWriter struct {
	mu      sync.Mutex
	last    map[string]store.Presence // device -> latest report to write
	written map[string]presenceSeen   // device -> what this instance wrote last
	seen    time.Duration
	always  func(store.Presence) bool
}

type presenceSeen struct {
	key string // online + versions
	at  time.Time
}

// presenceKey: the fields of a status report that are news when they change.
func presenceKey(x store.Presence) string {
	var st map[string]any
	_ = json.Unmarshal(x.Status, &st)
	k := fmt.Sprint(x.Online)
	for _, f := range []string{"sw", "fw", "firmware", "platform", "config_ver", "config_rev"} {
		if v, ok := st[f]; ok {
			k += "|" + fmt.Sprint(v)
		}
	}
	return k
}

func (e *engine) startPresenceWriter() *presenceWriter {
	p := &presenceWriter{last: map[string]store.Presence{}, written: map[string]presenceSeen{},
		seen:   time.Duration(envF("PRESENCE_SEEN_S", 300)) * time.Second,
		always: func(x store.Presence) bool { return e.journal(x.Device) }}
	every := time.Duration(envF("PRESENCE_FLUSH_MS", 500)) * time.Millisecond
	go func() {
		for range time.Tick(every) {
			p.mu.Lock()
			if len(p.last) == 0 {
				p.mu.Unlock()
				continue
			}
			batch := make([]store.Presence, 0, len(p.last))
			for _, x := range p.last {
				batch = append(batch, x)
			}
			p.last = map[string]store.Presence{}
			p.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := e.db.SetPresenceBatch(ctx, batch); err != nil {
				e.log.Error("presence batch", "devices", len(batch), "err", err)
				p.mu.Lock() // kept for the next round unless a newer report came
				for _, x := range batch {
					if _, newer := p.last[x.Device]; !newer {
						p.last[x.Device] = x
					}
				}
				p.mu.Unlock()
			}
			cancel()
		}
	}()
	return p
}

// put: the device's latest report, if it is news (see above); an older one
// still waiting is replaced: only the newest of one device counts.
func (p *presenceWriter) put(x store.Presence, connect bool) {
	key := presenceKey(x)
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.written[x.Device]
	if ok && !connect && w.key == key && x.At.Sub(w.at) < p.seen && !p.always(x) {
		if _, waiting := p.last[x.Device]; !waiting {
			return // a heartbeat with nothing new
		}
	}
	p.written[x.Device] = presenceSeen{key: key, at: x.At}
	p.last[x.Device] = x
}
