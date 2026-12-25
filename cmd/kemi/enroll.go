// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Enrollment at the service layer (14.12.2026): with KEMI_ENROLL_KEY (a
// registration key from the layer's account) and KEMI_ENROLL_URL (the
// layer's POST /enroll/v1/server), Kemi registers itself as a HEMS at every
// start and puts the layer's files into KEMI_PKI_DIR (what "kemi-pki import"
// takes): ca.crt, broker.crt + broker.key, bridge.crt + bridge.key,
// layer-ca.crt, and enrollment.json (the HEMS code the user enters in the
// account, the cloud id, the devices' address).
//
// Its own keys are made once and kept, so enrolling again is the same HEMS
// (same id, no quota spent) with fresh certificates and the present
// home-network addresses (KEMI_LAN_ADDRS, else this host's private
// addresses). If the layer cannot be reached, the files of the last
// enrollment are used.
//
// KEMI_ENROLL_SIMULATOR=true: a simulator (a demo HEMS for tests); it takes
// only a demo key (prefix demo_), and the layer checks that too.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// version: set at build time (-ldflags "-X main.version=...").
var version = "dev"

// DemoKeyPrefix: a demo registration key starts so.
const DemoKeyPrefix = "demo_"

// Enrollment: what enrollment.json keeps (the layer's answer without certificates).
type Enrollment struct {
	CloudID     string    `json:"cloud_id"`
	HEMSCode    string    `json:"hems_code"`
	Demo        bool      `json:"demo"`
	Address     string    `json:"address"`
	LayerBroker string    `json:"layer_broker"`
	LANAddrs    []string  `json:"lan_addrs"`
	At          time.Time `json:"at"`
}

type enrollAnswer struct {
	Enrollment
	CA         string `json:"ca"`
	BrokerCert string `json:"broker_cert"`
	ClientCert string `json:"client_cert"`
	LayerCA    string `json:"layer_ca"`
	Error      string `json:"error"`
}

// enroll runs at start when KEMI_ENROLL_KEY is set.
func enroll(log *slog.Logger) error {
	key := strings.TrimSpace(os.Getenv("KEMI_ENROLL_KEY"))
	if key == "" {
		return nil
	}
	url := os.Getenv("KEMI_ENROLL_URL")
	if url == "" {
		return errors.New("KEMI_ENROLL_KEY is set: set KEMI_ENROLL_URL (the service layer's /enroll/v1/server)")
	}
	sim := env("KEMI_ENROLL_SIMULATOR", "false") == "true"
	if sim && !strings.HasPrefix(key, DemoKeyPrefix) {
		return errors.New("a simulator takes only a demo key (" + DemoKeyPrefix + "...)")
	}
	pki := env("KEMI_PKI_DIR", "/data/pki")
	if err := os.MkdirAll(pki, 0o700); err != nil {
		return err
	}
	own, err := loadOrMakeKey(filepath.Join(pki, "bridge.key"))
	if err != nil {
		return err
	}
	brk, err := loadOrMakeKey(filepath.Join(pki, "broker.key"))
	if err != nil {
		return err
	}
	lan := lanAddrs()
	if len(lan) == 0 {
		return errors.New("no address in the home network (set KEMI_LAN_ADDRS)")
	}
	q := map[string]any{"v": 1, "key": key, "kind": "hems", "name": env("KEMI_NAME", "Kemi"), "version": version,
		"csr": csr(own), "broker_csr": csr(brk), "lan_addrs": lan, "simulator": sim}
	if s := os.Getenv("KEMI_SERIAL"); s != "" {
		q["serial"] = s
	}
	a, err := postEnroll(url, q)
	if err != nil {
		var refused *enrollRefused
		if errors.As(err, &refused) {
			return err // the layer said no: do not run on old files
		}
		if _, e := os.Stat(filepath.Join(pki, "enrollment.json")); e == nil {
			log.Warn("enrollment: the service layer not reached, the last enrollment is used", "err", err)
			return useEnrollment(pki)
		}
		return err
	}
	files := map[string]string{"ca.crt": a.CA, "broker.crt": a.BrokerCert, "bridge.crt": a.ClientCert, "layer-ca.crt": a.LayerCA}
	for name, body := range files {
		if body == "" {
			return fmt.Errorf("enrollment: no %s in the answer", name)
		}
		if err := writeFile(filepath.Join(pki, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	a.Enrollment.LANAddrs, a.Enrollment.At = lan, time.Now().UTC()
	b, _ := json.MarshalIndent(a.Enrollment, "", "  ")
	if err := writeFile(filepath.Join(pki, "enrollment.json"), b, 0o644); err != nil {
		return err
	}
	log.Info("enrolled at the service layer", "cloud", a.CloudID, "hems_code", a.HEMSCode, "address", a.Address, "demo", a.Demo)
	return useEnrollment(pki)
}

// useEnrollment: the broker and the bridge work in layer mode with these files.
func useEnrollment(pki string) error {
	b, err := os.ReadFile(filepath.Join(pki, "enrollment.json"))
	if err != nil {
		return err
	}
	var e Enrollment
	if err := json.Unmarshal(b, &e); err != nil {
		return err
	}
	os.Setenv("PKI_MODE", "layer")
	if host, port, err := net.SplitHostPort(e.LayerBroker); err == nil && os.Getenv("KEMI_LAYER_HOST") == "" {
		os.Setenv("KEMI_LAYER_HOST", host)
		os.Setenv("KEMI_LAYER_PORT", port)
	}
	return nil
}

type enrollRefused struct {
	code int
	msg  string
}

func (e *enrollRefused) Error() string {
	return fmt.Sprintf("enrollment refused (%d): %s", e.code, e.msg)
}

func postEnroll(url string, q map[string]any) (*enrollAnswer, error) {
	body, _ := json.Marshal(q)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var a enrollAnswer
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	_ = json.Unmarshal(raw, &a)
	switch {
	case res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests:
		msg := a.Error
		if msg == "" {
			msg = res.Status
		}
		return nil, &enrollRefused{res.StatusCode, msg}
	case res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated:
		return nil, fmt.Errorf("enrollment: %s %s", res.Status, a.Error)
	}
	return &a, nil
}

// lanAddrs: KEMI_LAN_ADDRS, else this host's private IPv4 addresses (first: the devices' address).
func lanAddrs() []string {
	if v := strings.Fields(os.Getenv("KEMI_LAN_ADDRS")); len(v) > 0 {
		return v
	}
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() && len(out) < 8 {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func loadOrMakeKey(path string) (*ecdsa.PrivateKey, error) {
	if b, err := os.ReadFile(path); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if k, err := x509.ParseECPrivateKey(blk.Bytes); err == nil {
				return k, nil
			}
			if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
				if ec, ok := k.(*ecdsa.PrivateKey); ok {
					return ec, nil
				}
			}
		}
		return nil, fmt.Errorf("%s: not an EC key", path)
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, _ := x509.MarshalECPrivateKey(k)
	return k, writeFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

func csr(k *ecdsa.PrivateKey) string {
	der, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "kemi"}}, k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

// writeFile: a new file, then rename (no half-written file after a crash).
func writeFile(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
