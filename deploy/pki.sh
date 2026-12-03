#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Copyright Contributors to the project. See NOTICE.

# PKI of one Kemi (taken from Imatra's pki/pki-init.sh): the CA the broker
# trusts for device certificates, the broker's TLS certificate, and in
# layer mode the bridge client certificate to the service layer.
#
#   PKI_MODE=own    (default) Kemi keeps its own CA: a bench or a home
#                   without the service layer. Device certificates: "device".
#   PKI_MODE=layer  the service layer keeps a root for this Kemi (a cloud of
#                   type "local") and issues the broker certificate (with the
#                   HEMS's local name / IP from the user's account), the bridge
#                   certificate (CN = cloud id) and the devices' certificates.
#                   Kemi holds no CA key: "import" puts the files in.
#
#   kemi-pki init                   (on every start) check / create
#   kemi-pki import DIR             layer: ca.crt, broker.crt + broker.key (or broker.pem),
#                                   bridge.crt + bridge.key (or bridge.pem), layer-ca.crt
#   kemi-pki ca                     print the CA certificate
#   kemi-pki device ID [DAYS]       own: device key and certificate, PEM on stdout
#   kemi-pki sign ID [DAYS] < CSR   own: certificate for a device CSR
#
# Broker names (own mode): KEMI_BROKER_NAMES, space-separated DNS names and
# IP addresses (default: the host name and host name.local). In layer mode
# the names are in the certificate the layer issued.
set -eu
PKI=${KEMI_PKI_DIR:-/data/pki}
mkdir -p "$PKI" && cd "$PKI"
MODE=${PKI_MODE:-own}
CMD=${1:-init}
DAYS=${DEVICE_CERT_DAYS:-365}

die() { echo "kemi-pki: $*" >&2; exit 1; }

check_id() {
  case "$1" in
    server|layer|kemi) die "'$1' is reserved" ;;
    *[!a-z0-9-]*|-*) die "device id '$1': lowercase letters, digits and '-' only" ;;
  esac
  n=$(printf '%s' "$1" | wc -c)
  [ "$n" -ge 3 ] && [ "$n" -le 63 ] || die "device id '$1': 3..63 characters"
}

perms() {
  [ -f ca.key ] && chmod 0600 ca.key
  for k in broker.key bridge.key; do [ -f "$k" ] && chmod 0600 "$k"; done
  chmod 0644 ca.crt broker.crt 2>/dev/null || true
  if id mosquitto >/dev/null 2>&1; then chown mosquitto broker.key; [ -f bridge.key ] && chown mosquitto bridge.key; fi
  return 0
}

client_ext() {
  printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth\n' > "$1"
}

split_pem() { # $1 file.pem $2 dir $3 name: key -> name.key, certificate -> name.crt
  awk -v k="$2/$3.key" -v c="$2/$3.crt" '/BEGIN .*PRIVATE KEY/{f=k} /BEGIN CERTIFICATE/{f=c} f{print > f}' "$1"
}

same_key() { [ "$(openssl x509 -in "$1" -noout -pubkey | openssl sha256)" = "$(openssl pkey -in "$2" -pubout | openssl sha256)" ]; }

