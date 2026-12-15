# Kemi: architecture

Draft of 28 November 2026. Scope and decisions:
[scope.md](scope.md); what was taken from Imatra and how it changed:
[provenance.md](provenance.md).

## 1. One process, one broker

```
 home network (Wi-Fi / Ethernet)                                     internet
┌───────────────────────────────────────────────────────────────┐
│ device ──MQTT mTLS :8883──► Mosquitto ──:1883 (loopback)──► kemi
│ (adapter,                  (Kemi's own)                     │  engine (ISO 15118-2, DIN 70121)
│  station)                      │                            │  working state in memory
│                                │ bridge, outbound mTLS      │  feed writer → SQLite
│ HEMS software ──HTTP /v1 :8080─┼───────────────────────────►│  projector → read tables
│                                │                            │  local API /v1
└────────────────────────────────┼──────────────────────────────┘
                                 └──────────────► service layer broker: cloud/<id>/registry/#
 device ─────────── contour A (TLS signature, mirror, summary, certificate): Wi-Fi or LTE ──► service layer
```

| Part | What it does | State |
|---|---|---|
| Mosquitto | 8883: devices, TLS with a client certificate under this Kemi's CA, CN = device id, ACL `dev/<id>/#`; 1883 on the loopback: the kemi process; the bridge to the service layer (layer mode) | retained messages, persistence in `/data/mqtt` |
| engine (`cmd/kemi`) | Imatra's engine: V2G answers, Charging Loop cache pairs, TTL renewal, limits, device settings, the registry, business rules, presence, SoC final read | running sessions in memory (`statestore.go`) |
| feed writer (`feed.go`) | the feed events of the working state into `domain_events`, in order, every 100 ms | SQLite |
| projector (`internal/projector`) | the feed into `device_live`, `session_summaries`, `sessions`, `device_attributes` | SQLite, its position in `projector_state` |
| API (`internal/api`) | `/v1` for the HEMS; `/health`; keys and audit | SQLite |
| `kemi-run` | starts the PKI check, writes the broker configuration, renders the block list into the devices' ACL, runs Mosquitto and kemi, ends when either ends | — |

Imatra's Valkey, relay, separate projector, Postgres, FastAPI and Caddy are
gone: for the 2–20 devices of a home one process and one SQLite file do it.

## 2. The device protocol

Unchanged from Imatra: [Imatra's dataflow-device](https://github.com/chargetronic/imatra.iso15118_server/blob/main/docs/architecture/dataflow-device.md)
and its AsyncAPI contract (`spec/asyncapi-device.yaml`), including the
station ceiling fields (`cp` `station.max_a`, `status` `rated_a`/`phases`,
ack `applied_a`). A device does not know which build serves it
(D2). The broker address in its `cred/res` is the HEMS's local name or IP;
the broker certificate carries it.

## 3. Working state and restarts

The state of a running digital session lives in memory and is written
through to SQLite on every change (`working_sessions`, `working_devices`,
migration 002): the state before each answer to the EV, the device's feed
number, its last meter reading, the plug-in's energy. At start Kemi reads it
back, so a restart (an update of the HEMS) does not cut a running session.
Checked on 28.11.2026: Kemi stopped for 3 s in the middle of two ISO 15118-2
sessions; the devices answered the Charging Loop from their cache meanwhile,
the restarted Kemi restored both sessions, the EVs ended them normally (no
failure codes, no timeouts), the plug-in summaries are complete.

A session written more than 48 h ago is not restored. Limits, settings, the
registry, the feed and the read tables are in SQLite as well. `kemi rebuild`
empties the read tables; the next start replays the feed into them
(checked: the same tables).

## 3a. Capacity (measured 28.11.2026)

`fleetgen` against Kemi on one x86 VM core, a Python test broker (amqtt)
in place of Mosquitto, every device with an EV charging (70 % ISO 15118-2,
30 % PWM), telemetry every 10 s, one limit to every device mid-run:

| Devices | Sessions | V2G answer p50 / p95 / p99, ms | Kemi CPU | Memory | Limit to all, delivered within |
|---|---|---|---|---|---|
| 50 | 50 of 50, 0 timeouts | 1.8 / 3.8 / 5.2 | ~1.6 % of a core | 32 MB | 0.10 s |
| 200 | 187 of 200 (13 lost by the test broker), 0 timeouts | 2.4 / 5.2 / 18.6 | ~3.5 % of a core | 44 MB | 0.49 s |

The test broker, not Kemi, was the limit at 200. To repeat on the
reference HEMS (Raspberry Pi, SD card) with Mosquitto and TLS.

## 4. The local API

Imatra's `/v1` contract without group activations (`internal/api`), plus:

| Addition | What |
|---|---|
| `GET /v1/devices/{id}` → `power_estimate` | `w`, `basis`: the current Kemi allows (limit in force or station limit) × nominal voltage × phases, lowered by the EV's maximum power; 0 when no EV is plugged in or it does not charge |
| `GET /v1/system` | edition, health, the registry as it arrived over the bridge, settings |

Plain HTTP in the home network with a key per client (`X-API-Key`; rights
read, control, debug). A HEMS maker who exposes the API further puts its own
TLS in front. Keys: `kemi keys create NAME --rights read,control`, or
`KEMI_API_KEYS` from the maker's installer (`name:key ...`, all rights). A
new key under a name already set this way replaces the old one at the next
start; a name no longer listed is revoked; a key revoked with the CLI stays
revoked.

## 5. The registry over a bridge

The service layer publishes a Kemi's registry, retained, under
`cloud/<cloud_id>/registry/#` in its own broker; Kemi's broker brings it in
as `registry/#` over an outbound bridge with the bridge certificate (CN =
cloud id). The engine reads `registry/#` as Imatra does. The service-layer
side (a cloud of type "local", delivery `bridge`) is not built yet.

To verify on the bench: retained messages over the bridge (Mosquitto
`try_private`), the bridge's reconnect after days offline.

## 6. Configuration

Environment (`.env.example`): `PKI_MODE`, `KEMI_BROKER_NAMES`,
`KEMI_LAYER_HOST`, `KEMI_API_ADDR`, `KEMI_API_KEYS`, the station and device
defaults as in Imatra. Data: `/data` (database, PKI, broker).

## 6a. The Matter bridge

Optional, a separate process and image (`matter/`, compose profile `matter`):
each device as a Matter EVSE, read and commanded through `/v1` with its own
key, commands only from the control fabric. Details: [matter.md](matter.md).

## 7. Not done yet

- The service layer: cloud type "local", delivery `bridge`, connection code, Kemi certificates, the Wi-Fi profile channel.
- The device side: network choice by reachability, mDNS, the Wi-Fi profile.
- A test environment of Kemi's own. (The TLS path with client certificates, the block list in the broker's ACL and a restart of Kemi with its broker were checked on 28.11.2026 with Mosquitto 2.0.20 on Ubuntu 24.04, `deploy/bench`; the Docker image itself not yet.)
- Packages: Home Assistant app, Debian package; multi-arch image build.
- ISO 15118-20, once Imatra PR #24 is checked.
- From the power model (Imatra ADR-006, in Kemi since 29.11.2026): the sleep pause (ISO 15118-3 X1) and its resume, PMax schedules with several entries and renegotiation, a check of the EV against the limit, the CP break of a long basic pause; phase changes within an ISO 15118-2 session are not planned (from the next session).
- The Matter bridge on a real network and with commercial controllers; per-phase measurement endpoints.
