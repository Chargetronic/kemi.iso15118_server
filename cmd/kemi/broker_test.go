// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func newTestCA(t *testing.T, cn string) *testCA {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &testCA{c, k, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// sign: a certificate for pub (client or server).
func (ca *testCA) sign(t *testing.T, cn string, pub any, server bool) string {
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if server {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, pub, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func pubOfCSR(t *testing.T, s string) any {
	b, _ := pem.Decode([]byte(s))
	r, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return r.PublicKey
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
}

// A simulator enrolls with a demo key only; then the built-in broker lets a
// device use only its own topics and none once it is blocked.
func TestEnrollAndBroker(t *testing.T) {
	cloud, layer := newTestCA(t, "cloud root"), newTestCA(t, "layer")
	var asked map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &asked)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"v": 1, "cloud_id": "hems-abc", "kind": "hems", "demo": true,
			"address": "192.168.1.20:8883", "hems_code": "H7K2M9", "layer_broker": "layer.example:8883",
			"ca": cloud.pem, "broker_cert": cloud.sign(t, "broker", pubOfCSR(t, asked["broker_csr"].(string)), true),
			"client_cert": layer.sign(t, "hems-abc", pubOfCSR(t, asked["csr"].(string)), false), "layer_ca": layer.pem})
	}))
	defer fake.Close()
	pki := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("KEMI_PKI_DIR", pki)
	t.Setenv("KEMI_ENROLL_URL", fake.URL)
	t.Setenv("KEMI_ENROLL_SIMULATOR", "true")
	t.Setenv("KEMI_LAN_ADDRS", "192.168.1.20")
	t.Setenv("KEMI_LAYER_HOST", "")
	t.Setenv("PKI_MODE", "own")

	t.Setenv("KEMI_ENROLL_KEY", "ctk_k1234567_secret")
	if err := enroll(log); err == nil || !strings.Contains(err.Error(), "demo key") {
		t.Fatalf("a real key taken by a simulator: %v", err)
	}
	t.Setenv("KEMI_ENROLL_KEY", "demo_k1234567_secret")
	if err := enroll(log); err != nil {
		t.Fatal(err)
	}
	if asked["simulator"] != true || asked["kind"] != "hems" || os.Getenv("PKI_MODE") != "layer" || os.Getenv("KEMI_LAYER_HOST") != "layer.example" {
		t.Fatalf("asked %v, mode %s, layer %s", asked, os.Getenv("PKI_MODE"), os.Getenv("KEMI_LAYER_HOST"))
	}
	var e Enrollment
	b, _ := os.ReadFile(filepath.Join(pki, "enrollment.json"))
	if json.Unmarshal(b, &e) != nil || e.HEMSCode != "H7K2M9" {
		t.Fatalf("enrollment.json: %s", b)
	}
	own, _ := os.ReadFile(filepath.Join(pki, "bridge.key"))
	if err := enroll(log); err != nil { // again: the same own key
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(pki, "bridge.key")); string(again) != string(own) {
		t.Fatal("own key changed on enrolling again")
	}

	// the broker (no bridge in this test)
	os.Remove(filepath.Join(pki, "bridge.crt"))
	dport, sport := freePort(t), freePort(t)
	t.Setenv("KEMI_BROKER", "embedded")
	t.Setenv("KEMI_DEVICE_BIND", "127.0.0.1:"+dport)
	t.Setenv("MQTT_PORT", sport)
	t.Setenv("MQTT_SERVER_PASSWORD", "0123456789abcdef0123")
	if err := startBroker(log); err != nil {
		t.Fatal(err)
	}
	server := connect(t, paho.NewClientOptions().AddBroker("tcp://127.0.0.1:"+sport).SetClientID("srv").
		SetUsername("server").SetPassword("0123456789abcdef0123"))
	got := make(chan string, 10)
	server.Subscribe("dev/#", 1, func(_ paho.Client, m paho.Message) { got <- m.Topic() }).Wait()

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(cloud.pem))
	device := func(id string) paho.Client {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		c, _ := tls.X509KeyPair([]byte(cloud.sign(t, id, &k.PublicKey, false)), keyPEM(k))
		return connect(t, paho.NewClientOptions().AddBroker("ssl://127.0.0.1:"+dport).SetClientID(id).
			SetTLSConfig(&tls.Config{RootCAs: pool, Certificates: []tls.Certificate{c}}))
	}
	d := device("dev-one")
	d.Publish("dev/dev-two/status", 0, false, "x").Wait()  // not its own: dropped (QoS 1 would also close the connection)
	d.Publish("dev/dev-one/status", 1, false, "ok").Wait() // its own
	if tp := wait(t, got); tp != "dev/dev-one/status" {
		t.Fatalf("got %s", tp)
	}
	// a wrong password, no certificate: refused
	if c := paho.NewClient(paho.NewClientOptions().AddBroker("tcp://127.0.0.1:" + sport).SetUsername("server").SetPassword("wrong")); c.Connect().WaitTimeout(3*time.Second) && c.IsConnected() {
		t.Fatal("wrong password accepted")
	}
	// blocked: a new connection of the device is refused
	server.Publish(BlockedTopic, 1, true, "v1 dev-one").Wait()
	time.Sleep(200 * time.Millisecond)
	d.Disconnect(0)
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c, _ := tls.X509KeyPair([]byte(cloud.sign(t, "dev-one", &k.PublicKey, false)), keyPEM(k))
	blocked := paho.NewClient(paho.NewClientOptions().AddBroker("ssl://127.0.0.1:" + dport).SetClientID("dev-one").
		SetTLSConfig(&tls.Config{RootCAs: pool, Certificates: []tls.Certificate{c}}))
	if blocked.Connect().WaitTimeout(3*time.Second) && blocked.IsConnected() {
		t.Fatal("a blocked device connected")
	}
}

