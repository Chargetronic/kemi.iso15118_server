# Kemi: scope and decisions

Status: draft of 28 November 2026. The Russian working copy with the vendor
survey lives in the project notes (`kemi_scope_ru.md`); this file is the
repository's English summary.

## Purpose

Kemi is the ISO 15118 server built for **makers of home energy management
systems (HEMS)**: they install it on their platform and work with it through
its local API. It serves a small number of charging devices in one home — 2 to
5, at most 10–20 — in one local network.

Kemi is self-contained and does not depend on the architecture of any HEMS:
its own MQTT broker, its own API, its own storage. The code is open (Apache
2.0); whoever wants it built in differently changes it.

## Decisions

| # | Decision |
|---|---|
| D1 | One centre of control. With Kemi on a HEMS, the HEMS controls charging: every interaction goes through the Kemi API. A VPP controls the HEMS as a whole, never Kemi directly. A device is bound either to an operator's server or to a Kemi instance, never both |
| D2 | A device does not know which server build it connects to (Imatra, Kemi or another); one firmware, no modes |
| D3 | Session traffic between a device and Kemi stays in the local network (the device's Wi-Fi) and never goes to the internet |
| D4 | The device's link to the service layer (TLS signature, mirror, summary, certificate) goes over Wi-Fi when the layer is reachable through it, otherwise over LTE; the user may forbid internet over Wi-Fi |
| D5 | The device's network profile is a network name and password (WPA2/WPA3-Personal), set when the user registers the HEMS in the Chargetronic account, together with the HEMS's local name or IP address |
| D6 | The MQTT broker is Kemi's own (Mosquitto), not the HEMS's |
| D7 | The service layer works as for Imatra: keys, device registration, certificates, the registry of bindings, operator change at the user's midnight. The registry still arrives in the server's broker as retained `registry/#` messages |
| D8 | How a HEMS gets its code or key is up to its maker; the service layer identifies the HEMS so that the user can connect a Chargetronic device to it |
| D9 | If Kemi or Wi-Fi is unreachable, the device falls back as with any server: cache until the TTL ends, then the station's PWM in transit. No fallback cloud over LTE |
| D10 | Separate repository; the engine core is copied from Imatra; fixes are carried over by hand ([provenance.md](provenance.md)) |
| D11 | Grid limits (§14a EnWG and similar) are decided by the HEMS; Kemi applies what the HEMS sends (a limit through the API) and has no grid-limit logic of its own |
| D12 | Apache 2.0; the repository stays private until it is debugged |
| D13 | Matter is a second door to the same control, not a second controller. An optional bridge (`kemi-matter`, a separate process) shows each device as a Matter EVSE and reads and commands only through `/v1` with its own key. Only the control fabric — the HEMS, by default the first fabric to commission the bridge — may command; every other fabric reads. Matter commands are the same limits as `/v1`; the last writer wins. Disable needs a 0 A pause in Kemi ([matter.md](matter.md)) |

## What changes against Imatra

| | Imatra | Kemi |
|---|---|---|
| Device protocol `dev/<id>/…`, Charging Loop cache, TTL, basic mode | — | unchanged |
| Device certificate (7 days, under the cloud root) | issued by the service layer | unchanged; a Kemi instance is a cloud of type "local" for the layer |
| Broker address in `cred/res` | public name | local name (`.local` via mDNS, or a name from the router) or IP; the broker certificate carries it, so the device checks it as usual |
| Registry delivery | the layer connects to the operator's broker (`push`) | Kemi's broker connects to the layer with an MQTT bridge (`bridge`) |
| Storage | Valkey + Postgres, relay, projector | working state in memory, events and commands in SQLite, one process |
| API | `/v1` behind Caddy, FastAPI | `/v1` in the local network with a key, in Go in the same process |
| Activations, pool, several engine instances | yes | no |

## Local API

The same `/v1` contract as Imatra, without group activations and the pool.
It is the only interface between Kemi and the HEMS: the HEMS reads data through
it and sends its control through it; what the HEMS does with the data is none
of Kemi's business. There are no separate MQTT topics for the HEMS.

| HEMS task | What Kemi gives or takes |
|---|---|
| The EV's need | SoC (when the EV reports it), energy to departure, departure time, maximum power, phases; the source of the data |
| Present power | power and per-phase current from the device (clamp current × nominal voltage — informative) |
| Power estimate | expected power given the limit, the mode (digital / PWM) and what the EV can take |
| Session summary | energy delivered, duration, end reason, final SoC where known, limits applied |
| Control of the available power | a limit per device (current or power, duration), its removal, confirmation; also how the HEMS passes a grid limit |

Plus: device block and settings, the connection code and the state of the link
to the service layer. The event feed is polled; for 2–20 devices in a local
network that costs nothing.

## Registry through an MQTT bridge

```
Layer: registry ──► layer broker: cloud/<cloud_id>/registry/# (retained, QoS 1)
                          ▲
                          │ outbound mTLS, CN = cloud_id, read-only on its subtree
Kemi:  broker ◄───────────┘  cloud/<cloud_id>/registry/#  →  registry/#
       the engine reads registry/# as Imatra does
```

The same bridge renews Kemi's broker certificate. The only thing asked of the
HEMS is to allow one outbound TLS connection to the service layer. Without
internet Kemi works on the registry it has; devices renew their own
certificates.

## Delivery

1. An OCI image for arm64 and amd64: engine, API and storage in one Go process
   plus Mosquitto.
2. An integration kit for HEMS makers: the image or a binary with systemd,
   platform requirements (Linux, port 8883 in the LAN, mDNS preferred, outbound
   access to the layer, a place for keys), the API, the connection-code
   contract, conformance tests.
3. A Home Assistant app and a Debian package for the reference install on a
   Raspberry Pi.
