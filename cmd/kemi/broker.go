// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// Built-in broker (KEMI_BROKER=embedded, 14.12.2026): for a host without
// Mosquitto, such as a Windows PC. It does what deploy/kemi-run.sh sets up in
// Mosquitto:
//
//   - devices on KEMI_DEVICE_BIND (default :8883): TLS 1.2+, a client
//     certificate under ca.crt is required, the identity is the certificate's
//     CN, each device may use only dev/<CN>/#, and the devices on the block
//     list (svc/blocked) none;
//   - this process on 127.0.0.1:MQTT_PORT (default 1883): user "server",
//     password MQTT_SERVER_PASSWORD, topics dev/#, svc/#, registry/#;
//   - PKI_MODE=layer with bridge.crt: an outbound connection to the service
//     layer (KEMI_LAYER_HOST:KEMI_LAYER_PORT) that brings
//     cloud/<cloud id>/registry/# in as registry/#, retained as published.
//
// The broker keeps its state in memory: after a restart the devices and the
// layer publish their retained messages again.

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

const (
	listenerDevices = "devices"
	listenerServer  = "server"
)

// startBroker starts the built-in broker when KEMI_BROKER=embedded.
func startBroker(log *slog.Logger) error {
	if env("KEMI_BROKER", "external") != "embedded" {
		return nil
	}
	pki := env("KEMI_PKI_DIR", "/data/pki")
	password := os.Getenv("MQTT_SERVER_PASSWORD")
	if len(password) < 16 {
		return errors.New("KEMI_BROKER=embedded: set MQTT_SERVER_PASSWORD (16 characters or more)")
	}
	pool := x509.NewCertPool()
	ca, err := os.ReadFile(filepath.Join(pki, "ca.crt"))
	if err != nil || !pool.AppendCertsFromPEM(ca) {
		return fmt.Errorf("built-in broker: no CA in %s/ca.crt", pki)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(pki, "broker.crt"), filepath.Join(pki, "broker.key"))
	if err != nil {
		return fmt.Errorf("built-in broker: %w", err)
	}
	s := mochi.New(&mochi.Options{InlineClient: true, Logger: log.With("part", "broker")})
	h := &brokerHook{password: []byte(password), blocked: map[string]bool{}, log: log}
	if err := s.AddHook(h, nil); err != nil {
		return err
	}
	dev := listeners.NewTCP(listeners.Config{ID: listenerDevices, Address: env("KEMI_DEVICE_BIND", ":8883"),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
			ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}})
	srv := listeners.NewTCP(listeners.Config{ID: listenerServer, Address: "127.0.0.1:" + env("MQTT_PORT", "1883")})
	for _, l := range []*listeners.TCP{dev, srv} {
		if err := s.AddListener(l); err != nil {
			return fmt.Errorf("built-in broker: %w", err)
		}
	}
	// the block list the engine publishes (block.go) closes the devices' topics
	if err := s.Subscribe(BlockedTopic, 1, func(_ *mochi.Client, _ packets.Subscription, pk packets.Packet) {
		h.setBlocked(string(pk.Payload))
	}); err != nil {
		return err
	}
	if err := s.Serve(); err != nil {
		return err
	}
	log.Info("built-in broker", "devices", env("KEMI_DEVICE_BIND", ":8883"), "server", "127.0.0.1:"+env("MQTT_PORT", "1883"))
	if env("PKI_MODE", "own") == "layer" {
		if _, err := os.Stat(filepath.Join(pki, "bridge.crt")); err == nil {
			if err := startBridge(s, pki, log); err != nil {
				return err
			}
		}
	}
	return nil
}

// brokerHook: who may connect and which topics each may use.
type brokerHook struct {
	mochi.HookBase
	password []byte
	log      *slog.Logger
	mu       sync.RWMutex
	blocked  map[string]bool
}

func (h *brokerHook) ID() string { return "kemi" }

func (h *brokerHook) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck
}

// deviceCN: the CN of a device's client certificate ("" when none).
func deviceCN(cl *mochi.Client) string {
	c, ok := cl.Net.Conn.(*tls.Conn)
	if !ok {
		return ""
	}
	if st := c.ConnectionState(); len(st.PeerCertificates) > 0 {
		return st.PeerCertificates[0].Subject.CommonName
	}
	return ""
}

