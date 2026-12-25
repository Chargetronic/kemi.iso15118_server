# Testing Kemi on a HEMS

For early testers. Kemi is in development, not released: expect changes, and
report what you find (section 7). Scope and decisions: [scope.md](scope.md);
how it works: [architecture.md](architecture.md).

## 1. What you need

- A Linux host on the home network next to the HEMS, 64-bit, with Docker and
  Compose v2. Kemi itself needs 128 MB RAM and a quarter of an x86-64 core;
  the Matter bridge, if used, a further 192 MB and a quarter of a core
  ([README](../README.md), "Requirements"). Home Assistant OS itself is not a
  target: run Kemi on a separate Linux host or VM. Tested so far on an x86-64
  VM with Debian 13; the image builds for ARM64 too (`docker buildx`, see the
  Dockerfile), not yet run on a Pi.
- Port 8883 (devices, MQTT over TLS) and 8080 (the API, the HEMS) reachable
  on the home network; 5540/UDP for the Matter bridge (optional).
- Charging devices: SmartPlug or a Chargetronic charger. Without hardware, the
  virtual fleet (`fleetgen`, section 3) runs real ISO 15118-2 sessions
  against Kemi.

## 2. Install

```sh
git clone git@github.com:Chargetronic/kemi.iso15118_server.git
cd kemi.iso15118_server
cp .env.example .env
```

In `.env`:

- `PKI_MODE=own`: Kemi makes its own CA, broker and device certificates
  (a test without the service layer). `layer`: the files from the service
  layer (`kemi-pki import DIR`, see `deploy/pki.sh`).
- `KEMI_BROKER_NAMES`: every name and address the devices use for this
  host, e.g. `KEMI_BROKER_NAMES=kemi.local 192.168.1.20`. The broker
  certificate is issued for them; a device that connects by another name
  fails the TLS check.
- `EVSE_MAX_CURRENT_A`, `EVSE_PHASES`: the charger behind a device by default
  (per device later: `PUT /v1/devices/{id}/config`).

```sh
docker compose up -d --build          # first build: 5-10 minutes
docker compose ps                     # kemi: healthy
docker compose exec kemi kemi keys create hems --rights read,control   # printed once; keep it
curl -H "X-API-Key: <key>" http://<host>:8080/v1/system
```

A device certificate in own mode:
`docker compose exec -T kemi kemi-pki device <device-id> > <device-id>.pem`.

Update to a newer version: `git pull && docker compose up -d --build`. The
data (SQLite, PKI) stays in the Docker volume; `docker compose down -v`
removes it, the PKI included.

## 3. Check the install

```sh
deploy/bench/bench.sh all
```

Four checks with simulated devices: TLS (broker certificate, a client
without a certificate refused, ISO 15118-2 and PWM sessions), the block list,
a Kemi restart in the middle of sessions, capacity (50 devices). Each prints
PASS or FAIL; the results and logs go to `results/bench-<time>/`. Details:
[bench.md](bench.md). Last results on the reference bench: [test-report.md](test-report.md).

## 4. The API for the HEMS

`/v1` is the only interface for the HEMS. The description:
`GET /v1/openapi.json`; the event schema: `GET /v1/events/schema`. Every call
needs `X-API-Key`.

| What | Call |
|---|---|
| Devices, live state, the EV's need (SoC, energy, departure), power and its estimate | `GET /v1/devices`, `GET /v1/devices/{id}` |
| A current limit | `POST /v1/devices/{id}/limit` `{"limit_a": 10, "duration_s": 900}` or `{"limit_w": 3500, ...}` |
| A pause | the same with `"limit_a": 0` |
| Back to the station's limit | `DELETE /v1/devices/{id}/limit` |
| A schedule (OCPP 2.0.1 charging profile) | `PUT /v1/devices/{id}/charging-profiles`; the result: `GET /v1/devices/{id}/composite-schedule` |
| Device and station settings (phases, maximum current) | `GET /v1/config/fields`, `GET` / `PUT /v1/devices/{id}/config` |
| Plug-in sessions with the delivered energy | `GET /v1/sessions`, `GET /v1/sessions/{id}` |
| Events by cursor | `GET /v1/events?cursor=<seq>` |

