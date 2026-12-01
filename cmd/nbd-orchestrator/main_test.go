package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kubev2v/forklift/pkg/nbd/announce"
	"github.com/kubev2v/forklift/pkg/nbd/blockdev"
)

var _ = Describe("Native read-only exports", func() {
	It("refuses to load changed credentials under a published generation name", func() {
		t := GinkgoTB()
		f := newGuest(t)
		dir := filepath.Join(t.TempDir(), "certs-"+strings.Repeat("0", 64))
		Expect(os.Mkdir(dir, 0700)).To(Succeed())
		for _, file := range []string{announce.CACert, announce.ServerCert, announce.ServerKey} {
			Expect(os.Link(filepath.Join(f.cfg.certsDir, file), filepath.Join(dir, file))).To(Succeed())
		}
		f.cfg.certsDir = dir
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		Expect(run(ctx, slog.Default(), f.cfg, f.discover)).To(HaveOccurred())
	})

	It("serves each announced disk on its assigned port", func() {
		t := GinkgoTB()
		f := newGuest(t)
		f.start(t, f.discover)
		disks := f.await(t, 2)
		for i, content := range []string{"first disk", "second disk"} {
			d := disks[i]
			Expect(d).To(Equal(announce.Export{WWID: f.devices[i].WWID, Device: f.devices[i].Path, Port: f.cfg.basePort + i, Size: uint64(len(content))}))
			uri := fmt.Sprintf("nbd://127.0.0.1:%d", d.Port)
			out, err := exec.CommandContext(t.Context(), "nbdcopy", uri, "-").Output()
			Expect(err).NotTo(HaveOccurred())
			Expect(string(out)).To(Equal(content))
			_, err = exec.CommandContext(t.Context(), "nbdcopy", f.devices[0].Path, uri).CombinedOutput()
			Expect(err).To(HaveOccurred())
		}
	})

	It("requires trusted NBD clients when TLS is enabled", func() {
		t := GinkgoTB()
		f := newGuest(t)
		f.cfg.tls = true
		f.start(t, f.discover)
		d := f.await(t, 2)[0]
		addr := fmt.Sprintf("127.0.0.1:%d", d.Port)
		uri := "nbds://" + addr + "/?tls-certificates=" + f.cfg.certsDir
		out, err := exec.CommandContext(t.Context(), "nbdcopy", uri, "-").CombinedOutput()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(out)).To(Equal("first disk"))
		_, err = exec.CommandContext(t.Context(), "nbdcopy", f.devices[0].Path, uri).CombinedOutput()
		Expect(err).To(HaveOccurred())
		// Trust the server CA but omit the client certificate and key.
		dir := t.TempDir()
		Expect(os.Link(filepath.Join(f.cfg.certsDir, announce.CACert), filepath.Join(dir, announce.CACert))).To(Succeed())
		for _, uri := range []string{"nbd://" + addr, "nbds://" + addr + "/?tls-certificates=" + dir} {
			_, err = exec.CommandContext(t.Context(), "nbdcopy", uri, "-").CombinedOutput()
			Expect(err).To(HaveOccurred())
		}
	})

	It("announces an empty list without eligible disks", func() {
		t := GinkgoTB()
		f := newGuest(t)
		const script = `#!/bin/sh
echo '{"blockdevices":[{"name":"root","type":"disk","mountpoint":"/"}]}'
`
		Expect(os.WriteFile(filepath.Join(f.cfg.certsDir, "lsblk"), []byte(script), 0700)).To(Succeed())
		t.Setenv("PATH", f.cfg.certsDir+":"+os.Getenv("PATH"))
		f.start(t, blockdev.Discover)
		f.await(t, 0)
	})

	It("does not announce an occupied port as ready", func() {
		t := GinkgoTB()
		f := newGuest(t)
		busy, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", f.cfg.basePort))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = busy.Close() }()
		t.Setenv("STOP_PORT", strconv.Itoa(f.cfg.basePort))
		f.installWrapper(t)
		f.start(t, f.discover)
		f.pid(t, f.cfg.basePort)
		disks := f.await(t, 1)
		Expect(disks[0].Port).To(Equal(f.cfg.basePort + 1))
	})

	It("rechecks identity before restoring a failed export", func() {
		t := GinkgoTB()
		f := newGuest(t)
		f.installWrapper(t)
		var replaced atomic.Bool
		restore := make(chan struct{}, 1)
		path := f.devices[0].Path
		checked := make(chan struct{}, 1)
		discover := func(ctx context.Context, paths ...string) ([]blockdev.Device, error) {
			devices := slices.Clone(f.devices)
			if replaced.Load() {
				select {
				case <-restore:
					// The original path can return while discovery is running.
					replaced.Store(false)
					return devices, os.Rename(path+".original", path)
				default:
				}
				devices[0].WWID = "replacement-at-the-same-path"
				select {
				case checked <- struct{}{}:
				default:
				}
			}
			return devices, nil
		}
		f.start(t, discover)
		f.await(t, 2)
		Expect(os.Rename(path, path+".original")).To(Succeed())
		Expect(os.WriteFile(path, []byte("other disk"), 0600)).To(Succeed())
		replaced.Store(true)
		Expect(syscall.Kill(f.pid(t, f.cfg.basePort), syscall.SIGKILL)).To(Succeed())
		// Two rediscoveries give the supervisor a chance to act on the first result.
		for range 2 {
			select {
			case <-checked:
			case <-time.After(5 * time.Second):
				t.Fatal("disk identity was not rechecked")
			}
		}
		disks := f.await(t, 1)
		Expect(disks[0].WWID).To(Equal("wwn-1"))
		uri := fmt.Sprintf("nbd://127.0.0.1:%d", disks[0].Port)
		Expect(exec.CommandContext(t.Context(), "nbdcopy", uri, "-").Output()).To(Equal([]byte("second disk")))
		restore <- struct{}{}
		disks = f.await(t, 2)
		Expect(disks[0].Port).To(Equal(f.cfg.basePort))
		Expect(disks[0].WWID).To(Equal("wwn-0"))
		uri = fmt.Sprintf("nbd://127.0.0.1:%d", disks[0].Port)
		Expect(exec.CommandContext(t.Context(), "nbdcopy", uri, "-").Output()).To(Equal([]byte("first disk")))
	})

	It("rejects a disk replaced before the first open", func() {
		t := GinkgoTB()
		f := newGuest(t)
		var calls atomic.Int32
		f.start(t, func(ctx context.Context, paths ...string) ([]blockdev.Device, error) {
			devices := slices.Clone(f.devices)
			if calls.Add(1) == 1 {
				// Hotplug after the inventory was collected but before the first open.
				return devices, os.Rename(devices[1].Path, devices[0].Path)
			}
			devices[0].WWID = "replacement"
			return devices, nil
		})
		f.await(t, 0)
		Consistently(func() ([]announce.Export, error) {
			return f.client.Disks(t.Context(), f.cfg.listen)
		}, time.Second).Should(BeEmpty())
	})

	It("does not retry a path-only identity", func() {
		t := GinkgoTB()
		f := newGuest(t)
		f.installWrapper(t)
		f.devices[0].WWID = f.devices[0].Path
		f.start(t, f.discover)
		f.await(t, 2)
		Expect(syscall.Kill(f.pid(t, f.cfg.basePort), syscall.SIGKILL)).To(Succeed())
		f.await(t, 1)
		// A retry on the usual interval must not re-publish this device name.
		time.Sleep(2 * retryDelay)
		Expect(f.await(t, 1)[0].WWID).To(Equal("wwn-1"))
	})

	It("cancels retries and reaps children before restarting", func() {
		t := GinkgoTB()
		f := newGuest(t)
		f.installWrapper(t)
		var retry atomic.Bool
		checking := make(chan struct{})
		stop := f.start(t, func(ctx context.Context, paths ...string) ([]blockdev.Device, error) {
			if retry.Load() {
				close(checking)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return f.devices, nil
		})
		f.await(t, 2)
		first, second := f.pid(t, f.cfg.basePort), f.pid(t, f.cfg.basePort+1)
		retry.Store(true)
		Expect(syscall.Kill(first, syscall.SIGKILL)).To(Succeed())
		select {
		case <-checking:
		case <-time.After(5 * time.Second):
			t.Fatal("disk retry did not begin")
		}
		stop()
		for _, pid := range []int{first, second} {
			Expect(syscall.Kill(pid, 0)).To(MatchError(syscall.ESRCH))
		}
		f.start(t, f.discover)
		f.await(t, 2)
	})

})

