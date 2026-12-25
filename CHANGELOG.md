# Changelog

Fixes carried over from Imatra: [docs/provenance.md](docs/provenance.md).

## [Unreleased]

### Added

- ISO 15118-20: one or three phases as in ISO 15118-2. A session on a
  three-phase station is offered one phase at ServiceDetail when the profile
  in force asks for it (`number_phases: 1`) or the rule `phases_auto` picks
  it: single-phase parameter sets, and the powers, the loop and the cache
  pair count one phase. Before, -20 always offered the station's phases. An
  EV that leaves after ServiceDetail gets both modes for the rest of the
  plug-in (`phases.rejected`), as in -2.
- ISO 15118-20: a phase change during charging (a new profile with other
  `number_phases`, or the rule `phases_auto`) asks the EV for a service
  renegotiation (EVSENotification ServiceRenegotiation in the loop answer
  and the cache pair). The EV stops with PowerDelivery(Stop) and
  SessionStop(ServiceRenegotiation), goes back to ServiceDiscovery in the
  same session and is offered the new phases at ServiceDetail.
  ServiceDiscoveryRes now says ServiceRenegotiationSupported. Event feed:
  `charging.stopped` and `charging.started` with `service_renegotiation`
  (the start also with `phases`). ISO 15118-2 keeps the change for the next
  session.

- Windows and hosts without Mosquitto: a built-in broker (`KEMI_BROKER=embedded`,
  with the devices' TLS and ACL, the block list and the bridge to the service
  layer) and enrollment at the service layer at start (`KEMI_ENROLL_KEY`,
  `KEMI_ENROLL_URL`; a simulator takes only a demo key). The process CPU
  metric works on Windows (the Windows build failed since the station
  ceiling change).
- API: a new `KEMI_API_KEYS` key under a known name replaces the old one
  (before, the second start kept the old hash and revoked the key).
- ISO 15118-20 (from Imatra PR #45): the EVPowerProfile of PowerDeliveryReq
  is checked against the offered schedule in Scheduled mode (V2G20-478,
  -1559): an entry above the schedule's power or power outside its time span
  gets FAILED_EVPowerProfileInvalid; 5 s of clock skew are accepted. Event
  feed: `charging.stopped` with `standby`, `charging.started` with
  `standby_exit`.
- Station ceiling in a digital session (ADR-006; from Imatra PR #41): the
  server never gives the EV more than the station carries. Device protocol:
  `cp` `station.max_a` (the station's current by its PWM, IEC 61851-1 Table
  A.8; taken from `station.duty` when a device does not send it), `status`
  `rated_a` and `phases` with `connect`, power ack `applied_a`. The station's
  PWM caps EVSEMaxCurrent and the loop answer (ISO 15118-2 and -20), a change
  gives a new loop answer at once; the schedule stays at the static ceiling.
  Below the EV's declared minimum: a limit is raised to it within the ceiling
  and the station's PWM, else the EV is given 0 (`limit.below_ev_min`).
  `ev.not_drawing`: an EV in its loop allowed a current takes none for
  `EV_NOT_DRAWING_S` (60 s). Database: schema 005. `/v1/devices/{id}`:
  `station_pwm_a`, `rated_a`, `phases`, `ceiling_a`, `ceiling_source`,
  `limit.applied_a`; a device's `rated_a` lowers the static limit (422 above
  it). Events `limit.capped`, `limit.below_ev_min`, `ev.not_drawing`; metrics
  `engine_limit_capped_total`, `engine_ev_not_drawing_total`.

### Fixed

- ISO 15118-20 (from Imatra PR #45): PowerDelivery(Start) after
  PowerDelivery(Standby) was answered FAILED_SequenceError; it now takes the
  EV out of Standby (V2G20-1393). SessionStop while the EV is being
  authorized is reported as a failed digital session.
- docs/architecture.md: the link to Imatra's device data flow.

## [0.1.0-preview.1] - 2026-12-04

The first public version, a preview. Tested on a bench with simulated
devices and a simulated EV; not yet in a real HEMS network, with a real
SmartPlug, on arm64 or with real vehicles (README, "Status").

### Added

- Before publication: SECURITY.md, CONTRIBUTING.md (DCO), CODE_OF_CONDUCT.md;
  CI (headers, DCO, Go tests with govulncheck and go-licenses, the Matter
  bridge tests with npm audit, both images with trivy, gitleaks); Dependabot.
  The Matter bridge image without npm and npx (not used at runtime).
- Core: one process on SQLite; the ISO 15118-2 / DIN 70121 / PWM engine of
  Imatra; its own MQTT broker (8883, mTLS) with the registry bridge to the
  service layer; own PKI or the service layer's; the local API `/v1`.
- Matter bridge (`matter/`, compose profile `matter`): each device as a
  Matter EVSE, commands only from the HEMS's fabric.
- Power model (Imatra ADR-006): limits in A or W, 0 = pause, no 6 A floor in
  digital sessions, phases per session, OCPP 2.0.1 charging profiles and the
  composite schedule.
- ISO 15118-20 AC (EIM, Dynamic and Scheduled), preview, off by default
  (`ISO20_ENABLED`): from Imatra `v0.2.0-preview.1`; offered only on TLS 1.3
  connections; one cache algorithm on the device for -2 and -20 (Imatra
  ADR-005); MeterInfo from the device's energy readings in memory.
- Phases fallback: an EV that leaves a one-phase offer gets both modes for
  the rest of the plug-in (`phases.rejected`); `basic_phases` in
  `limit.changed` with a limit in watts.
- Bench: `fleetgen` in the image, `deploy/bench/bench.sh`, guides
  `docs/bench.md`, `docs/testing.md`, the report `docs/test-report.md`.

### Fixed (before the first version; most carried over from Imatra)

- Security: gorilla/websocket with the fix for GO-2026-6278; the Kemi and
  Matter bridge images upgrade the base image's packages (Debian 12:
  `libpam-modules` CVE-2025-6020, `libzstd1` CVE-2026-124851), as Imatra's.
- A pause is sent with `limit_a` 6 and `pause: true`: a device that does not
  know the pause read 0 as "no limit". Such a device is reported once per
  command (`pause.unsupported`).
- Matter: SupplyState Disabled only once the device confirmed the pause.
- Blocking: the block list watcher of `kemi-run.sh` could stop for good at
  the start of the container (`set -e`, the broker not listening yet), and
  blocks then did not reach the broker. It now survives and logs each ACL
  update; `bench.sh block` saves diagnostics on a failure.
- `bench.sh`: the broker certificate check failed although the certificate
  verified (pipefail).

### Known issues

- ISO 15118-20 is a preview and off by default: checked only with Josev
  0.31.2, which cannot follow a schedule renegotiation or a pause in the
  charging loop and never asks for MeterInfo; the vehicle certificate chain
  is not validated (as in Imatra `v0.2.0-preview.1`).
- The local API is plain HTTP, for the home network only (SECURITY.md).

### Fixed

- Matter bridge image: `/data` is owned by the `node` user the bridge runs
  as. A new volume was owned by root, and the bridge stopped at its first
  start with `EACCES ... mkdir '/data/matter'` (found on the bench before
  the release).