A limit is asynchronous: `202` means Kemi took it; `limit.applied` in the
feed (and `limit_confirmed_at` in the device view) means the device has it.

A charging profile, for example 16 A from now for an hour, then 6 A on one
phase:

```json
{"id": 1, "stack_level": 0, "charging_profile_purpose": "TxDefaultProfile",
 "charging_profile_kind": "Absolute",
 "charging_schedule": {"id": 1, "start_schedule": "2026-12-01T18:00:00Z", "charging_rate_unit": "A",
   "charging_schedule_period": [{"start_period": 0, "limit": 16},
                                {"start_period": 3600, "limit": 6, "number_phases": 1}]}}
```

## 5. What to test

The power model (Imatra ADR-006, [adr/adr-006-power-model.md](adr/adr-006-power-model.md)):

| Case | Expected |
|---|---|
| A limit in a digital (ISO 15118-2) session, below 6 A too | the EV follows it; below the EV's own minimum it is raised to that |
| A limit in basic mode (PWM) | the PWM follows it; never below 6 A (IEC 61851-1) |
| A pause (`limit_a: 0`), digital | the EV stops drawing and stays in the session; a new limit or `DELETE` resumes it |
| A pause, basic mode | the PWM off (X1, +12 V), the EV stays plugged in; `limit.applied` when the CP reports it. A device firmware without the pause holds 6 A instead and the feed has `pause.unsupported` |
| A limit in watts | converted with the session's phases; in basic mode with the station's (`basic_phases` in `limit.changed`) |
| One phase (`number_phases: 1`) on a three-phase station | offered to the EV at the next session (ISO 15118-2 ServiceDiscovery, ISO 15118-20 ServiceDetail); an EV that leaves the session instead gets both modes for the rest of the plug-in (`phases.rejected`) |
| The phases change while an ISO 15118-20 EV charges | the loop answer carries EVSENotification ServiceRenegotiation; after PowerDelivery(Stop) and SessionStop(ServiceRenegotiation) the EV is back at ServiceDiscovery in the same session and ServiceDetail offers the new phases; `charging.started` with `service_renegotiation` and `phases` |
| Profiles: stack levels, TxProfile over TxDefaultProfile, ChargingStationMaxProfile as a cap | the composite schedule and the limits the EV gets match |
| Kemi restart or Wi-Fi loss in a session | the session survives a restart; without Kemi the device charges on the station's PWM |
| SoC, departure time, energy | in the device view and the session summary, as the EV reports them |

## 6. Home Assistant over Matter (optional)

The Matter bridge shows each device as a Matter EVSE in Home Assistant; only
the first fabric to commission it (the HEMS) may command, others read.

```sh
docker compose exec kemi kemi keys create matter --rights read,control
# into .env: KEMI_MATTER_API_KEY=...
docker compose --profile matter up -d --build
docker compose logs matter | grep -i "pairing code"
```

In Home Assistant: Settings → Devices & services → Add integration → Matter,
then add the device with the pairing code. The bridge uses the Matter test
vendor (0xFFF1), for development only. What
maps to what and the checks: [matter.md](matter.md).

## 7. Reporting

GitHub issues in this repository, one per finding, with:

- the Kemi commit (`git log -1 --oneline`) and `GET /v1/system`;
- what you did, what you expected, what happened, with times (UTC);
- `docker compose logs kemi --since 30m > kemi.log` and the events around it
  (`GET /v1/events?cursor=<seq>`); for a digital session its journal
  (`GET /v1/debug/sessions/{id}/messages`, a key with the `debug` right: `kemi keys create dbg --rights read,debug`);
- the `results/bench-<time>/` folder if `bench.sh` failed.

No API keys, passwords or private keys in issues.
