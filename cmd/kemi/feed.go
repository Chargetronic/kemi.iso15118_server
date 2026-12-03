// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Feed writer: the feed events of the working state (statestore.go) into
// SQLite (domain_events), in the order they got their numbers, in batches
// every FEED_FLUSH_MS (100 ms). Imatra: a Valkey stream and the relay.
//
// The writer wakes the projector after each batch, so the read tables of
// the API trail the engine by a fraction of a second.

import (
	"context"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/events"
	"github.com/chargetronic/kemi.iso15118_server/internal/metrics"
	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

var (
	mFeedWritten = reg.Counter("kemi_feed_events_total", "Feed events written to the database.")
	mFeedLost    = reg.Counter("kemi_feed_lost_total", "Feed events lost: the writer could not keep up (system.events_gap).")
	mFeedLag     = reg.Histogram("kemi_feed_write_seconds", "Feed batch write to the database.", metrics.LatencyBuckets)
)

type feedWriter struct {
	in   chan []store.DomainRow
	wake chan struct{} // the projector: new events
}

// startFeedWriter: the writer runs until the process ends.
func (e *engine) startFeedWriter() *feedWriter {
	f := &feedWriter{in: make(chan []store.DomainRow, 4096), wake: make(chan struct{}, 1)}
	go f.run(e)
	return f
}

// put: called by the working state under its lock: never blocks for long.
// When the writer is that far behind (the database stalled for seconds),
// the batch is dropped and the gap reported in the feed.
func (f *feedWriter) put(rows []store.DomainRow) {
	select {
	case f.in <- rows:
		return
	default:
	}
	t := time.NewTimer(2 * time.Second)
	defer t.Stop()
	select {
	case f.in <- rows:
	case <-t.C:
		mFeedLost.Add(uint64(len(rows)))
		from, to := rows[0].Time, rows[len(rows)-1].Time
		gap := store.DomainRow{ID: "gap:" + store.NewID(), Type: events.EventsGap, SchemaVer: events.SchemaVer,
			Time: time.Now().UTC(), Data: []byte(`{"from":"` + from.UTC().Format(time.RFC3339Nano) +
				`","to":"` + to.UTC().Format(time.RFC3339Nano) + `","lost":` + itoa(len(rows)) + `}`)}
		go func() { f.in <- []store.DomainRow{gap} }()
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for ; n > 0; n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	return string(b[i:])
}

func (f *feedWriter) run(e *engine) {
	every := time.Duration(envF("FEED_FLUSH_MS", 100)) * time.Millisecond
	tick := time.NewTicker(every)
	defer tick.Stop()
	var buf []store.DomainRow
	flush := func() {
		for len(buf) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			t0 := time.Now()
			_, err := e.db.InsertDomainEvents(ctx, buf)
			cancel()
			if err == nil {
				mFeedLag.Observe(time.Since(t0))
				mFeedWritten.Add(uint64(len(buf)))
				buf = buf[:0]
				select {
				case f.wake <- struct{}{}:
				default:
				}
				return
			}
			// the feed must not lose what it has: retried; new events wait in the channel
			e.log.Error("feed batch", "events", len(buf), "err", err)
			time.Sleep(time.Second)
		}
	}
	for {
		select {
		case rows := <-f.in:
			buf = append(buf, rows...)
			if len(buf) >= 1000 {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}
