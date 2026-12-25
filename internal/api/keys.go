// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

// API keys: kept as SHA-256 in api_keys; the key itself is shown once.
// KEMI_API_KEYS ("name:key ...", e.g. set by the HEMS maker's installer)
// are taken over at start with all rights; one taken over this way and no
// longer listed is revoked at the next start.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

// NewKey: a random key.
func NewKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "km_" + base64.RawURLEncoding.EncodeToString(b)
}

func validRights(rights []string) error {
	if len(rights) == 0 {
		return fmt.Errorf("rights must be some of %s", strings.Join(Rights, ", "))
	}
	for _, r := range rights {
		ok := false
		for _, x := range Rights {
			ok = ok || r == x
		}
		if !ok {
			return fmt.Errorf("rights must be some of %s", strings.Join(Rights, ", "))
		}
	}
	return nil
}

// CreateKey stores a new key and returns it (shown once).
func CreateKey(ctx context.Context, db *sql.DB, name string, rights []string, source string) (string, error) {
	if err := validRights(rights); err != nil {
		return "", err
	}
	key := NewKey()
	h := hashKey(key)
	_, err := db.ExecContext(ctx, `INSERT INTO api_keys (name, prefix, hash, rights, source) VALUES (?, ?, ?, ?, ?)`,
		name, key[:8], h[:], strings.Join(rights, ","), source)
	return key, err
}

// RevokeKey: false when no active key has this name.
func RevokeKey(ctx context.Context, db *sql.DB, name string) (bool, error) {
	r, err := db.ExecContext(ctx, `UPDATE api_keys SET revoked_at = now_us() WHERE name = ? AND revoked_at IS NULL`, name)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// ListKeys writes the keys, one a line.
func ListKeys(ctx context.Context, db *sql.DB, w io.Writer) error {
	rows, err := db.QueryContext(ctx, `SELECT name, prefix, rights, source, revoked_at, last_used_at FROM api_keys ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, prefix, rights, source string
		var revoked, used sql.NullInt64
		if err := rows.Scan(&name, &prefix, &rights, &source, &revoked, &used); err != nil {
			return err
		}
		state, last := "active", "never used"
		if revoked.Valid {
			state = "revoked " + store.FromUS(revoked.Int64).Format("2006-01-02")
		}
		if used.Valid {
			last = "last used " + store.FromUS(used.Int64).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%-20s %s…  %-20s %-4s %-18s %s\n", name, prefix, rights, source, state, last)
	}
	return rows.Err()
}

// TakeOverEnvKeys: the keys of KEMI_API_KEYS, all rights, once each; earlier
// ones no longer listed are revoked. A listed name that already holds an
// earlier env key gets the new key (the installer or a desktop app may set
// a new key at a start). A key revoked with the CLI stays revoked while the
// same key is listed; a CLI key's name is not taken over.
func TakeOverEnvKeys(ctx context.Context, db *sql.DB, list string, log *slog.Logger) (int, error) {
	n := 0
	var listed [][]byte
	for _, pair := range strings.Fields(list) {
		name, key, _ := strings.Cut(pair, ":")
		if name == "" || len(key) < 16 {
			log.Warn("KEMI_API_KEYS: an entry is not name:key with a key of 16 characters or more; skipped")
			continue
		}
		h := hashKey(key)
		listed = append(listed, h[:])
		var source string
		var old []byte
		err := db.QueryRowContext(ctx, `SELECT source, hash FROM api_keys WHERE name = ?`, name).Scan(&source, &old)
		switch {
		case err == sql.ErrNoRows:
			r, err := db.ExecContext(ctx, `INSERT INTO api_keys (name, prefix, hash, rights, source) VALUES (?, ?, ?, ?, 'env')
				ON CONFLICT DO NOTHING`, name, key[:8], h[:], strings.Join(Rights, ","))
			if err != nil {
				return n, err
			}
			if a, _ := r.RowsAffected(); a > 0 {
				n++
			}
		case err != nil:
			return n, err
		case source != "env":
			log.Warn("KEMI_API_KEYS: the name is taken by a key made with the CLI; skipped", "name", name)
		case string(old) != string(h[:]):
			if _, err := db.ExecContext(ctx, `UPDATE api_keys SET prefix = ?, hash = ?, rights = ?, revoked_at = NULL,
				last_used_at = NULL, created_at = ? WHERE name = ?`, key[:8], h[:], strings.Join(Rights, ","),
				time.Now().UnixMicro(), name); err != nil {
				return n, err
			}
			log.Info("API key replaced from KEMI_API_KEYS", "name", name)
			n++
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT name, hash FROM api_keys WHERE source = 'env' AND revoked_at IS NULL`)
	if err != nil {
		return n, err
	}
	var gone []string
	for rows.Next() {
		var name string
		var h []byte
		if err := rows.Scan(&name, &h); err != nil {
			rows.Close()
			return n, err
		}
		keep := false
		for _, l := range listed {
			keep = keep || string(l) == string(h)
		}
		if !keep {
			gone = append(gone, name)
		}
	}
	rows.Close()
	for _, name := range gone {
		if _, err := db.ExecContext(ctx, `UPDATE api_keys SET revoked_at = ? WHERE name = ?`, time.Now().UnixMicro(), name); err != nil {
			return n, err
		}
		log.Warn("API key revoked: no longer in KEMI_API_KEYS", "name", name)
	}
	return n, nil
}
