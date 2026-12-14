# Kemi

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

Kemi is an ISO 15118 server for a home energy management system (HEMS). A HEMS
maker installs it on the HEMS; Kemi runs the vehicle protocol (ISO 15118-2 AC,
DIN 70121 state-of-charge read-out, PWM control) for the few charging devices
of one home and gives the HEMS what each car needs — energy, departure time,
state of charge, present power, the session's result — and takes the power
limit the HEMS decides.

**Status: preview (0.1.0-preview.1).** Derived from
[Imatra](https://github.com/chargetronic/imatra.iso15118_server), the cloud
server for operators ([docs/provenance.md](docs/provenance.md)). Tested on a
bench with simulated devices (`fleetgen`, up to 50 devices over TLS:
[docs/test-report.md](docs/test-report.md)). Not yet tested: the Matter bridge
in a real HEMS network, a real SmartPlug bridge, the service layer link,
arm64 / Raspberry Pi, a 1 CPU / 1 GB host. The local API is plain HTTP with a
key per client, for the home network only ([SECURITY.md](SECURITY.md)).
ISO 15118-20 AC (EIM, Dynamic and Scheduled) as in Imatra `v0.2.0-preview.1`:
off by default (`ISO20_ENABLED`), checked only with a simulated EV (Josev),
not with real vehicles. Testers welcome.

## How it differs from Imatra

- One home, 2–20 devices, one process: working state in memory, events and
  commands in SQLite, the API in the same process.
- Its own MQTT broker in the local network; session traffic never leaves the home.
- The service layer's registry arrives over an outbound MQTT bridge, so the
  HEMS needs no inbound internet connection.
- The local API `/v1` is the only interface to the HEMS; no group activations.
- Optionally, a Matter bridge shows each device as a Matter EVSE; it uses the
  same `/v1` and takes commands only from the HEMS's fabric
  ([docs/matter.md](docs/matter.md)).

Scope and decisions: [docs/scope.md](docs/scope.md); how it works:
[docs/architecture.md](docs/architecture.md).
Testing it on a HEMS: [docs/testing.md](docs/testing.md); what has been run:
[docs/test-report.md](docs/test-report.md); changes: [CHANGELOG.md](CHANGELOG.md).

## Requirements

Measured on the reference bench, 64-bit Linux x86-64 ([docs/test-report.md](docs/test-report.md)).
Kemi is built for one household: a few charging devices at the same time.

| Component | Memory | CPU | Disk |
|---|---|---|---|
| Kemi (engine, MQTT broker, SQLite; one container) | 128 MB | a quarter of an x86 core | about 170 MB |
| Matter bridge (optional, a separate container) | 192 MB | a quarter of an x86 core | about 505 MB |

- On 128 MB and a quarter of a core Kemi ran 50 charging devices without
  errors (3-minute bench runs) and starts in about 1 s.
- The Matter bridge on 192 MB was verified with up to 10 charging devices.
  Larger installations need more memory for the bridge (with 50 devices it was
  restarted for lack of memory at 192 MB, not at 256 MB); this is being measured.
- Add the host OS and Docker with Compose v2, or Debian 12+ without Docker
  (glibc 2.36+, Mosquitto 2.0+).
- Not tested yet: arm64 / Raspberry Pi (a quarter of an x86 core is roughly
  one Raspberry Pi 4 core, an estimate), long runs, real vehicles.

## Run

On a Linux HEMS or a Raspberry Pi with Docker:

```sh
cp .env.example .env          # PKI_MODE=own for a bench; layer with the files from the service layer
docker compose up -d --build
docker compose exec kemi kemi keys create hems --rights read,control   # the key, printed once
curl -H "X-API-Key: <key>" http://<hems>:8080/v1/devices
```

A bench device in own mode gets its certificate with
`docker compose exec -T kemi kemi-pki device <id> > <id>.pem`.

Bench checks with simulated devices (TLS, block list, restart, capacity):
[docs/bench.md](docs/bench.md), `deploy/bench/bench.sh all`.

## Without Docker or Mosquitto (Windows, a single binary)

Kemi can run its broker in its own process and register itself at the
service layer, so one binary is enough, also on Windows (14.12.2026,
preview):

- `KEMI_BROKER=embedded`: the built-in broker does what Mosquitto does in the
  image (devices on `KEMI_DEVICE_BIND`, default `:8883`, TLS with a client
  certificate under `ca.crt`, each device only `dev/<CN>/#`, the block list;
  Kemi itself on `127.0.0.1:MQTT_PORT` with `MQTT_SERVER_PASSWORD`; in layer
  mode the bridge to `KEMI_LAYER_HOST`). One difference: a device that
  publishes QoS 1 outside its own topics is disconnected (Mosquitto drops the
  message only).
- `KEMI_ENROLL_KEY` (a registration key from the service layer's account) and
  `KEMI_ENROLL_URL` (its `/enroll/v1/server`): at every start Kemi enrolls as
  a HEMS with its home-network addresses (`KEMI_LAN_ADDRS`, else the host's
  private addresses), puts the layer's certificates into `KEMI_PKI_DIR` and
  keeps the HEMS code the user enters in the account in
  `KEMI_PKI_DIR/enrollment.json`. Its own keys are kept, so enrolling again
  is the same HEMS. `KEMI_ENROLL_SIMULATOR=true` (a demo HEMS for tests)
  takes only a demo key (`demo_...`).

Cross-build for Windows: `CGO_ENABLED=1 GOOS=windows GOARCH=amd64
CC=x86_64-w64-mingw32-gcc` with libcbv2g built by the same compiler. The
Matter bridge is not part of this.

## Build and test without Docker

Go 1.27, a C compiler and libcbv2g (see the Dockerfile):

```sh
export CGO_ENABLED=1 CGO_CFLAGS="-I/opt/cbv2g/include" CGO_LDFLAGS="-L/opt/cbv2g/lib"
go test ./...
go build -o kemi ./cmd/kemi
```

`cmd/fleetgen` is Imatra's virtual device fleet: it runs EVs with real ISO
15118-2 sessions against Kemi (`-broker tcp://127.0.0.1:1883 -password ...`
on a test broker, `-api http://127.0.0.1:8080` for limits).

## Licence

Apache License 2.0 ([LICENSE](LICENSE)); patent notice: [PATENTS.md](PATENTS.md).
Contact: cto@chargetronic.fi.
