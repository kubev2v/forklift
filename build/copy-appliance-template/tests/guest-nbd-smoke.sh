#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 || ! $2 =~ ^/dev/[a-zA-Z0-9_-]+$ ]]; then
  echo "usage: $0 ROOT_SSH_DESTINATION /dev/TEST_DISK" >&2
  exit 2
fi
guest=$1
device=$2
port=${SMOKE_PORT:-21089}
[[ $port =~ ^[0-9]{1,5}$ && $guest != -* ]] || exit 2
umask 077
work=$(mktemp -d)
unit=nbd-smoke-${work##*.}
certs=/run/$unit
ssh_to_guest=(ssh -S "$work/ssh" "$guest")
cleanup() {
  if [[ -S $work/ssh ]]; then
    "${ssh_to_guest[@]}" "systemctl stop $unit.service; rm -rf $certs" || true
    ssh -S "$work/ssh" -O exit "$guest" || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT
ssh -o BatchMode=yes -o ExitOnForwardFailure=yes -o ConnectTimeout=10 \
  -M -S "$work/ssh" -fNT -L "127.0.0.1:$port:127.0.0.1:$port" "$guest"
"${ssh_to_guest[@]}" test -b "$device"
if [[ $("${ssh_to_guest[@]}" blockdev --getro "$device") != 0 ]]; then
  echo "the test disk must be writable so that write rejection tests the server" >&2
  exit 1
fi

start_export() {
  "${ssh_to_guest[@]}" systemd-run --collect --service-type=exec --unit="$unit" \
    /usr/local/bin/nbdkit -f -r -i 127.0.0.1 -p "$port" "$@" file "$device"
}

probe() {
  timeout 15 python3 "$(dirname "$0")/probe-nbd.py" "$port" "$@"
}

start_export --tls=off
probe allow
echo 'PASS: read the test disk over plain NBD; write rejected'
"${ssh_to_guest[@]}" systemctl stop "$unit.service"

mkdir "$work/server" "$work/client" "$work/no-client-cert" "$work/untrusted"
keyargs=(-newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes)
openssl req -x509 -days 1 "${keyargs[@]}" -subj /CN=Smoke-CA \
  -addext basicConstraints=critical,CA:TRUE -keyout "$work/ca-key.pem" -out "$work/ca-cert.pem"
for role in server client; do
  cp "$work/ca-cert.pem" "$work/$role/"
  openssl req -new "${keyargs[@]}" -subj "/CN=$role" \
    -keyout "$work/$role/$role-key.pem" -out "$work/$role.csr"
  printf 'extendedKeyUsage=%sAuth\n' "$role" > "$work/ext"
  if [[ $role == server ]]; then echo 'subjectAltName=IP:127.0.0.1' >> "$work/ext"; fi
  openssl x509 -req -in "$work/$role.csr" -CA "$work/ca-cert.pem" -CAkey "$work/ca-key.pem" \
    -CAcreateserial -days 1 -extfile "$work/ext" -out "$work/$role/$role-cert.pem"
done
cp "$work/ca-cert.pem" "$work/no-client-cert/"
cp "$work/ca-cert.pem" "$work/untrusted/"
openssl req -x509 -days 1 "${keyargs[@]}" -subj /CN=untrusted -addext extendedKeyUsage=clientAuth \
  -keyout "$work/untrusted/client-key.pem" -out "$work/untrusted/client-cert.pem"

tar -cf - -C "$work/server" . | "${ssh_to_guest[@]}" "mkdir -m700 $certs && tar -xf - -C $certs"
start_export --tls=require --tls-verify-peer --tls-certificates="$certs"
probe allow "$work/client"
echo 'PASS: read the test disk over mutual TLS; write rejected'
probe deny
probe deny "$work/no-client-cert"
probe deny "$work/untrusted"
probe allow "$work/client"
echo 'PASS: TLS-required export rejected plain, uncertified and untrusted clients'
