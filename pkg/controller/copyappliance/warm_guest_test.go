package copyappliance

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const warmSerial = "warm-source"

// The launcher runs nbdkit through its bundled ELF loader, so comm can be the loader's name.
const exporterPIDs = `pgrep -f '(^|[ /])nbdkit '`

type warmGuest struct {
	t   testing.TB
	ctx context.Context
	key string
	in  *json.Encoder
	out *json.Decoder
}

func bootWarmGuest(t testing.TB, ctx context.Context, image, key string, markers []string) *warmGuest {
	t.Helper()
	args := []string{"-accel", "kvm", "-cpu", "host", "-m", "2048", "-smp", "2",
		"-nodefaults", "-display", "none", "-qmp", "stdio",
		"-drive", "if=none,id=root,format=qcow2,snapshot=on,file=" + strings.ReplaceAll(image, ",", ",,"),
		"-device", "virtio-blk-pci,drive=root,bootindex=1",
		"-device", "virtio-net-pci,netdev=n",
		"-netdev", "user,id=n,hostfwd=tcp:127.0.0.1:22-:22,hostfwd=tcp:127.0.0.1:8443-:8443,hostfwd=tcp:127.0.0.1:10809-:10809"}
	dir := t.TempDir()
	for i, marker := range markers {
		disk := fmt.Sprintf("disk%d", i)
		raw := filepath.Join(dir, disk+".raw")
		if err := os.WriteFile(raw, []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(raw, 1<<20); err != nil {
			t.Fatal(err)
		}
		vmdk := filepath.Join(dir, disk+".vmdk")
		if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "raw", "-O", "vmdk", raw, vmdk).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img convert: %v: %s", err, out)
		}
		args = append(args, "-drive", "if=none,id="+disk+",format=vmdk,file="+strings.ReplaceAll(vmdk, ",", ",,"))
	}
	args = append(args, "-device", "virtio-blk-pci,id=source,drive=disk0,serial="+warmSerial)
	cmd := exec.CommandContext(ctx, "qemu-system-x86_64", args...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	g := &warmGuest{t: t, ctx: ctx, key: key, in: json.NewEncoder(in), out: json.NewDecoder(out)}
	var greeting map[string]any
	if err = g.out.Decode(&greeting); err != nil || greeting["QMP"] == nil {
		t.Fatalf("QEMU startup: greeting=%v, err=%v", greeting, err)
	}
	g.monitor("qmp_capabilities", nil)
	return g
}

func (g *warmGuest) monitor(command string, args map[string]string) {
	g.t.Helper()
	request := map[string]any{"execute": command}
	if args != nil {
		request["arguments"] = args
	}
	if err := g.in.Encode(request); err != nil {
		g.t.Fatal(err)
	}
	completed := false
	deleted := command != "device_del"
	for !completed || !deleted {
		var reply map[string]any
		if err := g.out.Decode(&reply); err != nil {
			g.t.Fatalf("QMP %s: %v", command, err)
		}
		if reply["event"] != nil {
			if reply["event"] == "DEVICE_DELETED" {
				data, _ := reply["data"].(map[string]any)
				if data["device"] == args["id"] {
					deleted = true
				}
			}
			continue
		}
		if reply["return"] == nil {
			g.t.Fatalf("QMP %s: %v", command, reply)
		}
		completed = true
	}
}

func (g *warmGuest) ssh(command string) string {
	g.t.Helper()
	out, err := exec.CommandContext(g.ctx, "ssh", "-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR", "-i", g.key, "root@127.0.0.1", command).CombinedOutput()
	if err != nil {
		g.t.Fatalf("guest %q: %v: %s", command, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *warmGuest) attach(i int) {
	g.t.Helper()
	g.monitor("device_add", map[string]string{"driver": "virtio-blk-pci", "id": "source", "drive": fmt.Sprintf("disk%d", i), "serial": warmSerial})
}

func (g *warmGuest) detach() {
	g.t.Helper()
	g.monitor("device_del", map[string]string{"id": "source"})
}
