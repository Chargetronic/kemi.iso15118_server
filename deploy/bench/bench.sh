#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Contributors to the project. See NOTICE.

# Bench checks of a running Kemi with simulated devices (fleetgen): TLS with
# client certificates, the block list in the broker, a restart in the middle
# of sessions, capacity. Run on the host from the repository:
#
#   deploy/bench/bench.sh all            every check
#   deploy/bench/bench.sh tls|block|restart|capacity
#
# Kemi in Docker (default): the compose service "kemi" of this repository.
# Kemi installed on the host (BENCH_MODE=native): commands run directly and
# BENCH_RESTART_CMD restarts it (e.g. "systemctl restart kemi").
#
# Settings (environment):
#   BENCH_API        API base as seen from the host (default http://127.0.0.1:8080)
#   BENCH_N          devices in the capacity check (default 50)
#   BENCH_CPUS, BENCH_MEM   capacity under a limit, Docker only (e.g. 1 and 1g)
#   BENCH_MINUTES    length of the capacity run (default 4)
#
# Results: results/bench-<time>/ (summary.txt, the fleetgen logs and reports).
# Only simulated devices; the bench key ("bench", read and control) is
# created once and kept in the data volume.
set -uo pipefail
cd "$(dirname "$0")/../.."

MODE=${BENCH_MODE:-docker}
API=${BENCH_API:-http://127.0.0.1:8080}
OUT=results/bench-$(date +%Y%m%d-%H%M%S)
mkdir -p "$OUT"
FAILED=0

log() { echo "$*" | tee -a "$OUT/summary.txt"; }
pass() { log "PASS  $*"; }
fail() { log "FAIL  $*"; FAILED=1; }
info() { log "      $*"; }
die() { log "ERROR $*"; exit 2; }

# --- where Kemi runs

if [ "$MODE" = docker ]; then
  DC=${BENCH_COMPOSE:-docker compose}
  DATA=/data
  kx() { $DC exec -T kemi "$@"; }
  # fleetgen in a one-off container of the same image: host network, the data volume (the CA)
  fleet_fg() { local name=$1; shift; $DC run --rm --no-deps -T --name "kemi-bench-$name" --entrypoint fleetgen kemi "$@"; }
  fleet_bg() { local name=$1; shift; $DC run -d --rm --no-deps --name "kemi-bench-$name" --entrypoint fleetgen kemi "$@" >/dev/null; }
  fleet_wait() { docker wait "kemi-bench-$1" >/dev/null 2>&1 || true; }
  fleet_log() { docker logs "kemi-bench-$1" 2>&1; }
  kemi_restart() { $DC restart kemi >/dev/null; }
  kemi_cid() { $DC ps -q kemi; }
  kemi_logs() { $DC logs --no-color --since "$1" kemi 2>&1; }
  kemi_stats() { docker stats --no-stream --format '{{.CPUPerc}} {{.MemUsage}}' "$(kemi_cid)" | awk '{gsub("%","",$1); print $1, $2}'; }
elif [ "$MODE" = native ]; then
  DATA=${KEMI_DATA:-/data}
  export KEMI_DB=${KEMI_DB:-$DATA/kemi.db} KEMI_PKI_DIR=${KEMI_PKI_DIR:-$DATA/pki}
  kx() { "$@"; }
  BGDIR=$OUT/bg
  mkdir -p "$BGDIR"
  fleet_fg() { shift; fleetgen "$@"; }
  fleet_bg() { local name=$1; shift; (fleetgen "$@" > "$BGDIR/$name.log" 2>&1; echo $? > "$BGDIR/$name.rc") & echo $! > "$BGDIR/$name.pid"; }
  fleet_wait() { while [ ! -f "$BGDIR/$1.rc" ]; do sleep 1; done; }
  fleet_log() { cat "$BGDIR/$1.log"; }
  kemi_logs() { if [ -n "${BENCH_LOG_CMD:-}" ]; then sh -c "$BENCH_LOG_CMD"; else echo "(set BENCH_LOG_CMD for Kemi's log)"; fi; }
  kemi_restart() { : "${BENCH_RESTART_CMD:?set BENCH_RESTART_CMD for BENCH_MODE=native}"; sh -c "$BENCH_RESTART_CMD"; }
  kemi_stats() { # %CPU (over one second, as docker stats) and RSS of the kemi process
    local pid; pid=$(pgrep -xo kemi) || { echo "0 0MiB"; return; }
    top -b -n 2 -d 1 -p "$pid" | awk -v p="$pid" '$1==p {c=$9; r=$6} END {
      if (r ~ /g$/) m = r * 1024; else if (r ~ /m$/) m = r + 0; else m = r / 1024
      printf "%s %.0fMiB\n", c, m }'
  }