type guest struct {
	cfg     config
	devices []blockdev.Device
	client  *announce.Client
}

func (f *guest) pid(t testing.TB, port int) int {
	t.Helper()
	path := filepath.Join(f.cfg.certsDir, fmt.Sprintf("%d.pid", port))
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return pid
			}
		}
	}
	t.Fatalf("no child PID for port %d", port)
	return 0
}

// The wrapper records each child PID for fault injection and can delay its exec.
func (f *guest) installWrapper(t testing.TB) {
	t.Helper()
	bin, err := exec.LookPath("nbdkit")
	Expect(err).NotTo(HaveOccurred())
	t.Setenv("NATIVE_NBDKIT", bin)
	t.Setenv("PID_DIR", f.cfg.certsDir)
	const script = `#!/bin/sh
prev=
for arg do
  if [ "$prev" = --port ]; then
    echo "$$" > "$PID_DIR/$arg.pid"
    if [ "$arg" = "$STOP_PORT" ]; then kill -STOP $$; fi
  fi
  prev=$arg
done
exec "$NATIVE_NBDKIT" "$@"
`
	Expect(os.WriteFile(filepath.Join(f.cfg.certsDir, "nbdkit"), []byte(script), 0700)).To(Succeed())
	t.Setenv("PATH", f.cfg.certsDir+":"+os.Getenv("PATH"))
}

