# Kemi: bench on Ubuntu 24.04

How to run Kemi and its checks on one Ubuntu 24.04 machine with Docker, with
simulated devices (`fleetgen`). Kemi uses its own PKI (`PKI_MODE=own`): the
service layer is not involved. Plan of the work: steps 2–4 of the Kemi work
plan; the checks: [deploy/bench/bench.sh](../deploy/bench/bench.sh).

## 1. Docker

Docker Engine with the compose plugin, from Docker's own repository (the
`docker.io` package of Ubuntu works too, but has no compose plugin):

```
sudo apt-get update && sudo apt-get install -y ca-certificates curl git python3
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] \
  https://download.docker.com/linux/ubuntu $(. /etc/os-release; echo $VERSION_CODENAME) stable" |
  sudo tee /etc/apt/sources.list.d/docker.list >/dev/null
sudo apt-get update && sudo apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin
sudo usermod -aG docker "$USER"     # then log out and in
docker compose version
```

Ports Kemi takes on the host (host network): 8883 (devices, TLS), 8080 (the
API; `KEMI_API_ADDR`), 1883 on the loopback only (Kemi's own process), 8090
on the loopback (metrics). Check they are free:
`sudo ss -ltnp | grep -E ':(8883|8080|1883|8090) '`. A Mosquitto of the host
on 1883 must be stopped or moved.

## 2. Kemi

```
git clone git@github.com:Chargetronic/kemi.iso15118_server.git
cd kemi.iso15118_server
git checkout dev/matter
cp .env.example .env
```

In `.env`:
- `PKI_MODE=own`;
- `KEMI_BROKER_NAMES`: the names and addresses devices use for this machine,
  e.g. `kemi-bench kemi-bench.local 192.168.1.20`. The first one is what the
  bench connects to; it must resolve on the machine (the host name does).

```
docker compose up -d --build        # the first build: 5-10 minutes
docker compose ps                   # kemi: healthy
docker compose logs kemi | head -30 # PKI created, broker and API up
docker compose exec kemi kemi keys create hems --rights read,control
curl -s -H "X-API-Key: <the key>" http://127.0.0.1:8080/v1/system
```

The build runs the Go tests; a failure there stops it: send the log.

## 3. The checks

```
deploy/bench/bench.sh all
```

| Check | What it does | Passes when |
|---|---|---|
| `tls` | verifies the broker certificate with Kemi's CA; a client without a certificate; 3 devices (2 ISO 15118-2, 1 PWM) over TLS with certificates from Kemi's CA; a 10 A limit through the API | certificate verified, the client refused, all sessions end without errors, the limit reaches all 3 |
| `block` | blocks a device through the API and asks the broker (MQTT 5, QoS 1) whether that device may publish in its subtree; unblocks | allowed, then "not authorized", then allowed again, each within 30 s (the time is printed) |
| `restart` | 3 digital sessions; `docker compose restart kemi` in the middle; the devices reconnect | all 3 sessions end normally (no timeout, no FAILED_UnknownSession) |
| `capacity` | 50 devices (`BENCH_N`) for 4 minutes (`BENCH_MINUTES`), 70 % ISO and 30 % PWM; a limit to all halfway; CPU and memory of the container every 10 s | all sessions, no timeouts, the limit delivered to at least 90 % |

Closer to a Raspberry Pi: `BENCH_CPUS=1 BENCH_MEM=1g deploy/bench/bench.sh capacity`.

Results: `results/bench-<time>/summary.txt`, with the logs and reports of each
run. Send the folder (or `summary.txt` and the failing logs).

The bench creates an API key `bench` (read, control) once and keeps it in
the data volume (`/data/bench/api.key`). Devices are simulated (prefixes
`tls-`, `blk-`, `rst-`, `cap-`); they stay in the device list. To start from
a clean Kemi: `docker compose down -v` (removes all data, the PKI included).

### When `block` fails

The way of a block: the API → the engine (log `device blocked`) → the
retained list on `svc/blocked` → `kemi-run.sh` writes the devices' ACL and
reloads the broker (log `kemi-run: ... block list -> ACL (N blocked), broker
reloaded`). A failed step leaves `results/bench-<time>/block-blocked.txt` (or
`block-unblocked.txt`): the list, the ACL and the log lines.

| What the file shows | Meaning | What to do |
|---|---|---|
| `device blocked` in the log, no `kemi-run: ... block list` line after it, the ACL without the device | the block list watcher of `kemi-run.sh` is not running | `docker compose restart kemi`; report it with the file. Before the fix of 29.11.2026 this happened when the watcher started before the broker listened (see below) |
| `kemi-run: ... (1 blocked)` and the ACL has `topic deny dev/<id>/#`, but the probe was still allowed | the broker did not take the new ACL | `docker compose logs kemi \| grep -i reload`; report it |
| no `device blocked` | the API call did not reach the engine | the HTTP code of `PUT /v1/devices/{id}/block` in the bench output |
| `kemi-run: ... block list subscriber ended`, then a `block list` line within seconds | the watcher reconnected (a broker restart): normal | — |

Found 29.11.2026: under `set -e`, a watcher whose subscriber ended (the
broker not yet listening at the start of the container) stopped for good, and
blocks no longer reached the broker until Kemi restarted. The first `block`
check after a fresh start failed; a repeat after `restart` passed. Fixed in
`deploy/kemi-run.sh` (`set +e` in the watcher, its log lines).

## 4. The Matter bridge

```
docker compose exec kemi kemi keys create matter --rights read,control
# the key into .env: KEMI_MATTER_API_KEY=...
docker compose --profile matter up -d --build
docker compose logs matter | grep -i "pairing code"
```

Commission it first from the controller that plays the HEMS (Home Assistant,
chip-tool). The steps and the checks: [matter.md](matter.md), sections 4 and 6.

## 5. Without Docker

`BENCH_MODE=native` runs the same checks against a Kemi installed on the
host: `kemi`, `kemi-pki`, `kemi-run`, `fleetgen` and the Mosquitto clients on
the PATH, `KEMI_DATA` its data folder, `BENCH_RESTART_CMD` how to restart it
(e.g. `systemctl restart kemi`). This is how the checks were run while
writing them (Ubuntu 24.04, Mosquitto 2.0.20).