else
  die "BENCH_MODE must be docker or native"
fi

command -v curl >/dev/null || die "curl is needed on the host"
command -v python3 >/dev/null || die "python3 is needed on the host"

# --- common

kx kemi healthcheck || die "Kemi is not healthy (kemi healthcheck)"

KEY=$(kx sh -c "cat $DATA/bench/api.key 2>/dev/null" || true)
if [ -z "$KEY" ]; then
  KEY=$(kx sh -c "umask 077; mkdir -p $DATA/bench && kemi keys create bench --rights read,control 2>/dev/null | tail -1 | tee $DATA/bench/api.key") ||
    die "cannot create the bench API key"
  [ -n "$KEY" ] || die "cannot create the bench API key (a key named bench exists? kemi keys revoke bench)"
fi

api() { # api METHOD PATH [BODY] -> body on stdout, status in $CODE
  local m=$1 p=$2 b=${3:-} r
  r=$(curl -s -o "$OUT/.api" -w '%{http_code}' -X "$m" -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
      ${b:+--data "$b"} "$API$p") || r=000
  CODE=$r
  cat "$OUT/.api"
}
jq_py() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }

api GET /v1/system >/dev/null
[ "$CODE" = 200 ] || die "API $API: HTTP $CODE (BENCH_API?)"

# the broker's name: the first name in its certificate (what devices verify)
SAN=$(kx sh -c "cat $DATA/pki/broker.san 2>/dev/null" || true)
[ -n "$SAN" ] || die "no $DATA/pki/broker.san: PKI_MODE=own expected for the bench"
FIRST=${SAN%%,*}
HOST=${FIRST#*:}
case "$FIRST" in IP:*) VERIFY="-verify_ip $HOST" ;; *) VERIFY="-verify_hostname $HOST" ;; esac
info "Kemi: $MODE; API $API; broker $HOST:8883 (certificate: $SAN)"

# fleetgen against the broker over TLS: the broker verified with Kemi's CA,
# every device with a certificate from Kemi's CA (CN = device id); devices
# reconnect after a lost connection, as real ones do
FLEET_TLS="-auto-reconnect -broker ssl://$HOST:8883 -ca $DATA/pki/ca.crt -client-ca $DATA/pki/ca.crt -client-ca-key $DATA/pki/ca.key"

report() { kx sh -c "cat $DATA/bench/$1.json"; }
# block_diag NAME: what the block list reached (the list, the devices' ACL, the
# kemi-run and engine log lines) into $OUT/block-NAME.txt, for a failed step
block_diag() {
  { echo "== $(date -u +%FT%TZ) $1"
    echo "-- $DATA/mqtt/blocked"; kx cat "$DATA/mqtt/blocked" 2>&1
    echo "-- $DATA/mqtt/auth/acl-devices"; kx cat "$DATA/mqtt/auth/acl-devices" 2>&1
    echo "-- log (block lines, last 5 min)"; kemi_logs 5m | grep -iE "block|kemi-run" | tail -40
  } > "$OUT/block-$1.txt"
  info "diagnostics: $OUT/block-$1.txt (docs/bench.md, \"block fails\")"
}

save() { report "$1" > "$OUT/$1.json" 2>/dev/null || true; }

