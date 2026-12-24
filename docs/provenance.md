# Provenance

Kemi starts from a copy of the Imatra engine (decision of 28 November 2026:
a separate repository, fixes carried over by hand).

| | |
|---|---|
| Source | https://github.com/chargetronic/imatra.iso15118_server |
| Commit | `c007614f34a10fbd5241222156bbbfa02e05dc6b` (26 Nov 2026, "Replug: count limits on the new plug-in id (#15) (#27)") |
| Licence | Apache License 2.0, both projects |

## Taken from Imatra

| Kemi | Imatra | Changes |
|---|---|---|
| `internal/secc`, `internal/exi`, `internal/evexi`, `internal/tunnel`, `internal/events`, `internal/rules`, `internal/metrics`, `internal/control` | `engine/internal/…` | module path only |
| `docs/adr/adr-001-device-message-order.md`, `docs/adr/adr-003-server-time.md`, `docs/adr/adr-006-power-model.md` | `docs/adr/` | none (the paths in them are Imatra's) |
| `LICENSE` | `LICENSE` | none |

## Adapted from Imatra (28 November 2026)

| Kemi | Imatra | What changed |
|---|---|---|
| `cmd/kemi/*` (engine) | `engine/cmd/engine/*` | one process: always the leader and owner of every device (`coord.go`); working state in memory (`statestore.go`, from the test store `memstate_test.go`, with the feed numbering and the plug-in energy record of `pool.go`); no Valkey (`hotstate.go`, `presence.go`, `plug.go`, `caches.go`, `metrics.go`); no group activations and no pool (`activations.go`, `pool.go` not taken); Postgres NOTIFY replaced by a callback of the store (`onNotify`); device topics without a share group by default; the feed written by the process itself (`feed.go`, replaces the relay); fewer device workers by default (8) |
| `cmd/kemi/api.go`, `cli.go` | — | new: the API in the process; `kemi keys`, `kemi rebuild`, `kemi healthcheck` |
| `internal/store` | `engine/internal/store` | SQLite (`mattn/go-sqlite3`) instead of Postgres: times in µs, JSON as text, the schema in `internal/store/schema` (from `api/migrations` 001-003 without activations, the relay and Valkey parts), NOTIFY as `Store.Notify`; activation methods not taken |
| `internal/projector` | `engine/cmd/projector` | a package run in the process, on SQLite; one transaction per batch (no parallel parts, no advisory lock, no hole wait: one writer); attributes computed in Go; a device's confirmation that came before the `limit.changed` of its command is taken from the command (`limits.acked_at`) |
| `internal/projector/projector_test.go` | `engine/cmd/projector/replug_test.go` | the issue #15 tests on SQLite |
| `internal/api` | `api/app/*.py` (FastAPI) | Go, same paths, fields and checks; no activations; `GET /v1/system` and a power estimate in `GET /v1/devices/{id}` added; keys from `KEMI_API_KEYS` |
| `internal/api/schema/events.v1.json` | `api/schemas/events.v1.json` | none (activation types stay in the schema, Kemi never emits them) |
| `deploy/pki.sh`, `deploy/kemi-run.sh` | `pki/pki-init.sh`, `mqtt/*` | one container: broker on 8883 (devices) and loopback 1883 (kemi), the registry bridge to the service layer, the bridge client certificate in layer mode, broker names for the home network |

## Carrying fixes over

A fix in Imatra that touches a file listed above is applied to Kemi by hand
and recorded below with the Imatra commit.

| Date | Imatra commit | What | In Kemi |
|---|---|---|---|
| 29.11.2026 | `b622503` (#29) | power model (ADR-006): limit in A or W, 0 = pause, no 6 A floor (raised to the EV's minimum, to 6 A in basic mode with the PWM off for a pause), PMax = the ceiling, phases offered per session (`phases`, `phases_auto`), charging profiles as in OCPP 2.0.1 with the composite schedule, `notify_max_delay_s`; engine packages copied, `cmd/kemi` and `internal/store` by hand (SQLite schema `003_power_model.sql`), `internal/api` in Go (`profiles.go`; the composite computed on request), Matter bridge passes 0 A and limits below 6 A on | 0.1.0-preview.1 |
| 29.11.2026 | `0e0b4fe` (#31) | pause compatibility: a pause is sent with `limit_a` 6 and `pause: true` (0 is "no limit" for a device that does not know the pause), `pause.unsupported` when a device holds 6 A instead; phases fallback: after an EV leaves a one-phase offer, both phase modes for the rest of the plug-in (`phases.rejected`); `basic_phases` in `limit.changed` with a limit in watts; engine packages and the schema copied, `cmd/kemi` by the same patch, `internal/store` by hand (SQLite schema `004_phases_fallback.sql`) | 0.1.0-preview.1 |
| 03.12.2026 | `740c4e9` (#26) | gorilla/websocket with the fix for GO-2026-6278 (Kemi's own `go.mod`) | 0.1.0-preview.1 |
| 03.12.2026 | `bf5c88f` (v0.2.0-preview.1; #24, #34, #35) | ISO 15118-20 AC (EIM), preview, off by default (`ISO20_ENABLED`): engine packages (`secc`, `exi`, `evexi`, `tunnel`, `events`) copied, `cmd/kemi` by hand (MeterInfo from the plug-in record in memory instead of Valkey, the MeterInfo mark in memory), the projector's `iso15118-20` mode, the events schema | 0.1.0-preview.1 |
| 03.12.2026 | `7ed0b2b` (#30) | the runtime image upgrades the base image's packages (Debian 12: `libpam-modules` CVE-2025-6020, `libzstd1` CVE-2026-124851); in Kemi also the Matter bridge image | 0.1.0-preview.1 |
| 15.12.2026 | PR #41 (open) | station ceiling (ADR-006): `cp` `station.max_a` (or `station.duty` by IEC 61851-1), `status` `rated_a`/`phases`, power ack `applied_a`; the station's PWM caps the EV (`limit.capped`); below the EV's minimum a pause of the server's (`limit.below_ev_min`); `ev.not_drawing`; engine packages and the ADR copied, `cmd/kemi` by the same patch without Valkey (power and idle marks in memory), `internal/store` by hand (SQLite schema `005_station_ceiling.sql`), `internal/api` in Go (`ceiling`), the events schema | unreleased |
| 24.12.2026 | PR #45 (open) | ISO 15118-20 from the EVerest 2026.10 review: PowerDelivery(Start) leaves Standby (was FAILED_SequenceError), `charging.stopped`/`charging.started` with `standby`/`standby_exit`; the EVPowerProfile checked against the offered schedule in Scheduled mode (FAILED_EVPowerProfileInvalid); SessionStop during authorization a failed digital session; engine packages (`secc`, `exi`, `events`) and the events schema copied | unreleased |

The other way: a fix found in Kemi and proposed to Imatra.

| Date | Imatra PR | What |
|---|---|---|
| 28.11.2026 | [#28](https://github.com/Chargetronic/imatra.iso15118_server/pull/28) | projector: a confirmation that came before the `limit.changed` of its command (in Kemi from the start; test `internal/projector/confirm_test.go`) |

