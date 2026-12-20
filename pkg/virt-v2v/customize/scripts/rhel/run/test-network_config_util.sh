#!/bin/bash

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

PASS() { echo "PASS: $@" ; }
PASS() { ${PASS_IS_FATAL:-false} && { echo "PASS (unexpected): $@" >&2 ; exit 1 ; } || { echo "PASS: $@" ; } ; }
FAIL() { ${FAIL_IS_FATAL:-true} && { echo "FAIL: $@" >&2 ; exit 1 ; } || { echo "FAIL (known): $@" ; } ; }

header() { echo -e "\n#\n# $@\n#\n" ; }
show_file() { echo "// File '$1'" ; cat "$1" | sed "s/^/| /" ; echo "\\\\" ; }

test_dir() {
    export TEST_DIR=$(mktemp -d --suffix="-forklift")

    # Paths for the test
    export V2V_MAP_FILE="$TEST_DIR/tmp/macToIP"
    export NETWORK_SCRIPTS_DIR="$TEST_DIR/etc/sysconfig/network-scripts"
    export NETWORK_SCRIPTS_DIR_SUSE="$TEST_DIR/etc/sysconfig/network"
    export NETWORK_CONNECTIONS_DIR="$TEST_DIR/etc/NetworkManager/system-connections"
    export UDEV_RULES_FILE="$TEST_DIR/etc/udev/rules.d/70-persistent-net.rules"
    export SYSTEMD_LINK_DIR="$TEST_DIR/etc/systemd/network"
    export SYSTEMD_NETWORK_DIR="$TEST_DIR/run/systemd/network"
    export NETPLAN_DIR="$TEST_DIR/"
    export NM_LEASES_DIR="$TEST_DIR/var/lib/NetworkManager"
    export DHCLIENT_LEASES_DIR="$TEST_DIR/var/lib/dhclient"
    export WICKED_DIR="$TEST_DIR/var/lib/wicked"

    export IFQUERY_CMD="
      podman run
      -v $TEST_DIR/etc/network:/etc/network
      quay.io/kubev2v/ifquery:latest ifquery
    "
    export TEST_SRC_DIR=$1  #${SCRIPT_DIR}/ifcfg-test.d
    export EXPECTED_UDEV_RULE_FILE="$TEST_SRC_DIR/expected-udev.rule"

    export IN_TESTING=true
    export PATH=$PATH:"$TEST_DIR/bin"

    header "Testing: $(basename $TEST_SRC_DIR)"

    cp -a $TEST_SRC_DIR/root/* $TEST_DIR

    # Fix netplan config file permissions (netplan requires 600)
    if [ -f "$TEST_DIR/etc/netplan/50-netplan.yaml" ]; then
        chmod 600 "$TEST_DIR/etc/netplan/50-netplan.yaml"
    fi

    mkdir -p $(dirname "$UDEV_RULES_FILE")

    # Source the script under test
    {
    . ${SCRIPT_DIR}/network_config_util.sh
    } > $TEST_DIR/main.log 2>&1

    # Test 1: Verify the udev rules file was created
    if [ ! -f "$UDEV_RULES_FILE" ]; then
        [ "$FAIL_IS_FATAL" = "true" ] && show_file $TEST_DIR/main.log
        FAIL "UDEV_RULES_FILE not created."
    fi

    if ! cmp -s $EXPECTED_UDEV_RULE_FILE $UDEV_RULES_FILE ; then
        [ "$FAIL_IS_FATAL" = "true" ] && {
            show_file $UDEV_RULES_FILE
            diff -u $EXPECTED_UDEV_RULE_FILE $UDEV_RULES_FILE
            show_file $TEST_DIR/main.log
        }
        FAIL "The content of $UDEV_RULES_FILE does not match the expected rule."
    fi

    # Verify .link files were generated if expected
    if [ -d "$TEST_SRC_DIR/expected-link" ]; then
        for EXPECTED_LINK in "$TEST_SRC_DIR/expected-link"/*; do
            LINK_BASENAME=$(basename "$EXPECTED_LINK")
            ACTUAL_LINK="$SYSTEMD_LINK_DIR/$LINK_BASENAME"
            if [ ! -f "$ACTUAL_LINK" ]; then
                [ "$FAIL_IS_FATAL" = "true" ] && show_file $TEST_DIR/main.log
                FAIL "Expected .link file $LINK_BASENAME not found."
            fi
            if ! cmp -s "$EXPECTED_LINK" "$ACTUAL_LINK"; then
                [ "$FAIL_IS_FATAL" = "true" ] && {
                    show_file "$ACTUAL_LINK"
                    diff -u "$EXPECTED_LINK" "$ACTUAL_LINK"
                    show_file $TEST_DIR/main.log
                }
                FAIL ".link file $LINK_BASENAME does not match expected content."
            fi
        done
    fi

    PASS_IS_FATAL=false PASS $(basename $TEST_SRC_DIR)
    rm -rf "$TEST_DIR"
}

test_dirs() {
    for THE_DIR in $@;
    do test_dir "$THE_DIR";
    done
}

expected_to_pass_dirs() {
    local FAIL_IS_FATAL=true PASS_IS_FATAL=false
    test_dirs "$@"
}


expected_to_fail_dirs() {
    local FAIL_IS_FATAL=true PASS_IS_FATAL=true
    test_dirs "$@"
}


# Test systems using network-scripts
# ----------------------------------
expected_to_pass_dirs ${SCRIPT_DIR}/ifcfg-*-test.d;
expected_to_fail_dirs ${SCRIPT_DIR}/ifcfg-*-test-failure.d;

# Test systems using system-connections
# -------------------------------------
expected_to_pass_dirs ${SCRIPT_DIR}/networkmanager*-test.d;

# Test systems using netplan YAML
# -------------------------------
expected_to_pass_dirs ${SCRIPT_DIR}/netplan*-test.d;

# Pod network IPv6 fix (no macToIP required)
# -----------------------------------------
header "Pod IPv6: patch only Pod MAC nmconnection"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-test")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/ns-absent"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/ns-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
mkdir -p "$NETWORK_CONNECTIONS_DIR"
echo "00:50:56:97:33:d8" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
cat > "$NETWORK_CONNECTIONS_DIR/eth0.nmconnection" <<'EOF'
[connection]
id=eth0
type=ethernet
interface-name=eth0

[ipv4]
method=auto

[ipv6]
method=disabled
may-fail=false

[ethernet]
mac-address=00:50:56:97:33:D8
EOF
chmod 600 "$NETWORK_CONNECTIONS_DIR/eth0.nmconnection"
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
if grep -q '^method=auto' "$NETWORK_CONNECTIONS_DIR/eth0.nmconnection" \
    && grep -q '^may-fail=true' "$NETWORK_CONNECTIONS_DIR/eth0.nmconnection" \
    && grep -q '^gateway=fd10:0:2::1' "$NETWORK_CONNECTIONS_DIR/eth0.nmconnection"; then
    PASS "Pod MAC nmconnection patched"
else
    FAIL "Pod MAC nmconnection NOT patched"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv6: skip non-Pod MAC nmconnection"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-test")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/ns-absent"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/ns-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
mkdir -p "$NETWORK_CONNECTIONS_DIR"
echo "00:50:56:97:33:d8" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
cat > "$NETWORK_CONNECTIONS_DIR/other.nmconnection" <<'EOF'
[connection]
id=other
type=ethernet

[ipv6]
method=disabled
may-fail=false

[ethernet]
mac-address=00:11:22:33:44:55
EOF
chmod 600 "$NETWORK_CONNECTIONS_DIR/other.nmconnection"
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
if grep -q '^method=disabled' "$NETWORK_CONNECTIONS_DIR/other.nmconnection"; then
    PASS "non-Pod nmconnection left unchanged"
else
    FAIL "non-Pod nmconnection was modified"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv6: create ifcfg when ifcfg dir exists but no matching file (RHEL8)"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-ifcfg-test")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/network-scripts"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/network-scripts-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
# Create the ifcfg directory (empty) — simulates RHEL8 with no ifcfg for this NIC.
mkdir -p "$NETWORK_SCRIPTS_DIR"
echo "00:50:56:97:33:d8" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
CREATED_FILE="$NETWORK_SCRIPTS_DIR/ifcfg-pod-00-50-56-97-33-d8"
if [ -f "$CREATED_FILE" ] \
    && grep -q '^HWADDR=00:50:56:97:33:d8' "$CREATED_FILE" \
    && grep -q '^BOOTPROTO=dhcp' "$CREATED_FILE" \
    && grep -q '^ONBOOT=yes' "$CREATED_FILE" \
    && grep -q '^IPV6INIT=yes' "$CREATED_FILE" \
    && grep -q '^IPV6_DEFAULTGW=fd10:0:2::1' "$CREATED_FILE"; then
    PASS "Pod ifcfg created with correct settings (RHEL8)"
else
    echo "--- $CREATED_FILE ---"
    cat "$CREATED_FILE" 2>/dev/null || echo "(file not found)"
    FAIL "Pod ifcfg NOT created or missing settings"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv6: create keyfile when no ifcfg dir exists (RHEL9+)"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-keyfile-test")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/network-scripts-absent"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/network-scripts-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
echo "00:50:56:97:33:d8" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
CREATED_FILE="$NETWORK_CONNECTIONS_DIR/pod-00-50-56-97-33-d8.nmconnection"
if [ -f "$CREATED_FILE" ] \
    && grep -q '^mac-address=00:50:56:97:33:d8' "$CREATED_FILE" \
    && grep -q '^method=auto' "$CREATED_FILE" \
    && grep -q '^may-fail=true' "$CREATED_FILE" \
    && grep -q '^gateway=fd10:0:2::1' "$CREATED_FILE" \
    && grep -q '^autoconnect=true' "$CREATED_FILE"; then
    PASS "Pod keyfile created with correct settings (RHEL9+)"
else
    echo "--- $CREATED_FILE ---"
    cat "$CREATED_FILE" 2>/dev/null || echo "(file not found)"
    FAIL "Pod keyfile NOT created or missing settings"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv6: quoted HWADDR ifcfg is matched and patched"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-quoted-hwaddr")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/network-scripts"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/network-scripts-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
mkdir -p "$NETWORK_SCRIPTS_DIR"
echo "00:50:56:97:33:d8" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
cat > "$NETWORK_SCRIPTS_DIR/ifcfg-ens3" <<'EOF'
TYPE=Ethernet
BOOTPROTO=dhcp
ONBOOT=yes
HWADDR="00:50:56:97:33:D8"
DEVICE=ens3
EOF
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
if grep -q '^IPV6_DEFAULTGW=fd10:0:2::1' "$NETWORK_SCRIPTS_DIR/ifcfg-ens3" \
    && grep -q '^IPV6INIT=yes' "$NETWORK_SCRIPTS_DIR/ifcfg-ens3" \
    && grep -q '^IPV4_FAILURE_FATAL=no' "$NETWORK_SCRIPTS_DIR/ifcfg-ens3"; then
    PASS "quoted HWADDR ifcfg matched and patched"
else
    echo "--- ifcfg-ens3 ---"
    cat "$NETWORK_SCRIPTS_DIR/ifcfg-ens3" 2>/dev/null || echo "(file not found)"
    FAIL "quoted HWADDR ifcfg NOT matched/patched"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv4-only: no MACs file, no ifcfg created"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv4-only")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs-absent"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/network-scripts"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/network-scripts-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
mkdir -p "$NETWORK_SCRIPTS_DIR"
# No podNetworkIPv6MACs file — simulates IPv4-only cluster.
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
if ! ls "$NETWORK_SCRIPTS_DIR"/ifcfg-pod-* 2>/dev/null | grep -q .; then
    PASS "IPv4-only: no Pod ifcfg created (script is no-op)"
else
    echo "--- unexpected files ---"
    ls "$NETWORK_SCRIPTS_DIR"/ifcfg-pod-* 2>/dev/null
    FAIL "IPv4-only should not create Pod ifcfg files"
fi
rm -rf "$POD_IPV6_DIR"

header "Pod IPv6: created ifcfg omits DEVICE when udev name is unknown"
POD_IPV6_DIR=$(mktemp -d --suffix="-pod-ipv6-no-device")
export V2V_POD_NETWORK_IPV6_MACS_FILE="$POD_IPV6_DIR/podNetworkIPv6MACs"
export NETWORK_CONNECTIONS_DIR="$POD_IPV6_DIR/system-connections"
export NETWORK_SCRIPTS_DIR="$POD_IPV6_DIR/network-scripts"
export NETWORK_SCRIPTS_DIR_SUSE="$POD_IPV6_DIR/network-scripts-suse-absent"
export UDEV_RULES_FILE="$POD_IPV6_DIR/70-persistent-net.rules"
export V2V_MAP_FILE="$POD_IPV6_DIR/no-macToIP"
mkdir -p "$NETWORK_SCRIPTS_DIR"
# Use a MAC with no udev rule to confirm DEVICE is omitted.
echo "aa:bb:cc:dd:ee:ff" > "$V2V_POD_NETWORK_IPV6_MACS_FILE"
( . "${SCRIPT_DIR}/network_config_util.sh" ) >/dev/null 2>&1 || true
CREATED_FILE="$NETWORK_SCRIPTS_DIR/ifcfg-pod-aa-bb-cc-dd-ee-ff"
if [ -f "$CREATED_FILE" ] \
    && grep -q '^HWADDR=aa:bb:cc:dd:ee:ff' "$CREATED_FILE" \
    && ! grep -q '^DEVICE=' "$CREATED_FILE"; then
    PASS "created ifcfg omits DEVICE when udev name unknown"
else
    echo "--- $CREATED_FILE ---"
    cat "$CREATED_FILE" 2>/dev/null || echo "(file not found)"
    FAIL "created ifcfg should not contain DEVICE"
fi
rm -rf "$POD_IPV6_DIR"

header "Remap-only: rewrite HWADDR without macToIP"
REMAP_ONLY_DIR=$(mktemp -d --suffix="-remap-only-test")
mkdir -p "$REMAP_ONLY_DIR/network-scripts"
echo "00:50:56:b4:de:42=26:93:a9:0e:1e:42" > "$REMAP_ONLY_DIR/macRemap"
cat > "$REMAP_ONLY_DIR/network-scripts/ifcfg-ens224" <<'EOF'
TYPE=Ethernet
BOOTPROTO=none
ONBOOT=yes
DEVICE=ens224
HWADDR=00:50:56:b4:de:42
IPADDR=192.168.24.94
EOF
(
  export V2V_MAP_FILE="$REMAP_ONLY_DIR/no-macToIP"
  export V2V_MAC_REMAP_FILE="$REMAP_ONLY_DIR/macRemap"
  export V2V_POD_NETWORK_IPV6_MACS_FILE="$REMAP_ONLY_DIR/no-pod-macs"
  export NETWORK_SCRIPTS_DIR="$REMAP_ONLY_DIR/network-scripts"
  export NETWORK_SCRIPTS_DIR_SUSE="$REMAP_ONLY_DIR/ns-suse-absent"
  export NETWORK_CONNECTIONS_DIR="$REMAP_ONLY_DIR/nm-absent"
  export UDEV_RULES_FILE="$REMAP_ONLY_DIR/70-persistent-net.rules"
  export SYSTEMD_LINK_DIR="$REMAP_ONLY_DIR/systemd-network"
  . "${SCRIPT_DIR}/network_config_util.sh"
) >/dev/null 2>&1 || true
if grep -qi '^HWADDR=26:93:a9:0e:1e:42' "$REMAP_ONLY_DIR/network-scripts/ifcfg-ens224" \
    && grep -q 'ATTR{address}=="26:93:a9:0e:1e:42"' "$REMAP_ONLY_DIR/70-persistent-net.rules"; then
    PASS "remap-only rewrote HWADDR and udev without macToIP"
else
    echo "--- ifcfg ---"; cat "$REMAP_ONLY_DIR/network-scripts/ifcfg-ens224"
    echo "--- udev ---"; cat "$REMAP_ONLY_DIR/70-persistent-net.rules" 2>/dev/null || echo "(missing)"
    FAIL "remap-only did not rewrite guest NIC MAC"
fi
rm -rf "$REMAP_ONLY_DIR"

header "Remap-only: replace old-MAC udev rule so NAME can move"
REMAP_UDEV_DIR=$(mktemp -d --suffix="-remap-udev-test")
mkdir -p "$REMAP_UDEV_DIR/network-scripts"
echo "00:50:56:b4:de:42=26:93:a9:0e:1e:42" > "$REMAP_UDEV_DIR/macRemap"
cat > "$REMAP_UDEV_DIR/network-scripts/ifcfg-eth1" <<'EOF'
TYPE=Ethernet
BOOTPROTO=none
ONBOOT=yes
DEVICE=eth1
HWADDR=00:50:56:b4:de:42
IPADDR=192.168.1.10
EOF
printf 'SUBSYSTEM=="net",ACTION=="add",ATTR{address}=="00:50:56:b4:de:42",NAME="eth1"\n' \
  > "$REMAP_UDEV_DIR/70-persistent-net.rules"
(
  export V2V_MAP_FILE="$REMAP_UDEV_DIR/no-macToIP"
  export V2V_MAC_REMAP_FILE="$REMAP_UDEV_DIR/macRemap"
  export V2V_POD_NETWORK_IPV6_MACS_FILE="$REMAP_UDEV_DIR/no-pod-macs"
  export NETWORK_SCRIPTS_DIR="$REMAP_UDEV_DIR/network-scripts"
  export NETWORK_SCRIPTS_DIR_SUSE="$REMAP_UDEV_DIR/ns-suse-absent"
  export NETWORK_CONNECTIONS_DIR="$REMAP_UDEV_DIR/nm-absent"
  export UDEV_RULES_FILE="$REMAP_UDEV_DIR/70-persistent-net.rules"
  export SYSTEMD_LINK_DIR="$REMAP_UDEV_DIR/systemd-network"
  . "${SCRIPT_DIR}/network_config_util.sh"
) >/dev/null 2>&1 || true
if ! grep -qi 'ATTR{address}=="00:50:56:b4:de:42"' "$REMAP_UDEV_DIR/70-persistent-net.rules" \
    && grep -q 'ATTR{address}=="26:93:a9:0e:1e:42"' "$REMAP_UDEV_DIR/70-persistent-net.rules" \
    && grep -q 'NAME="eth1"' "$REMAP_UDEV_DIR/70-persistent-net.rules"; then
    PASS "remap-only replaced old-MAC udev rule for same NAME"
else
    echo "--- udev ---"; cat "$REMAP_UDEV_DIR/70-persistent-net.rules"
    FAIL "remap-only left old-MAC udev rule or dropped new NAME"
fi
rm -rf "$REMAP_UDEV_DIR"

header "Remap-only: rewrite netplan macaddress without macToIP"
REMAP_NETPLAN_DIR=$(mktemp -d --suffix="-remap-netplan-test")
mkdir -p "$REMAP_NETPLAN_DIR/root/etc/netplan" "$REMAP_NETPLAN_DIR/systemd-network"
echo "00:50:56:b4:de:42=26:93:a9:0e:1e:42" > "$REMAP_NETPLAN_DIR/macRemap"
cat > "$REMAP_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml" <<'EOF'
network:
  version: 2
  ethernets:
    ens3:
      match:
        macaddress: "00:50:56:b4:de:42"
      set-name: ens3
      dhcp4: true
EOF
(
  export V2V_MAP_FILE="$REMAP_NETPLAN_DIR/no-macToIP"
  export V2V_MAC_REMAP_FILE="$REMAP_NETPLAN_DIR/macRemap"
  export V2V_POD_NETWORK_IPV6_MACS_FILE="$REMAP_NETPLAN_DIR/no-pod-macs"
  export NETWORK_SCRIPTS_DIR="$REMAP_NETPLAN_DIR/ns-absent"
  export NETWORK_SCRIPTS_DIR_SUSE="$REMAP_NETPLAN_DIR/ns-suse-absent"
  export NETWORK_CONNECTIONS_DIR="$REMAP_NETPLAN_DIR/nm-absent"
  export NETPLAN_DIR="$REMAP_NETPLAN_DIR/root"
  export UDEV_RULES_FILE="$REMAP_NETPLAN_DIR/70-persistent-net.rules"
  export SYSTEMD_LINK_DIR="$REMAP_NETPLAN_DIR/systemd-network"
  . "${SCRIPT_DIR}/network_config_util.sh"
) >/dev/null 2>&1 || true
if grep -qi 'macaddress:.*"26:93:a9:0e:1e:42"' "$REMAP_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml" \
    && grep -q 'ATTR{address}=="26:93:a9:0e:1e:42"' "$REMAP_NETPLAN_DIR/70-persistent-net.rules" \
    && grep -q 'NAME="ens3"' "$REMAP_NETPLAN_DIR/70-persistent-net.rules"; then
    PASS "remap-only rewrote netplan macaddress and udev without macToIP"
else
    echo "--- netplan ---"; cat "$REMAP_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml"
    echo "--- udev ---"; cat "$REMAP_NETPLAN_DIR/70-persistent-net.rules" 2>/dev/null || echo "(missing)"
    FAIL "remap-only did not rewrite netplan MAC"
fi
rm -rf "$REMAP_NETPLAN_DIR"

header "Static IPs + remap: rewrite netplan macaddress in main()"
STATIC_NETPLAN_DIR=$(mktemp -d --suffix="-static-netplan-remap")
mkdir -p "$STATIC_NETPLAN_DIR/root/etc/netplan" "$STATIC_NETPLAN_DIR/bin"
echo "00:50:56:b4:de:42:ip:192.168.1.50" > "$STATIC_NETPLAN_DIR/macToIP"
echo "00:50:56:b4:de:42=26:93:a9:0e:1e:42" > "$STATIC_NETPLAN_DIR/macRemap"
cat > "$STATIC_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml" <<'EOF'
network:
  version: 2
  ethernets:
    ens3:
      match:
        macaddress: "00:50:56:b4:de:42"
      set-name: ens3
      addresses:
        - 192.168.1.50/24
EOF
chmod 600 "$STATIC_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml"
# Stub netplan get so udev_from_netplan can resolve IP -> iface without real netplan.
cat > "$STATIC_NETPLAN_DIR/bin/netplan" <<'EOF'
#!/bin/bash
case "$*" in
  *"ethernets.ens3.addresses"*) echo "- 192.168.1.50/24" ;;
  *ethernets*) echo "ens3:" ;;
  *) exit 0 ;;
esac
EOF
chmod +x "$STATIC_NETPLAN_DIR/bin/netplan"
(
  export PATH="$STATIC_NETPLAN_DIR/bin:$PATH"
  export IN_TESTING=true
  export V2V_MAP_FILE="$STATIC_NETPLAN_DIR/macToIP"
  export V2V_MAC_REMAP_FILE="$STATIC_NETPLAN_DIR/macRemap"
  export V2V_POD_NETWORK_IPV6_MACS_FILE="$STATIC_NETPLAN_DIR/no-pod-macs"
  export NETWORK_SCRIPTS_DIR="$STATIC_NETPLAN_DIR/ns-absent"
  export NETWORK_SCRIPTS_DIR_SUSE="$STATIC_NETPLAN_DIR/ns-suse-absent"
  export NETWORK_CONNECTIONS_DIR="$STATIC_NETPLAN_DIR/nm-absent"
  export NETPLAN_DIR="$STATIC_NETPLAN_DIR/root"
  export UDEV_RULES_FILE="$STATIC_NETPLAN_DIR/70-persistent-net.rules"
  export SYSTEMD_LINK_DIR="$STATIC_NETPLAN_DIR/systemd-network"
  . "${SCRIPT_DIR}/network_config_util.sh"
) >/dev/null 2>&1 || true
if grep -qi 'macaddress:.*"26:93:a9:0e:1e:42"' "$STATIC_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml" \
    && grep -q 'ATTR{address}=="26:93:a9:0e:1e:42"' "$STATIC_NETPLAN_DIR/70-persistent-net.rules" \
    && grep -q 'NAME="ens3"' "$STATIC_NETPLAN_DIR/70-persistent-net.rules"; then
    PASS "static+remap rewrote netplan macaddress and udev in main()"
else
    echo "--- netplan ---"; cat "$STATIC_NETPLAN_DIR/root/etc/netplan/50-cloud-init.yaml"
    echo "--- udev ---"; cat "$STATIC_NETPLAN_DIR/70-persistent-net.rules" 2>/dev/null || echo "(missing)"
    FAIL "static+remap did not rewrite netplan MAC in main()"
fi
rm -rf "$STATIC_NETPLAN_DIR"

header "Static IPs + remap: purge old-MAC udev so NAME can move"
STATIC_UDEV_DIR=$(mktemp -d --suffix="-static-udev-remap")
mkdir -p "$STATIC_UDEV_DIR/network-scripts"
echo "00:50:56:b4:de:42:ip:192.168.1.10" > "$STATIC_UDEV_DIR/macToIP"
echo "00:50:56:b4:de:42=26:93:a9:0e:1e:42" > "$STATIC_UDEV_DIR/macRemap"
cat > "$STATIC_UDEV_DIR/network-scripts/ifcfg-eth1" <<'EOF'
TYPE=Ethernet
BOOTPROTO=none
ONBOOT=yes
DEVICE=eth1
HWADDR=00:50:56:b4:de:42
IPADDR=192.168.1.10
EOF
printf 'SUBSYSTEM=="net",ACTION=="add",ATTR{address}=="00:50:56:b4:de:42",NAME="eth1"\n' \
  > "$STATIC_UDEV_DIR/70-persistent-net.rules"
(
  export V2V_MAP_FILE="$STATIC_UDEV_DIR/macToIP"
  export V2V_MAC_REMAP_FILE="$STATIC_UDEV_DIR/macRemap"
  export V2V_POD_NETWORK_IPV6_MACS_FILE="$STATIC_UDEV_DIR/no-pod-macs"
  export NETWORK_SCRIPTS_DIR="$STATIC_UDEV_DIR/network-scripts"
  export NETWORK_SCRIPTS_DIR_SUSE="$STATIC_UDEV_DIR/ns-suse-absent"
  export NETWORK_CONNECTIONS_DIR="$STATIC_UDEV_DIR/nm-absent"
  export UDEV_RULES_FILE="$STATIC_UDEV_DIR/70-persistent-net.rules"
  export SYSTEMD_LINK_DIR="$STATIC_UDEV_DIR/systemd-network"
  . "${SCRIPT_DIR}/network_config_util.sh"
) >/dev/null 2>&1 || true
if ! grep -qi 'ATTR{address}=="00:50:56:b4:de:42"' "$STATIC_UDEV_DIR/70-persistent-net.rules" \
    && grep -q 'ATTR{address}=="26:93:a9:0e:1e:42"' "$STATIC_UDEV_DIR/70-persistent-net.rules" \
    && grep -q 'NAME="eth1"' "$STATIC_UDEV_DIR/70-persistent-net.rules" \
    && grep -qi '^HWADDR=26:93:a9:0e:1e:42' "$STATIC_UDEV_DIR/network-scripts/ifcfg-eth1"; then
    PASS "static+remap purged old-MAC udev and kept remapped NAME"
else
    echo "--- udev ---"; cat "$STATIC_UDEV_DIR/70-persistent-net.rules"
    echo "--- ifcfg ---"; cat "$STATIC_UDEV_DIR/network-scripts/ifcfg-eth1"
    FAIL "static+remap left old-MAC udev or dropped new NAME"
fi
rm -rf "$STATIC_UDEV_DIR"

PASS "All Pod and pass/fail tests behaved as expected."

# Test systems using systemd (expected to fail — pre-existing)
# --------------------------
DISABLE_NETPLAN_GET=true expected_to_fail_dirs ${SCRIPT_DIR}/systemd*-test.d;

# Test systems using network interfaces
# --------------------------
expected_to_pass_dirs ${SCRIPT_DIR}/network-interfaces*-test.d;

# Test systems using dhcp
# --------------------------
expected_to_pass_dirs ${SCRIPT_DIR}/dhcp*-test.d;

PASS "All tests behaved as expected."
