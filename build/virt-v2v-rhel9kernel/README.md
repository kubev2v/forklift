# virt-v2v-rhel9kernel — XFSv4 + NFC

RHEL 10 userspace + RHEL 9 kernel. It uses the RHEL 10.2 virt-v2v (NFC aware)
and the RHEL 9 kernel for the libguestfs appliance so XFSv4 guests can be
mounted and repaired.

| File | Purpose |
|---|---|
| `Containerfile` | upstream / local build (UBI 10 + CentOS Stream 10 runtime, UBI 9 + CentOS Stream 9 kernel stage) |
| `Containerfile-downstream` | product-style build (subscribed RHEL 10.2 / RHEL 9 repos) |
| `repos/centos-stream9-kernel.repo` | CentOS Stream 9 BaseOS/AppStream/CRB repos the upstream kernel stage layers on UBI 9 |

Both images are labelled `mtv-virt-v2v-rhel9kernel` and are meant to be used as
the `VIRT_V2V_IMAGE_XFS` image.

## How the kernel is provided

The appliance is built at runtime by supermin. A dedicated `rhel9kernel` stage
provides the RHEL 9 kernel (`CONFIG_XFS_SUPPORT_V4=y`, `xfs.ko` in
`kernel-modules-core`); its `/lib/modules/5.14.*` tree is copied into the
runtime image as `/lib/modules/rhel9-kernel`, and the runtime sets:

```
SUPERMIN_MODULES=/lib/modules/rhel9-kernel
SUPERMIN_KERNEL=/lib/modules/rhel9-kernel/vmlinuz
```

libguestfs builds the appliance with `supermin --build` (from the
`/usr/lib64/guestfs/supermin.d` skeleton) using the installed packages; these
two environment variables are supermin's documented kernel/modules override and
point the appliance at the RHEL 9 kernel. Because the appliance is assembled
from the runtime image itself, guestfsd always matches the client library. On
x86_64 supermin reads the kernel version from the bzImage header, so the
version-independent `/lib/modules/rhel9-kernel` directory name works.

| Build | repos for the `rhel9kernel` stage |
|---|---|
| upstream | `registry.access.redhat.com/ubi9:9.8-1794186345` with the CentOS Stream 9 repos from `build/virt-v2v-rhel9kernel/repos/centos-stream9-kernel.repo` layered on top |
| downstream | `registry.redhat.io/ubi9:9.8-1794186345` with subscribed RHEL 9 repos |

The stage installs `qemu-img`, `libguestfs-devel`, `libguestfs-winsupport` and
`libguestfs-xfs`; the libguestfs toolchain pulls `kernel-core` and
`kernel-modules-core` (5.14, `CONFIG_XFS_SUPPORT_V4=y`, `xfs.ko` in
`kernel-modules-core`).

| Build | virt-v2v / libguestfs | appliance kernel / guestfsd |
|---|---|---|
| upstream | 2.13.x / 1.61 (CS10) | 5.14 (RHEL 9) / 1.61 |
| downstream | 2.10.x / 1.58 (RHEL 10.2) | 5.14 (RHEL 9) / 1.58 |

## Build upstream

```bash
make fetch-virtio-win-legacy           # legacy Windows drivers ISO (once)
make build-virt-v2v-rhel9kernel-image
```

## Build downstream

The downstream image is built directly (it needs a RHEL subscription):

```bash
podman build --platform linux/amd64 \
  -f build/virt-v2v-rhel9kernel/Containerfile-downstream \
  -t quay.io/kubev2v/forklift-virt-v2v-rhel9kernel:downstream .
```

## Verify

Check that the appliance is built with, and boots, the RHEL 9 kernel (the
appliance is built by supermin on first use, so this also exercises
`SUPERMIN_KERNEL`/`SUPERMIN_MODULES`):

```bash
podman run --rm --privileged -e LIBGUESTFS_DEBUG=1 \
  --entrypoint guestfish quay.io/kubev2v/forklift-virt-v2v-rhel9kernel:devel \
  -a /dev/null run 2>&1 | grep -m1 'Linux version'
# [    0.000000] Linux version 5.14.0-769.el9.x86_64 ...
```

Check virt-v2v accepts the NFC transport (the output contains no
`unknown input transport '-it nfc'`):

```bash
podman run --rm --entrypoint virt-v2v \
  quay.io/kubev2v/forklift-virt-v2v-rhel9kernel:devel \
  -it nfc -i disk /nonexistent
```

Check that an XFSv4 filesystem can be mounted. RHEL 10 `mkfs.xfs` writes
`crc=1` images, so create the v4 image with an older `mkfs.xfs` first:

```bash
truncate -s 256M /tmp/xfsv4.img
podman run --rm -v /tmp:/data quay.io/centos/centos:stream9 bash -c \
  'dnf -q install -y xfsprogs && mkfs.xfs -f -m crc=0 /data/xfsv4.img'

podman run --rm --privileged -e LIBGUESTFS_BACKEND=direct \
  -v /tmp/xfsv4.img:/data/xfsv4.img:ro \
  --entrypoint bash quay.io/kubev2v/forklift-virt-v2v-rhel9kernel:devel -c \
  'cp /data/xfsv4.img /tmp/x.img && guestfish -a /tmp/x.img run : mount /dev/sda /'
```

End-to-end: set the operator's `VIRT_V2V_IMAGE_XFS` to this image, then run a
plan with `xfsCompatibility: true` over an NFC (`VDDK_IMAGE=.../go-nfc`)
transfer against a RHEL guest with an XFSv4 root filesystem.

## Notes

- The appliance is built at runtime by supermin from the runtime image, with
  the RHEL 9 kernel supplied by `/lib/modules/rhel9-kernel`.
- virt-v2v, libguestfs and the appliance userspace are RHEL 10 / CentOS
  Stream 10; the kernel and its modules are RHEL 9.
- btrfs guests are unsupported: the RHEL 9 kernel provides no btrfs module.
- The `xfs_repair` wrapper is installed in the runtime image and
  `/usr/sbin/xfs_repair.original` is registered in
  `/usr/lib64/guestfs/supermin.d/hostfiles`, so supermin copies both into the
  appliance. `feature_xfs_repair_ignore` on the ForkliftController makes the
  wrapper suppress `xfs_repair` failures (`LIBGUESTFS_APPEND=xfs_repair_ignore=1`).
- supermin builds the appliance on first use and caches it under `/tmp`.
- The upstream runtime also carries the CentOS Stream 10 kernel
  (`6.12.0-*`, a `virt-v2v` dependency), so its `/lib/modules` holds two trees;
  the downstream runtime installs with `--exclude=kernel,...` and holds
  `rhel9-kernel`. `SUPERMIN_KERNEL`/`SUPERMIN_MODULES` select the RHEL 9 tree in
  both images; supermin's fallback search picks the newest kernel in
  `/lib/modules`.
- The operator bundle maps `VIRT_V2V_IMAGE_XFS` to this image.
