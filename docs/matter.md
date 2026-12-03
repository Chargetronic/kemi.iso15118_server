# Kemi: the Matter bridge

Status: first version, 28 November 2026. Code: [`matter/`](../matter).
Decision: D13 in [scope.md](scope.md).

`kemi-matter` is an optional process next to Kemi. It shows every Kemi device
to a Matter controller as an EVSE (Matter 1.3 and later, Energy EVSE cluster),
behind one bridge node. A HEMS that speaks Matter can then integrate Kemi
without writing a `/v1` client. It still talks to the same control.

```
 HEMS (Matter controller) ──┐ control fabric: reads and commands
 other ecosystem (optional)─┤ other fabrics: read only
                            ▼
                    kemi-matter (bridge node, aggregator)
                            │ /v1 with its own key (read, control)
                            ▼
                    Kemi ── devices (MQTT, local network)
```

## 1. Rules

- **One control model.** The bridge has no way into Kemi except `/v1`, with
  its own API key. A Matter command is a `/v1` limit. Kemi checks it exactly as
  a limit from the HEMS's own `/v1` client.
- **One controller.** Only the *control fabric* may command. With the default
  policy (`MATTER_CONTROL=first`) that is the first fabric to commission the
  bridge, which is meant to be the HEMS. Every other fabric (a phone ecosystem
  the user adds through multi-admin) reads and gets `UNSUPPORTED_ACCESS` for
  commands and mode changes. If the control fabric is removed, nobody commands
  until the next fabric is commissioned. `MATTER_CONTROL=none` makes the bridge
  read-only.
- **Last writer wins.** A limit set or cleared through `/v1` by anyone else
  ends what Matter asked for; the bridge stops renewing it and Matter shows the
  limit in force.
- **The bridge fails towards Kemi's defaults.** Kemi limits have a duration
  (at most 24 h). The bridge sets each one for `MATTER_LIMIT_HOLD_S` (1 h) and
  renews it 10 minutes before it ends. If the bridge stops, Kemi returns to
  the station maximum within that hour.

The Matter access control list is per fabric and written by that fabric's own
administrator, so it cannot keep a second fabric from granting itself Operate.
The control-fabric check is therefore in the command handlers, not in the ACL.

## 2. What a device looks like

One endpoint per device under the aggregator, with the device types EVSE,
Device Energy Management, Electrical Sensor, Power Source and Bridged Node on
the same endpoint. Its endpoint number is kept across restarts. The endpoint
has these clusters:

| Cluster | Features | Content |
|---|---|---|
| Energy EVSE | ChargingPreferences (mandatory since 1.4), SoCReporting | state, limits, session, SoC, EV's need |
| Energy EVSE Mode | — | "Manual" and "Managed by the HEMS", informational |
| Device Energy Management | PowerForecastReporting | type EVSE, online, power range; forecast null |
| Electrical Power Measurement | AlternatingCurrent | active power |
| Electrical Energy Measurement | ImportedEnergy, CumulativeEnergy | energy over all sessions |
| Power Topology | NodeTopology | — |
| Power Source | Wired | mains, AC |
| Bridged Device Basic Information | — | device id, reachable |

### Attributes from `GET /v1/devices/{id}`

| Matter | From Kemi |
|---|---|
| Reachable | `online` |
| State | `live.cp`: A → NotPluggedIn; B → PluggedInNoDemand; C, D → PluggedInCharging if `live.charging`, else PluggedInDemand; E, F → Fault. Offline: null (cannot be determined) |
| SupplyState | ChargingEnabled; Disabled after a Matter Disable once the device confirmed the 0 A pause (`limit.applied`); while only Kemi has it, and on a device that holds 6 A instead (`pause.unsupported`), ChargingEnabled; DisabledError with a CP fault. A device blocked in Kemi stays ChargingEnabled: it charges on the station's PWM without Kemi |
| FaultState | E → PilotShortCircuit, F → Other, else NoError |
| CircuitCapacity | `station_max_a` × 1000 (mA) |
| MaximumChargeCurrent | the lower of the limit in force and the station maximum (mA, per phase) |
| MinimumChargeCurrent | 6000 mA: Kemi's lowest limit today |
| ChargingEnabledUntil | what the control fabric asked for; null without an end |
| SessionID | counted by the bridge: +1 for each plug-in Kemi reports (`live.v2g_session_id`, else `plugged_since`) |
| SessionDuration | now − `live.plugged_since` |
| SessionEnergyCharged | `charge.energy_wh` × 1000 (mWh) |
| StateOfCharge | `live.soc`, else `last_soc.soc`, while plugged in |
| NextChargeTargetTime | session start + the EV's DepartureTime (ISO 15118-2) |
| NextChargeRequiredEnergy | the EV's EAmount × 1000 (mWh) |
| NextChargeStartTime, NextChargeTargetSoC | null |
| ActivePower | `metering.p_w`, else `live.power_w`; 0 when nothing is plugged in (mW) |
| CumulativeEnergyImported | sum of the sessions the bridge has seen (kept in its state file) |
| AbsMaxPower | station maximum × nominal voltage × phases (mW) |

The NextCharge* attributes carry what the EV reported. They are not user
targets. The bridge polls each device every `MATTER_POLL_MS` (2 s) and the
device list every 15 s.

### Events

EVConnected, EVNotDetected, EnergyTransferStarted, EnergyTransferStopped and
Fault are raised from the state changes the bridge sees between polls. No
events are raised while a device is offline; the change is reported when it
comes back. EnergyTransferStopped gives the reason EVSEStopped after a Matter
Disable, otherwise EVStopped.

## 3. Commands