# counts and latencies of a fleetgen report: "started ended timeouts failed setup_failed p95 lost"
summary() {
  python3 - "$OUT/$1.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
c = d.get("counts", {})
lat = d.get("latency", {})
t = sum(v for k, v in c.items() if k.startswith("v2g.timeout."))
f = sum(v for k, v in c.items() if k.startswith("v2g.failed_code."))
p95 = lat.get("v2g.all", {}).get("p95_ms", 0)
print(c.get("session.started", 0), c.get("session.ended", 0), t, f, c.get("session.setup_failed", 0),
      round(p95, 1), c.get("mqtt.connection_lost", 0) + c.get("mqtt.connect_failed", 0))
PY
}

wait_until() { # wait_until SECONDS CMD... : until CMD succeeds
  local s=$1; shift
  for _ in $(seq "$s"); do "$@" && return 0; sleep 1; done
  return 1
}

# --- checks

check_tls() {
  log "== tls: broker certificate, client certificates, sessions and a limit"
  # the output to a file first: grep -q ends the pipe at the first match and,
  # with pipefail, openssl's SIGPIPE (or its exit after the broker's
  # "certificate required" alert, a client without a certificate) failed it
  kx sh -c "echo | openssl s_client -connect $HOST:8883 -CAfile $DATA/pki/ca.crt $VERIFY -verify_return_error 2>&1" \
    > "$OUT/tls-broker-cert.txt" || true
  if grep -q 'Verify return code: 0 (ok)' "$OUT/tls-broker-cert.txt"; then
    pass "broker certificate verified for $HOST with Kemi's CA"
  else
    fail "broker certificate not verified for $HOST (KEMI_BROKER_NAMES? the name must resolve on this host)"
  fi
  if kx mosquitto_pub -h "$HOST" -p 8883 --cafile "$DATA/pki/ca.crt" -i bench-nocert -t dev/bench-nocert/x -m x >/dev/null 2>&1; then
    fail "a client without a certificate was let in"
  else
    pass "a client without a certificate is refused"
  fi
  fleet_fg tls $FLEET_TLS -prefix tls- -n 3 -profiles iso=0.67,pwm=0.33 -conn-rate 3 -plug-frac 1 -plug-spread 5s \
    -charge 60s -duration 90s -api "$API" -api-key "$KEY" -activate-at 40s -activate-n 3 -activate-limit 10 -activate-dur 300 \
    -report "$DATA/bench/tls.json" > "$OUT/fleet-tls.log" 2>&1
  save tls
  read -r st en to fa sf p95 lost < <(summary tls)
  info "sessions $st started / $en ended; V2G p95 $p95 ms; timeouts $to; failed codes $fa; lost connections $lost"
  [ "$st" -ge 3 ] && [ "$en" -ge 3 ] && [ "$to" = 0 ] && [ "$fa" = 0 ] && [ "$sf" = 0 ] && [ "$lost" = 0 ] &&
    pass "3 devices over TLS: ISO 15118-2 and PWM sessions without errors" ||
    fail "sessions over TLS (see fleet-tls.log)"
  read -r dev apierr < <(python3 -c "import json; a=json.load(open('$OUT/tls.json')).get('activation') or {}; print(a.get('delivered',0), a.get('api_errors',0))")
  [ "${dev:-0}" -ge 3 ] && [ "${apierr:-1}" = 0 ] && pass "limit 10 A through the API delivered to $dev devices" ||
    fail "limit through the API: delivered ${dev:-0}, API errors ${apierr:-?}"
}

pub_probe() { # may a client with the device's certificate publish in its subtree? (MQTT 5, QoS 1: the broker says)
  kx sh -c "mosquitto_pub -V 5 -q 1 -h $HOST -p 8883 --cafile $DATA/pki/ca.crt --cert $DATA/bench/$1.crt --key $DATA/bench/$1.key \
    -i bench-probe-\$\$ -t 'dev/$1/bench-probe' -m probe 2>&1; true"
}

