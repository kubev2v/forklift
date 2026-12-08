package copyappliance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const warmSerial = "warm-source"
const warmIP = "192.0.2.1"

type warmGuest struct {
	t   testing.TB
	ctx context.Context
	key string
	dir string
	cmd *exec.Cmd
}

func newWarmGuest(t testing.TB, ctx context.Context, image, key string, markers []string) *warmGuest {
	t.Helper()
	g := &warmGuest{t: t, ctx: ctx, key: key, dir: t.TempDir()}
	g.run("ip", "addr", "add", warmIP+"/32", "dev", "lo")
	t.Cleanup(func() {
		_ = exec.Command("ip", "addr", "del", warmIP+"/32", "dev", "lo").Run()
		if g.cmd != nil && g.cmd.Process != nil {
			_ = g.cmd.Process.Kill()
			_ = g.cmd.Wait()
		}
	})
	g.run("qemu-img", "create", "-f", "qcow2", "-F", "qcow2", "-b", image, filepath.Join(g.dir, "root.qcow2"))
	for i, marker := range markers {
		raw := filepath.Join(g.dir, "source.raw")
		if err := os.WriteFile(raw, []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(raw, 1<<20); err != nil {
			t.Fatal(err)
		}
		g.run("qemu-img", "convert", "-f", "raw", "-O", "vmdk", raw, filepath.Join(g.dir, fmt.Sprintf("disk%d.vmdk", i)))
	}
	return g
}

func (g *warmGuest) run(name string, args ...string) string {
	g.t.Helper()
	out, err := exec.CommandContext(g.ctx, name, args...).CombinedOutput()
	if err != nil {
		g.t.Fatalf("%s: %v: %s", name, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *warmGuest) boot(i int) {
	g.t.Helper()
	g.cmd = exec.CommandContext(g.ctx, "qemu-system-x86_64", "-accel", "kvm", "-cpu", "host", "-m", "2048", "-smp", "2",
		"-nodefaults", "-display", "none", "-drive", "if=none,id=root,format=qcow2,file=root.qcow2",
		"-device", "virtio-blk-pci,drive=root,bootindex=1",
		"-drive", fmt.Sprintf("if=none,id=source,format=vmdk,file=disk%d.vmdk", i),
		"-device", "virtio-blk-pci,drive=source,serial="+warmSerial,
		"-device", "virtio-net-pci,netdev=n", "-netdev", "user,id=n,hostfwd=tcp:"+warmIP+":22-:22,hostfwd=tcp:"+warmIP+":8443-:8443,hostfwd=tcp:"+warmIP+":10809-:10809")
	g.cmd.Dir = g.dir
	g.cmd.Stderr = os.Stderr
	if err := g.cmd.Start(); err != nil {
		g.t.Fatal(err)
	}
}

func (g *warmGuest) ssh(command string) string {
	g.t.Helper()
	return g.run("ssh", "-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR", "-i", g.key, "root@"+warmIP, command)
}

func (g *warmGuest) shutdown() {
	g.t.Helper()
	g.ssh("systemd-run --on-active=1s systemctl poweroff")
	if err := g.cmd.Wait(); err != nil {
		g.t.Fatal(err)
	}
	g.cmd = nil
}
