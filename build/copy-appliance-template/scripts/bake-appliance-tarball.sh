#!/usr/bin/env bash
# Build-time: install CentOS Stream 9 tools into a tarball that virt-customize
# unpacks onto the copyApplianceTemplate base image (see extract-appliance-root).
set -euxo pipefail

staging=/tmp/appliance-staging
root="${staging}/opt/copy-appliance-template/appliance-root"
tarball=/usr/share/copy-appliance-template/appliance-root.tar.gz

rm -rf "${staging}"
mkdir -p "${root}" "$(dirname "${tarball}")"

dnf_install=(
  dnf install -y
  --installroot="${root}"
  --releasever=9
  --nodocs
  --nogpgcheck
  --setopt=install_weak_deps=False
)
# Fedora dnf5 only sees repos inside the installroot. UBI 9 already has EL9 repos.
. /etc/os-release
if [[ "${ID}" == fedora ]]; then
  dnf_install+=(
    --repofrompath=cs9-baseos,https://mirror.stream.centos.org/9-stream/BaseOS/x86_64/os/
    --repofrompath=cs9-appstream,https://mirror.stream.centos.org/9-stream/AppStream/x86_64/os/
  )
fi
"${dnf_install[@]}" \
  nbdkit-server \
  nbdkit-basic-plugins \
  open-vm-tools

[[ -f "${root}/etc/vmware-tools/tools.conf" ]] || \
  cp "${root}/etc/vmware-tools/tools.conf.example" "${root}/etc/vmware-tools/tools.conf"

mkdir -p \
  "${staging}/etc/systemd/system/multi-user.target.wants" \
  "${staging}/etc/systemd/system/timers.target.wants" \
  "${staging}/etc/NetworkManager/system-connections" \
  "${staging}/usr/local/bin"

# Run nbdkit with the loader and shared libraries from the same RPM installroot.
cat > "${staging}/usr/local/bin/nbdkit" <<'EOF'
#!/bin/sh
root=/opt/copy-appliance-template/appliance-root
exec "$root/usr/lib64/ld-linux-x86-64.so.2" --library-path "$root/usr/lib64" "$root/usr/sbin/nbdkit" "$@"
EOF
chmod 755 "${staging}/usr/local/bin/nbdkit"

# nbdkit resolves the short plugin name "file" relative to its compiled-in guest path.
plugin=/usr/lib64/nbdkit/plugins/nbdkit-file-plugin.so
test -f "${root}${plugin}"
mkdir -p "$(dirname "${staging}${plugin}")"
ln -s /opt/copy-appliance-template/appliance-root${plugin} "${staging}${plugin}"

cp /usr/share/copy-appliance-template/systemd/*.service /usr/share/copy-appliance-template/systemd/*.timer \
  "${staging}/etc/systemd/system/"
install -m755 \
  /usr/local/bin/nbd-orchestrator \
  /usr/local/bin/copy-appliance-template-publish-guestinfo.sh \
  "${staging}/usr/local/bin/"
ln -sfn /opt/copy-appliance-template/appliance-root/etc/vmware-tools "${staging}/etc/vmware-tools"

want="${staging}/etc/systemd/system/multi-user.target.wants"
ln -sfn ../nbd-orchestrator.service "${want}/nbd-orchestrator.service"
ln -sfn ../copy-appliance-template-vgauthd.service "${want}/copy-appliance-template-vgauthd.service"
ln -sfn ../copy-appliance-template-vmtoolsd.service "${want}/copy-appliance-template-vmtoolsd.service"
ln -sfn ../copy-appliance-template-guestinfo-sync.timer \
  "${staging}/etc/systemd/system/timers.target.wants/copy-appliance-template-guestinfo-sync.timer"

cat > "${staging}/etc/NetworkManager/system-connections/vsphere-dhcp.nmconnection" <<'EOF'
[connection]
id=vsphere-dhcp
type=ethernet
autoconnect=true
autoconnect-priority=100

[ethernet]

[ipv4]
method=auto

[ipv6]
method=ignore
EOF
chmod 600 "${staging}/etc/NetworkManager/system-connections/vsphere-dhcp.nmconnection"

tar -czf "${tarball}" -C "${staging}" .
