# Test report

What has been run and with what result. Newest first. How to run the same:
the unit tests in [README](../README.md) (build and test), the bench checks
in [bench.md](bench.md), what a tester should try in [testing.md](testing.md).

The runs below were made before the first public version: the branch names
and commit hashes refer to the development history, which is not public.

## 04.12.2026, reference bench, `v0.1.0-preview.1` (`c668e51`)

Host: VM on an Intel Core i5-8250U (1.6 GHz, up to 3.4 GHz turbo), Debian 13,
Docker. The limit (`docker update --cpus --memory`) applies to the Kemi
container only (engine and Mosquitto); the device fleet runs in its own
container. ISO 15118-20 off, the Matter bridge not running.

**Capacity under a resource limit** (`BENCH_CPUS`, `BENCH_MEM`, `BENCH_N`,
`BENCH_MINUTES=3 deploy/bench/bench.sh capacity`; 70 % ISO 15118-2 and 30 %
PWM sessions over TLS, a limit to all devices halfway):

| Limit | Devices | V2G p95, ms | Limit to all, p95, ms | CPU peak, % of a core | Memory peak, MiB | Result |
|---|---|---|---|---|---|---|
| 1 core / 1 GB | 4 | 42.6 | 69 | 6.9 | 27 | pass |
| 1 core / 1 GB | 20 | 45.4 | 69 | 4.8 | 35 | pass |
| 1 core / 1 GB | 50 | 44.5 | 121 | 25.7 | 44 | pass |
| 0.5 core / 512 MB | 4 | 42.8 | 53 | 1.5 | 45 | pass |
| 0.5 core / 512 MB | 20 | 45.5 | 81 | 5.5 | 46 | pass |
| 0.5 core / 512 MB | 50 | 44.9 | 171 | 26.0 | 47 | pass |
| 0.25 core / 256 MB | 4 | 45.0 | 49 | 1.6 | 46 | pass |
| 0.25 core / 256 MB | 20 | 44.2 | 147 | 4.3 | 49 | pass |
| 0.25 core / 256 MB | 50 | 44.5 | 527 | 18.1 (at the limit) | 52 | pass |

In every run: all sessions started and ended, no timeouts, no lost
connections, the limit delivered to all devices. The V2G response time does
not depend on the number of devices or the limit. The load shows only when a
limit goes to all devices at once; at a quarter of a core this stretches to
0.5 s (p95) for 50 devices.

**Start from an empty volume** (`PKI_MODE=own`: the CA, the broker
certificate and the secrets are made at the first start), a quarter of a core:

| Memory limit | Healthy after | Memory peak, MiB | Out of memory |
|---|---|---|---|
| 128 MB | 1 s | 17 | no |
| 64 MB | 1 s | 15 | no |

Memory was sampled once a second: a shorter peak may be missed.

**Disk and host:** the image 164 MB; the data volume 8.8 MB after all bench
runs (about 100 test devices, some hundreds of sessions); `dockerd` 91 MiB
and `containerd` 42 MiB resident on the bench host.

**Kemi on 128 MB and a quarter of a core, with the Matter bridge running**
(a separate test stack with empty volumes; 3-minute runs): 4, 10 and 50
devices pass; Kemi memory 31–55 MiB; a limit to all devices p95 53–109 ms
with up to 10 devices, about 0.5 s with 50.

**Matter bridge**, a quarter of a core. No Matter controller was connected:
the bridge kept the endpoints and polled Kemi (each device every 2 s), with
no subscribers. Without a limit it held 150 MiB.

| Bridge memory limit | Start from an empty volume | 10 devices | 50 devices |
|---|---|---|---|
| 96 MB | does not start (out of memory) | — | — |
| 128 MB | ready in 25 s, peak 107 MiB | 2 restarts (out of memory), peak 126 MiB | 9 restarts |
| 192 MB | — | no restart, peak 158 MiB, CPU 3.9 % on average | 1 restart, peak 189 MiB |
| 256 MB | — | no restart, peak 162 MiB, CPU 4.4 % on average | no restart, peak 251 MiB, CPU 9.8 % on average |