func keyPEM(k *ecdsa.PrivateKey) []byte {
	der, _ := x509.MarshalECPrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func connect(t *testing.T, o *paho.ClientOptions) paho.Client {
	c := paho.NewClient(o)
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatalf("connect: %v", tok.Error())
	}
	t.Cleanup(func() { c.Disconnect(0) })
	return c
}

func wait(t *testing.T, ch chan string) string {
	select {
	case s := <-ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("nothing arrived")
		return ""
	}
}

// The bridge brings the layer's registry for this HEMS in as registry/#.
func TestBridge(t *testing.T) {
	cloud, layer := newTestCA(t, "cloud root"), newTestCA(t, "layer")
	pki := t.TempDir()
	put := func(name, body string) {
		if err := os.WriteFile(filepath.Join(pki, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ck, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	put("ca.crt", cloud.pem)
	put("broker.crt", cloud.sign(t, "broker", &bk.PublicKey, true))
	put("broker.key", string(keyPEM(bk)))
	put("bridge.crt", layer.sign(t, "hems-abc", &ck.PublicKey, false))
	put("bridge.key", string(keyPEM(ck)))
	put("layer-ca.crt", layer.pem)

	// the layer's broker: TLS, client certificates under the layer's CA
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	lc, _ := tls.X509KeyPair([]byte(layer.sign(t, "layer broker", &lk.PublicKey, true)), keyPEM(lk))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(layer.pem))
	lport := freePort(t)
	ls := mochi.New(&mochi.Options{InlineClient: true})
	ls.AddHook(new(allowAll), nil)
	ls.AddListener(listeners.NewTCP(listeners.Config{ID: "l", Address: "127.0.0.1:" + lport,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{lc}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}}))
	if err := ls.Serve(); err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	ls.Publish("cloud/hems-abc/registry/devices/dev-one", []byte(`{"bound":true}`), true, 1)
	ls.Publish("cloud/hems-other/registry/devices/dev-x", []byte(`{}`), true, 1)

	sport := freePort(t)
	t.Setenv("KEMI_PKI_DIR", pki)
	t.Setenv("PKI_MODE", "layer")
	t.Setenv("KEMI_LAYER_HOST", "127.0.0.1")
	t.Setenv("KEMI_LAYER_PORT", lport)
	t.Setenv("KEMI_BROKER", "embedded")
	t.Setenv("KEMI_DEVICE_BIND", "127.0.0.1:"+freePort(t))
	t.Setenv("MQTT_PORT", sport)
	t.Setenv("MQTT_SERVER_PASSWORD", "0123456789abcdef0123")
	if err := startBroker(slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 10)
	server := connect(t, paho.NewClientOptions().AddBroker("tcp://127.0.0.1:"+sport).SetClientID("srv").
		SetUsername("server").SetPassword("0123456789abcdef0123"))
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) { // the bridge connects in the background; the registry is retained
		server.Subscribe("registry/#", 1, func(_ paho.Client, m paho.Message) { got <- m.Topic() }).Wait()
		select {
		case tp := <-got:
			if tp != "registry/devices/dev-one" {
				t.Fatalf("got %s", tp)
			}
			return
		case <-time.After(500 * time.Millisecond):
			server.Unsubscribe("registry/#").Wait()
		}
	}
	t.Fatal("the registry did not come over the bridge")
}

type allowAll struct{ mochi.HookBase }

func (allowAll) ID() string { return "allow" }
func (allowAll) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck
}
func (allowAll) OnConnectAuthenticate(*mochi.Client, packets.Packet) bool { return true }
func (allowAll) OnACLCheck(*mochi.Client, string, bool) bool              { return true }