case "$CMD" in
init)
  if [ "$MODE" = layer ]; then
    for f in ca.crt broker.crt broker.key; do
      [ -f "$f" ] || die "PKI_MODE=layer: $f missing — import the files from the service layer (kemi-pki import DIR)"
    done
    openssl verify -CAfile ca.crt broker.crt >/dev/null || die "broker.crt is not issued by ca.crt"
    openssl x509 -in broker.crt -noout -checkend $((7*24*3600)) >/dev/null ||
      echo "kemi-pki: warning: broker certificate expires within 7 days" >&2
    [ -f bridge.crt ] || echo "kemi-pki: no bridge.crt: no bridge to the service layer (registry)" >&2
    perms
    echo "kemi-pki ready (layer): CA $(openssl x509 -in ca.crt -noout -subject)"
    exit 0
  fi
  [ "$MODE" = own ] || die "PKI_MODE must be own or layer"
  host=$(hostname)
  NAMES=${KEMI_BROKER_NAMES:-"$host $host.local"}
  if [ ! -f ca.key ]; then
    [ ! -f ca.crt ] || die "ca.crt without ca.key (layer files?) — set PKI_MODE=layer or remove them"
    echo "kemi-pki: creating the CA of this Kemi"
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
      -keyout ca.key -out ca.crt -days 3650 -subj "/O=Kemi/CN=Kemi device CA ($host)" \
      -addext "basicConstraints=critical,CA:TRUE,pathlen:0" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
  fi
  san=""
  for n in $NAMES; do
    case "$n" in *[!0-9.:a-fA-F]*) t=DNS ;; *) t=IP ;; esac
    san="${san:+$san,}$t:$n"
  done
  first=${NAMES%% *}
  need=no
  if [ ! -f broker.crt ] || [ ! -f broker.san ] || [ "$(cat broker.san)" != "$san" ]; then
    need=yes
  elif ! openssl x509 -in broker.crt -noout -checkend $((30*24*3600)) >/dev/null; then
    need=yes
  fi
  if [ "$need" = yes ]; then
    echo "kemi-pki: broker certificate for $san"
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout broker.key -out broker.csr -subj "/CN=$first" 2>/dev/null
    printf 'subjectAltName=%s\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\n' "$san" > broker.ext
    openssl x509 -req -in broker.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out broker.crt -days 825 -sha256 -extfile broker.ext 2>/dev/null
    rm -f broker.csr broker.ext
    echo "$san" > broker.san
  fi
  perms
  echo "kemi-pki ready (own): $(openssl x509 -in broker.crt -noout -enddate)"
  ;;
import)
  [ "$MODE" = layer ] || die "import is for PKI_MODE=layer"
  src=${2:?usage: import DIR}
  t=$(mktemp -d)
  cp "$src"/* "$t"/ 2>/dev/null || true
  [ -f "$t/broker.pem" ] && [ ! -f "$t/broker.crt" ] && split_pem "$t/broker.pem" "$t" broker
  [ -f "$t/bridge.pem" ] && [ ! -f "$t/bridge.crt" ] && split_pem "$t/bridge.pem" "$t" bridge
  for f in ca.crt broker.crt broker.key; do [ -f "$t/$f" ] || die "$src/$f (or broker.pem) missing"; done
  openssl verify -CAfile "$t/ca.crt" "$t/broker.crt" >/dev/null || die "broker.crt is not issued by ca.crt"
  same_key "$t/broker.crt" "$t/broker.key" || die "broker.key does not match broker.crt"
  if [ -f "$t/bridge.crt" ]; then
    same_key "$t/bridge.crt" "$t/bridge.key" || die "bridge.key does not match bridge.crt"
    [ -f "$t/layer-ca.crt" ] || die "bridge.crt without layer-ca.crt (the CA of the layer's broker)"
  fi
  for f in ca.crt broker.crt broker.key bridge.crt bridge.key layer-ca.crt; do [ -f "$t/$f" ] && cp "$t/$f" "$f"; done
  rm -rf "$t" broker.san
  perms
  echo "imported: CA $(openssl x509 -in ca.crt -noout -subject); restart Kemi"
  ;;
ca)
  cat ca.crt
  ;;
device|sign)
  [ "$MODE" = own ] || die "PKI_MODE=$MODE: device certificates come from the service layer"
  [ -f ca.key ] || die "no CA key: run init first"
  id=${2:?usage: $CMD <id> [days]}; days=${3:-$DAYS}
  check_id "$id"
  t=$(mktemp -d)
  if [ "$CMD" = device ]; then
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "$t/k" -out "$t/csr" -subj "/CN=$id" 2>/dev/null
  else
    cat > "$t/csr"
    openssl req -in "$t/csr" -noout -verify 2>/dev/null || die "not a valid CSR"
    cn=$(openssl req -in "$t/csr" -noout -subject -nameopt multiline | sed -n 's/^ *commonName *= *//p')
    [ "$cn" = "$id" ] || die "the CSR's CN '$cn' is not '$id'"
  fi
  client_ext "$t/ext"
  openssl x509 -req -in "$t/csr" -CA ca.crt -CAkey ca.key -CAcreateserial -out "$t/c" -days "$days" -sha256 -extfile "$t/ext" 2>/dev/null
  [ "$CMD" = device ] && cat "$t/k"
  cat "$t/c"
  rm -rf "$t"
  echo "kemi-pki: device $id, $days days" >&2
  ;;
*)
  die "unknown command '$CMD' (init, import, ca, device, sign)"
  ;;
esac
