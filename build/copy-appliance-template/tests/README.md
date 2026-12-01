# Smoke test the template's native file export

Use a disposable clone of the rebuilt template. From the workstation, prepare
a test disk with a known first sector:

```sh
printf 'forklift-nbd-smoke\n' > probe.raw
truncate -s 1M probe.raw
qemu-img convert -f raw -O vmdk -o subformat=streamOptimized probe.raw probe.vmdk
```

Import `probe.vmdk` and attach it to the clone as a writable disk (on QEMU,
attach `probe.raw` with `format=raw`). Do not mount it. Identify it with `lsblk`
in the guest. With key-based root SSH access to the clone, run on the workstation:

```sh
build/copy-appliance-template/tests/guest-nbd-smoke.sh root@clone /dev/sdb
```

The workstation needs bash, SSH, Python 3 with libnbd bindings (`python3-libnbd`)
and OpenSSL. The test uses a transient systemd unit and an SSH tunnel; it needs
an unused loopback port on both machines (default `21089`, set `SMOKE_PORT` to
override). No client tools or certificates need to be installed on the guest.
The probe checks the known sector and sends a write of the same bytes, even
when the export advertises read-only. It expects the server to return `EPERM`.
It repeats this over mutual TLS and checks that plaintext, missing client
certificates, and untrusted client certificates cannot read the export.

## Guest invocation

The payload baked by both builders provides the normal nbdkit file-plugin CLI:

```sh
/usr/local/bin/nbdkit -f -r -p "$port" --tls=off file "$device"
/usr/local/bin/nbdkit -f -r -p "$port" --tls=require --tls-verify-peer \
    --tls-certificates="$certdir" file "$device"
```

The launcher replaces itself with the foreground server. `device` is an
absolute guest block-device path. `certdir` is an absolute directory containing
`ca-cert.pem`, `server-cert.pem`, and `server-key.pem`; no client or CA private
key is needed on the guest. The caller needs read access to the device and the
credentials. No special environment or plugin path is required.

## Warm snapshot reads

The `warm-guest` spec runs the CopyAppliance deploy and export runners against
govmomi's vCenter simulator. It mirrors confirmed disk changes into a live
QEMU guest. A libnbd client (`nbdcopy`) reads each 1 MiB VMDK over mutual TLS
using the connection the migration looks up by base VMDK path. All snapshots
have the same disk serial, size and export port, but different bytes. On the
CentOS Stream 9 guest, an open disk descriptor reserves the old device name
until the exporter exits. Two precopies exercise `/dev/vdb` → `/dev/vdc` →
`/dev/vdb` without stopping the service during release.

On an x86-64 Linux workstation, install Go, QEMU with KVM and user-mode
networking, `qemu-img`, `nbdcopy`, OpenSSH, `unshare`, and `ip`. Use a fresh
qcow2 copy appliance with the baked payload and root key access. To prepare
one from a standalone CentOS Stream 9 GenericCloud qcow2 and this checkout:

```sh
work=$(mktemp -d)
cp --reflink=auto "$BASE_QCOW2" "$work/guest.qcow2"
ssh-keygen -q -t ed25519 -N '' -f "$work/key"
podman build -t localhost/warm-nbd-builder -f build/copy-appliance-template/Containerfile.builder .
podman run --rm --device=/dev/kvm --security-opt=label=disable -v "$work:/work" \
    --entrypoint virt-customize localhost/warm-nbd-builder -a /work/guest.qcow2 \
    --ssh-inject root:file:/work/key.pub --run-command 'touch /etc/cloud/cloud-init.disabled' \
    --copy-in /usr/share/copy-appliance-template/appliance-root.tar.gz:/root \
    --run /usr/local/bin/extract-appliance-root
export WARM_NBD_IMAGE="$work/guest.qcow2" WARM_NBD_KEY="$work/key"
```

Run from the repository root. The network namespace isolates the controller's
standard SSH, announcement and NBD ports from host services. QEMU uses a
temporary overlay; the test does not modify the input image.

```sh
unshare -Urn sh -ec 'ip link set lo up; go test -v ./pkg/controller/copyappliance -run "^TestCopyAppliance$" -count=1 -ginkgo.label-filter=warm-guest'
```