check_block() {
  log "== block: the block list in the broker's ACL"
  local id=blk-00001
  fleet_bg blk $FLEET_TLS -prefix blk- -n 2 -profiles iso=1 -conn-rate 2 -plug-frac 1 -plug-spread 3s -charge 80s -duration 100s \
    -report "$DATA/bench/blk.json"
  if ! wait_until 30 sh -c "curl -s -o /dev/null -w '%{http_code}' -H 'X-API-Key: $KEY' $API/v1/devices/$id | grep -q 200"; then
    fail "device $id not seen by Kemi"; fleet_wait blk; return
  fi
  # a second certificate with the same CN for the probe (own CA)
  kx sh -c "umask 077; kemi-pki device $id 1 2>/dev/null > $DATA/bench/$id.pem &&
    awk -v k=$DATA/bench/$id.key -v c=$DATA/bench/$id.crt '/BEGIN .*PRIVATE KEY/{f=k} /BEGIN CERTIFICATE/{f=c} f{print > f}' $DATA/bench/$id.pem"
  api DELETE /v1/devices/$id/block >/dev/null # a clean start (an earlier run may have left it blocked)
  local denied=yes
  for _ in $(seq 15); do pub_probe $id | grep -qi "not authorized" || { denied=no; break; }; sleep 1; done
  if [ "$denied" = no ]; then pass "device publishes in its own subtree"; else fail "publish refused before the block"; fi
  api PUT /v1/devices/$id/block '{"reason":"bench"}' >/dev/null
  [ "$CODE" = 200 ] || [ "$CODE" = 202 ] || fail "PUT block: HTTP $CODE"
  denied=no
  local t0=$SECONDS
  for _ in $(seq 30); do pub_probe $id | grep -qi "not authorized" && { denied=yes; break; }; sleep 1; done
  if [ "$denied" = yes ]; then
    pass "blocked device: the broker refuses its messages (in $((SECONDS - t0)) s)"
  else
    fail "blocked device still allowed by the broker after 30 s"
    block_diag blocked
  fi
  api DELETE /v1/devices/$id/block >/dev/null
  denied=yes
  t0=$SECONDS
  for _ in $(seq 30); do pub_probe $id | grep -qi "not authorized" || { denied=no; break; }; sleep 1; done
  if [ "$denied" = no ]; then
    pass "unblocked device allowed again (in $((SECONDS - t0)) s)"
  else
    fail "unblocked device still denied after 30 s"
    block_diag unblocked
  fi
  fleet_wait blk; fleet_log blk > "$OUT/fleet-blk.log"
}

check_restart() {
  log "== restart: Kemi restarted in the middle of digital sessions"
  fleet_bg rst $FLEET_TLS -prefix rst- -n 3 -profiles iso=1 -conn-rate 3 -plug-frac 1 -plug-spread 3s -charge 120s -duration 150s \
    -report "$DATA/bench/rst.json"
  local charging=0
  for _ in $(seq 40); do
    charging=$(api GET /v1/devices | jq_py "sum(1 for x in d['devices'] if x['device_id'].startswith('rst-') and x.get('charging'))" 2>/dev/null || echo 0)
    [ "$charging" -ge 3 ] && break
    sleep 1
  done
  [ "$charging" -ge 3 ] || { fail "3 sessions did not start"; fleet_wait rst; return; }
  sleep 10
  local t0=$SECONDS
  kemi_restart
  wait_until 60 kx kemi healthcheck || { fail "Kemi did not come back"; fleet_wait rst; return; }
  info "Kemi back in $((SECONDS - t0)) s"
  fleet_wait rst; fleet_log rst > "$OUT/fleet-rst.log"; save rst
  read -r st en to fa sf p95 lost < <(summary rst)
  info "sessions $st started / $en ended; timeouts $to; failed codes $fa"
  [ "$st" = 3 ] && [ "$en" = 3 ] && [ "$to" = 0 ] && [ "$fa" = 0 ] &&
    pass "3 sessions survived the restart and ended normally" ||
    fail "sessions after the restart (see fleet-rst.log; failed codes: FAILED_UnknownSession means the state was lost)"
}