| Matter command | `/v1` call | Notes |
|---|---|---|
| EnableCharging(until null, max) | `POST /v1/devices/{id}/limit` with `limit_a` = max / 1000 (0.1 A steps, rounded down) and `duration_s` = hold; renewed | max at or above the station maximum: `DELETE …/limit` |
| EnableCharging(until in the future, max) | the same, `duration_s` ending at `until` | at `until`: Disable; with a Kemi older than the power model (no pause), a 6 A limit without an end, and a warning in the log |
| EnableCharging(until 0 or in the past) | as Disable | § 9.3.8.4 |
| Disable | `POST …/limit` with `limit_a: 0` | a pause: PWM off in basic mode, a 0 W limit in ISO 15118-2; an older Kemi refuses 0 A (422) and the command fails with `INVALID_IN_STATE` |
| SetTargets | — | fails: Kemi keeps no targets, the HEMS schedules and sets the limit |
| GetTargets / ClearTargets | — | empty list / nothing to clear |
| StartDiagnostics | — | `FAILURE`: Kemi has no diagnostics mode |
| Energy EVSE Mode ChangeToMode | — | control fabric only; records the mode, changes nothing in Kemi |

Kemi's refusals come back as Matter statuses: 422 → `CONSTRAINT_ERROR` (for
example a limit above the station maximum), unknown device → `INVALID_IN_STATE`, Kemi
unreachable → `BUSY`.

**Limits below 6 A.** The bridge passes any maximum on unchanged. Kemi raises
a limit above 0 to the EV's own minimum in a digital session and to 6 A in
basic mode (the PWM floor); 0 is a pause. MinimumChargeCurrent stays 6 A, the
current Kemi guarantees in every mode. Schedules: Kemi takes charging
profiles as in OCPP 2.0.1 (`/v1/devices/{id}/charging-profiles`); the bridge
does not map Matter targets onto them (SetTargets still fails).

## 4. Running it

```
docker compose exec kemi kemi keys create matter --rights read,control
# put the key into .env as KEMI_MATTER_API_KEY
docker compose --profile matter up -d --build
docker compose logs matter    # the pairing code of an uncommissioned bridge
```

Then commission it from the HEMS first. To add another ecosystem, open a
commissioning window from the HEMS (multi-admin).

The bridge needs IPv6 and mDNS on the home network, hence the host network.
Its state is in `/data/matter`: the Matter storage (fabrics, endpoint numbers)
and `kemi-bridge.json`, the bridge's own state:
- the control fabric;
- session counters and cumulative energy;
- the passcode and discriminator, generated at the first start, never the
  well-known development defaults;
- the limits it keeps alive.

Settings (all optional except the key): `KEMI_MATTER_API_KEY`,
`KEMI_API_URL`, `MATTER_CONTROL`, `MATTER_VENDOR_ID`, `MATTER_PRODUCT_ID`,
`MATTER_PASSCODE`, `MATTER_DISCRIMINATOR`, `MATTER_PORT`,
`MATTER_LIMIT_HOLD_S`, `MATTER_POLL_MS`, `MATTER_LIST_MS`,
`MATTER_NODE_LABEL`, `MATTER_SERIAL`, `MATTER_STORAGE_PATH`.

## 5. Licences and certification

- The stack is [matter.js](https://github.com/project-chip/matter.js)
  (`@matter/main` 0.18.1, Apache-2.0) with the `@noble` cryptography
  libraries (MIT). Using, changing and shipping it needs no agreement.
- **The name "Matter", the logo and interoperability with certified
  ecosystems need certification by the Connectivity Standards Alliance:**
  - membership;
  - a Vendor ID;
  - device attestation certificates (PAI/DAC);
  - testing at an authorised test laboratory;
  - the certification entry in the Distributed Compliance Ledger.
- The default Vendor ID 0xFFF1 and the matter.js test attestation are for
  development only. Controllers commission them with a warning, or only in
  developer mode.
- A HEMS maker who ships Kemi usually certifies the product as a whole. The
  bridge could then be part of that maker's own Matter product (their Vendor
  ID, their certification) rather than ours. To be decided with the first
  HEMS partner.

## 6. Checked and not checked

Checked (28.11.2026):
- 16 unit tests of the mapping, the control rules and the state file
  (`npm test`).
- `test/e2e-kemi.ts` against a running Kemi with fleetgen devices, on a
  simulated Matter network:
  - commissioning, with the first fabric becoming the control fabric;
  - reading the EVSE attributes;
  - EnableCharging becoming a Kemi limit from the key `matter`;
  - 4 A → `CONSTRAINT_ERROR`, Disable → `INVALID_IN_STATE`;
  - a second fabric added through an enhanced commissioning window, which
    reads and gets `UNSUPPORTED_ACCESS` for commands;
  - a `/v1` limit from the HEMS key ending the Matter request;
  - a maximum at the station limit clearing the limit;
  - a timed enable ending with the requested time.

Not checked:
- **A real IP network.** The work environment has no IPv6, so the bridge
  has not run on a real home network or with a commercial controller (Home
  Assistant, Apple Home, Google Home, SmartThings, a HEMS). This is the next
  test, on the Raspberry Pi bench.
- The image build (no Docker daemon here).
- The events on a real plug-in and unplug. The code path exists; the e2e
  devices were already plugged in.
- Restart of the bridge: control fabric and endpoint numbers survive in the
  storage. Not tested end to end.
- **Conformance gaps known today:**
  - per-phase child endpoints (Electrical Sensor per phase) are missing; the
    EVSE device type asks for them on three-phase EVSEs;
  - the measurement accuracy figure is a rough bound, not a calibrated value;
  - no certification test run (chip-tool / the CSA test harness) has been
    made.