func newGuest(t testing.TB) *guest {
	t.Helper()
	for _, tool := range []string{"nbdkit", "nbdcopy", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("native NBD integration test requires %s", tool)
		}
	}
	dir := t.TempDir()
	cert := filepath.Join(dir, announce.ServerCert)
	key := filepath.Join(dir, announce.ServerKey)
	out, err := exec.Command("openssl", "req", "-x509", "-nodes", "-days", "1", "-newkey", "rsa:2048",
		"-subj", "/CN=nbd-server", "-addext", "subjectAltName=DNS:nbd-server,IP:127.0.0.1",
		"-keyout", key, "-out", cert).CombinedOutput()
	if err != nil {
		t.Fatalf("generate certificate: %s: %v", out, err)
	}
	for name, src := range map[string]string{announce.CACert: cert, announce.ClientCert: cert, announce.ClientKey: key} {
		Expect(os.Link(src, filepath.Join(dir, name))).To(Succeed())
	}
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return b
	}
	client, err := announce.NewClient(read(cert), read(cert), read(key))
	Expect(err).NotTo(HaveOccurred())
	f := &guest{client: client, cfg: config{certsDir: dir, publishIP: "127.0.0.1"}}
	for i, text := range []string{"first disk", "second disk"} {
		path := filepath.Join(dir, strconv.Itoa(i))
		Expect(os.WriteFile(path, []byte(text), 0600)).To(Succeed())
		node, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		f.devices = append(f.devices, blockdev.Device{Node: node, WWID: fmt.Sprintf("wwn-%d", i), Path: path, Size: uint64(len(text))})
	}
	listen := func(port int) (net.Listener, error) { return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)) }
	ln, err := listen(0)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = ln.Close() }()
	f.cfg.listen = ln.Addr().String()
	for {
		first, err := listen(0)
		Expect(err).NotTo(HaveOccurred())
		f.cfg.basePort = first.Addr().(*net.TCPAddr).Port
		second, err := listen(f.cfg.basePort + 1)
		_ = first.Close()
		if err == nil {
			_ = second.Close()
			break
		}
	}
	return f
}

func (f *guest) discover(context.Context, ...string) ([]blockdev.Device, error) {
	return f.devices, nil
}

func (f *guest) start(t testing.TB, discover discovery) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.Default(), f.cfg, discover) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("orchestrator did not shut down")
		}
	})
	t.Cleanup(stop)
	return stop
}

func (f *guest) await(t testing.TB, count int) []announce.Export {
	t.Helper()
	var disks []announce.Export
	var err error
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		disks, err = f.client.Disks(t.Context(), f.cfg.listen)
		if err == nil && disks != nil && len(disks) == count {
			return disks
		}
	}
	t.Fatalf("want %d announced exports: got %+v, %v", count, disks, err)
	return nil
}