check_capacity() {
  local n=${BENCH_N:-50} min=${BENCH_MINUTES:-4}
  log "== capacity: $n devices for $min min${BENCH_CPUS:+, limit ${BENCH_CPUS} CPU}${BENCH_MEM:+, ${BENCH_MEM}}"
  if [ -n "${BENCH_CPUS:-}${BENCH_MEM:-}" ]; then
    [ "$MODE" = docker ] || die "BENCH_CPUS/BENCH_MEM: Docker only"
    docker update ${BENCH_CPUS:+--cpus "$BENCH_CPUS"} ${BENCH_MEM:+--memory "$BENCH_MEM" --memory-swap "$BENCH_MEM"} "$(kemi_cid)" >/dev/null ||
      die "docker update failed"
  fi
  local act=$((min * 60 / 2))
  fleet_bg cap $FLEET_TLS -prefix cap- -n "$n" -profiles iso=0.7,pwm=0.3 -conn-rate 10 -plug-frac 1 -plug-spread 30s \
    -charge "$((min * 60 - 30))s" -duration "${min}m" -api "$API" -api-key "$KEY" -activate-at "${act}s" -activate-n "$n" \
    -activate-limit 8 -activate-dur 300 -report "$DATA/bench/cap.json"
  local cpu_max=0 mem_max=0
  : > "$OUT/stats.txt"
  sleep 5
  while true; do
    if [ "$MODE" = docker ]; then docker inspect -f '{{.State.Running}}' "kemi-bench-cap" 2>/dev/null | grep -q true || break
    else [ -f "$OUT/bg/cap.rc" ] && break; fi
    kemi_stats >> "$OUT/stats.txt"
    sleep 10
  done
  fleet_wait cap; fleet_log cap > "$OUT/fleet-cap.log"; save cap
  read -r cpu_max mem_max < <(python3 - "$OUT/stats.txt" <<'PY'
import re, sys
cpu = mem = 0.0
for line in open(sys.argv[1]):
    p = line.split()
    if len(p) < 2: continue
    try: cpu = max(cpu, float(p[0]))
    except ValueError: pass
    m = re.match(r"([\d.]+)\s*([KMG]i?B)", p[1])
    if m:
        v = float(m.group(1)) * {"K": 1/1024, "M": 1, "G": 1024}[m.group(2)[0]]
        mem = max(mem, v)
print(round(cpu, 1), round(mem))
PY
)
  if [ -n "${BENCH_CPUS:-}${BENCH_MEM:-}" ]; then
    docker update --cpus 0 "$(kemi_cid)" >/dev/null 2>&1 || true
  fi
  read -r st en to fa sf p95 lost < <(summary cap)
  read -r dev apierr ap95 < <(python3 -c "
import json; r=json.load(open('$OUT/cap.json')); a=r.get('activation') or {}
l=r.get('latency',{}).get('activation.per_device',{})
print(a.get('delivered',0), a.get('api_errors',0), round(l.get('p95_ms',0)))")
  info "sessions $st/$n started; V2G p95 $p95 ms; timeouts $to; failed $fa; lost connections $lost"
  info "limit to all: delivered ${dev:-0}, API errors ${apierr:-?}, per device p95 ${ap95:-?} ms"
  info "Kemi process: CPU max ${cpu_max}% (100 % = one core), memory max ${mem_max} MiB"
  [ "$st" -ge "$n" ] && [ "$to" = 0 ] && [ "$fa" = 0 ] && [ "$lost" = 0 ] && [ "${dev:-0}" -ge $((n * 9 / 10)) ] &&
    pass "$n devices: all sessions, no timeouts, limit delivered" ||
    fail "capacity at $n devices (see fleet-cap.log)"
}

case "${1:-all}" in
  tls) check_tls ;;
  block) check_block ;;
  restart) check_restart ;;
  capacity) check_capacity ;;
  all) check_tls; check_block; check_restart; check_capacity ;;
  *) die "usage: $0 [all|tls|block|restart|capacity]" ;;
esac
log ""
[ "$FAILED" = 0 ] && log "all checks passed — $OUT" || log "some checks failed — $OUT"
rm -f "$OUT/.api"
exit "$FAILED"