func (h *brokerHook) OnConnectAuthenticate(cl *mochi.Client, pk packets.Packet) bool {
	switch {
	case cl.Net.Inline:
		return true
	case cl.Net.Listener == listenerServer:
		return string(pk.Connect.Username) == "server" && bytes.Equal(pk.Connect.Password, h.password)
	case cl.Net.Listener == listenerDevices:
		cn := deviceCN(cl)
		if cn == "" || cn == "server" || cn == "layer" || cn == "kemi" {
			return false
		}
		h.mu.RLock()
		defer h.mu.RUnlock()
		return !h.blocked[cn]
	}
	return false
}

func (h *brokerHook) OnACLCheck(cl *mochi.Client, topic string, _ bool) bool {
	switch {
	case cl.Net.Inline:
		return true
	case cl.Net.Listener == listenerServer:
		return strings.HasPrefix(topic, "dev/") || strings.HasPrefix(topic, "svc/") || strings.HasPrefix(topic, "registry/")
	case cl.Net.Listener == listenerDevices:
		cn := deviceCN(cl)
		h.mu.RLock()
		defer h.mu.RUnlock()
		return cn != "" && !h.blocked[cn] && strings.HasPrefix(topic, "dev/"+cn+"/")
	}
	return false
}

// setBlocked takes the list as published: "v1 <id> <id> ...".
func (h *brokerHook) setBlocked(list string) {
	m := map[string]bool{}
	for _, id := range strings.Fields(list) {
		if id != "v1" {
			m[id] = true
		}
	}
	h.mu.Lock()
	h.blocked = m
	h.mu.Unlock()
	h.log.Info("built-in broker: block list", "blocked", len(m))
}

// startBridge: the layer's registry for this Kemi into the built-in broker.
func startBridge(s *mochi.Server, pki string, log *slog.Logger) error {
	host := os.Getenv("KEMI_LAYER_HOST")
	if host == "" {
		return errors.New("built-in broker: set KEMI_LAYER_HOST (the service layer's broker) for the bridge")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(pki, "bridge.crt"), filepath.Join(pki, "bridge.key"))
	if err != nil {
		return fmt.Errorf("bridge: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return fmt.Errorf("bridge: %w", err)
	}
	cloud := leaf.Subject.CommonName
	if cloud == "" || strings.ContainsAny(cloud, "/#+ ") {
		return fmt.Errorf("bridge.crt: unusable CN %q", cloud)
	}
	pool := x509.NewCertPool()
	if b, err := os.ReadFile(filepath.Join(pki, "layer-ca.crt")); err != nil || !pool.AppendCertsFromPEM(b) {
		return fmt.Errorf("bridge: no layer CA in %s/layer-ca.crt", pki)
	}
	prefix := "cloud/" + cloud + "/"
	opts := paho.NewClientOptions().
		AddBroker(fmt.Sprintf("ssl://%s:%s", host, env("KEMI_LAYER_PORT", "8883"))).
		SetClientID("kemi-" + cloud).
		SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{cert}}).
		SetCleanSession(false).
		SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(10 * time.Second).
		SetMaxReconnectInterval(300 * time.Second).
		SetKeepAlive(60 * time.Second).
		SetOrderMatters(true)
	opts.SetOnConnectHandler(func(c paho.Client) {
		log.Info("bridge to the service layer up", "cloud", cloud)
		c.Subscribe(prefix+"registry/#", 1, func(_ paho.Client, m paho.Message) {
			if err := s.Publish(strings.TrimPrefix(m.Topic(), prefix), m.Payload(), m.Retained(), 1); err != nil {
				log.Warn("bridge: publish", "topic", m.Topic(), "err", err)
			}
		})
	})
	opts.SetConnectionLostHandler(func(_ paho.Client, err error) { log.Warn("bridge to the service layer lost", "err", err) })
	paho.NewClient(opts).Connect() // retries by itself
	log.Info("bridge to the service layer", "host", host, "cloud", cloud)
	return nil
}