The bridge's memory approaches any limit given with 50 devices: a long run
will show whether this is the Node.js heap growing into the space or a leak.
Found on the way: the bridge image did not create `/data` for its user, so
the bridge stopped at its first start in Docker (fixed in this version's
image, CHANGELOG).

**Disk:** the Matter bridge image 505 MB; data after the runs with 10 and 50
devices 5.2–5.8 MB (database with its WAL).

**Requirements from these runs** (README, "Requirements"): Kemi 128 MB and a
quarter of an x86-64 core, 50 devices ran without errors; the Matter bridge
192 MB and a quarter of a core, verified with up to 10 devices. Not measured:
long runs, arm64 / Raspberry Pi, an install without Docker.

## 29.11.2026, reference bench, `main` (`fab4e43`)

`bench.sh all` on `kemi-bench` after the update: tls pass (the broker
certificate check passes now), restart pass (Kemi back in 3 s), capacity pass
(50 devices: no timeouts, V2G p95 45.2 ms, a limit to all with p95 199 ms,
Kemi at most 8.3 % of one core and 37 MiB). `block` failed: the broker did not
refuse the blocked device in 15 s; a repeat passed.

Cause (reproduced without Docker): the block list watcher in `kemi-run.sh`
stopped for good under `set -e` when its first subscriber ended because the
broker was not listening yet; blocks then never reached the broker's ACL.
Fixed in branch `fix/block-diag`: the watcher survives a subscriber that
ends and logs each ACL update; `bench.sh` waits up to 30 s, prints the time
and saves diagnostics on a failure ([bench.md](bench.md), "When `block`
fails"). After the fix, without Docker: `block` pass (blocked in 3 s,
unblocked in 3 s), and again after the subscriber was killed by hand (back in
2 s).

## 29.11.2026, branch `dev/power-fixes`

Unit tests (`go test ./...`, Go with libcbv2g; `npm test` in `matter/`):
all pass, among them:

- `internal/secc`: the power model, `SinglePhaseLeft` (phases fallback);
- `internal/store`: `TestPhasesBoth` on SQLite (set once per plug-in,
  cleared by the next plug-in);
- `matter`: 18 tests, among them Disabled only after the device confirmed
  the pause.

The SmartPlug bridge (prototype firmware): the pause as
X1, reported as basic + X1, ended by a limit, a clear or the TTL
(`test_pause.py`). The bench EV picks the AC mode from the station's offer
(checked with Josev 0.31.2).

Not yet run on the bench with this branch: the pause and the phases
fallback with the real SmartPlug bridge and its EV simulator.

## 29.11.2026, reference bench, branch `dev/power-model` (`45a3731`)

VM `kemi-bench`: Debian 13, 2 vCPU, 3.7 GB RAM, Docker 29.9.2, compose
v5.6.1. The image built on the VM; `deploy/bench/bench.sh all`:

| Check | Result |
|---|---|
| tls: client without a certificate refused; ISO 15118-2 and PWM sessions over TLS; a limit over the API | pass |
| tls: broker certificate for the host name | false FAIL: a fault of the check itself, fixed in `dev/power-fixes` (the certificate verified: `Verify return code: 0`) |
| block: the broker refuses a blocked device; unblock | pass |
| restart: Kemi restarted in the middle of 3 digital sessions | pass: Kemi back in 2 s, all sessions ended normally |
| capacity: 50 devices over TLS | pass: no timeouts, V2G p95 45 ms, a limit delivered to all with p95 151 ms; Kemi at most 6.6 % of one core and 37 MiB |

## 28.11.2026, without Docker, branch `dev/matter` (`a8b47b9`)

Ubuntu 24.04, Mosquitto 2.0.20, the same `kemi-run.sh` as in the image,
`BENCH_MODE=native`: all checks pass. 50 devices over TLS: V2G p95 14–16 ms,
a limit to all with p95 76–106 ms, Kemi at most 4 % of one core and 32 MiB.
