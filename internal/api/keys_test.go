// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

func TestTakeOverEnvKeys(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "kemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, ctx := s.DB(), context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	valid := func(key string) bool {
		h := hashKey(key)
		var n int
		db.QueryRowContext(ctx, `SELECT count(*) FROM api_keys WHERE hash = ? AND revoked_at IS NULL`, h[:]).Scan(&n)
		return n == 1
	}
	take := func(list string, want int) {
		t.Helper()
		n, err := TakeOverEnvKeys(ctx, db, list, log)
		if err != nil || n != want {
			t.Fatalf("%q: %d %v, want %d", list, n, err, want)
		}
	}

	take("app:aaaaaaaaaaaaaaaa", 1)
	take("app:aaaaaaaaaaaaaaaa", 0) // the same start again
	if !valid("aaaaaaaaaaaaaaaa") {
		t.Fatal("first key not valid")
	}
	// a new key under the same name replaces the earlier one
	take("app:bbbbbbbbbbbbbbbb", 1)
	if !valid("bbbbbbbbbbbbbbbb") || valid("aaaaaaaaaaaaaaaa") {
		t.Fatal("key not replaced")
	}
	// a key revoked with the CLI stays revoked while the same key is listed
	if _, err := db.ExecContext(ctx, `UPDATE api_keys SET revoked_at = now_us() WHERE name = 'app'`); err != nil {
		t.Fatal(err)
	}
	take("app:bbbbbbbbbbbbbbbb", 0)
	if valid("bbbbbbbbbbbbbbbb") {
		t.Fatal("revoked key back")
	}
	// a key no longer listed is revoked
	take("app:cccccccccccccccc other:dddddddddddddddd", 2)
	take("other:dddddddddddddddd", 0)
	if valid("cccccccccccccccc") || !valid("dddddddddddddddd") {
		t.Fatal("unlisted key not revoked")
	}
	// a CLI key's name is not taken over
	if _, err := db.ExecContext(ctx, `INSERT INTO api_keys (name, prefix, hash, rights) VALUES ('ops', 'x', x'01', 'read')`); err != nil {
		t.Fatal(err)
	}
	take("ops:eeeeeeeeeeeeeeee other:dddddddddddddddd", 0)
	if valid("eeeeeeeeeeeeeeee") {
		t.Fatal("CLI name taken over")
	}
}
