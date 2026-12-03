// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Commands besides the server:
//
//	kemi healthcheck                         the container healthcheck (no curl in the image)
//	kemi keys create NAME [--rights r,c,d]   a new API key, printed once
//	kemi keys list
//	kemi keys revoke NAME
//	kemi rebuild                             empty the read tables; the next start replays the feed
//
// The database: KEMI_DB (default /data/kemi.db), as for the server.

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/chargetronic/kemi.iso15118_server/internal/api"
	"github.com/chargetronic/kemi.iso15118_server/internal/projector"
	"github.com/chargetronic/kemi.iso15118_server/internal/store"
)

func command(args []string) int {
	ctx := context.Background()
	switch args[0] {
	case "healthcheck":
		c := http.Client{Timeout: 3 * time.Second}
		r, err := c.Get("http://" + localAddr(env("KEMI_API_ADDR", ":8080")) + "/health")
		if err != nil || r.StatusCode != 200 {
			return 1
		}
		return 0
	case "keys", "rebuild":
	default:
		fmt.Fprintln(os.Stderr, "usage: kemi [healthcheck | keys create NAME [--rights read,control,debug] | keys list | keys revoke NAME | rebuild]")
		return 2
	}
	db, err := store.Open(env("KEMI_DB", "/data/kemi.db"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "database:", err)
		return 1
	}
	defer db.Close()
	if args[0] == "rebuild" {
		if err := projector.New(db.DB(), nil).Reset(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("read tables emptied; Kemi replays the feed at its next start")
		return 0
	}
	if len(args) < 2 {
		return command([]string{"help"})
	}
	switch args[1] {
	case "create":
		fs := flag.NewFlagSet("keys create", flag.ContinueOnError)
		rights := fs.String("rights", "read", "comma-separated: "+strings.Join(api.Rights, ","))
		if len(args) < 3 || strings.HasPrefix(args[2], "-") {
			return command([]string{"help"})
		}
		if err := fs.Parse(args[3:]); err != nil {
			return 2
		}
		var rs []string
		for _, x := range strings.Split(*rights, ",") {
			if x = strings.TrimSpace(x); x != "" {
				rs = append(rs, x)
			}
		}
		key, err := api.CreateKey(ctx, db.DB(), args[2], rs, "cli")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Fprintln(os.Stderr, "Store it now: only its hash is kept.")
		fmt.Println(key)
	case "list":
		if err := api.ListKeys(ctx, db.DB(), os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "revoke":
		if len(args) < 3 {
			return command([]string{"help"})
		}
		ok, err := api.RevokeKey(ctx, db.DB(), args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !ok {
			fmt.Fprintln(os.Stderr, "no active key named", args[2])
			return 1
		}
		fmt.Println("revoked", args[2], "(Kemi stops accepting it within 30 s)")
	default:
		return command([]string{"help"})
	}
	return 0
}

// localAddr: a listen address as an address to call on this machine.
func localAddr(a string) string {
	if strings.HasPrefix(a, ":") {
		return "127.0.0.1" + a
	}
	return strings.Replace(a, "0.0.0.0", "127.0.0.1", 1)
}
