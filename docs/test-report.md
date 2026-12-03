# Test report

What has been run and with what result. Newest first. How to run the same:
the unit tests in [README](../README.md) (build and test), the bench checks
in [bench.md](bench.md), what a tester should try in [testing.md](testing.md).

The runs below were made before the first public version: the branch names
and commit hashes refer to the development history, which is not public.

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
