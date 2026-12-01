package main

import (
	"bufio"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
)

const retryDelay = 2 * time.Second

func (c *config) supervise(ctx context.Context, srv *announce.Server, log *slog.Logger, e announce.Export, node os.FileInfo, discover discovery) {
	err := c.serve(ctx, srv, log, e, node, discover)
	for ctx.Err() == nil {
		log.Error("export stopped", "err", err)
		if e.WWID == "" || e.WWID == e.Device {
			log.Warn("cannot retry without a stable disk identifier")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryDelay):
		}
		err = c.serve(ctx, srv, log, e, node, discover)
	}
}

func (c *config) serve(ctx context.Context, srv *announce.Server, log *slog.Logger, e announce.Export, node os.FileInfo, recheck discovery) error {
	disk, err := os.Open(e.Device)
	if err != nil {
		return liberr.Wrap(err)
	}
	defer func() { _ = disk.Close() }()
	if err := verifyDisk(ctx, e, node, disk, recheck); err != nil {
		return err
	}
	// nbdkit writes its PID after binding the listener. A private pipe makes
	// this notification specific to this start, even on an occupied port.
	ready, notify, err := os.Pipe()
	if err != nil {
		return liberr.Wrap(err)
	}
	defer func() { _ = ready.Close() }()
	args := []string{"--foreground", "--readonly", "--ipaddr", c.publishIP,
		"--port", strconv.Itoa(e.Port), "--pidfile", "/proc/self/fd/4"}
	if c.tls {
		args = append(args, "--tls=require", "--tls-verify-peer", "--tls-certificates="+c.certsDir)
	} else {
		args = append(args, "--tls=off")
	}
	// Serve the open device even if the guest later reassigns its name.
	cmd := exec.CommandContext(ctx, "nbdkit", append(args, "file", "fd=3")...)
	cmd.ExtraFiles = []*os.File{disk, notify}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Start()
	_ = notify.Close()
	if err != nil {
		return liberr.Wrap(err)
	}
	err = waitReady(ready, cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	srv.SetReady(e, true)
	log.Info("export ready")
	defer srv.SetReady(e, false)
	return liberr.Wrap(cmd.Wait())
}

func verifyDisk(ctx context.Context, e announce.Export, node os.FileInfo, disk *os.File, discover discovery) error {
	devices, err := discover(ctx, e.Device)
	if err != nil {
		return err
	}
	for _, d := range devices {
		if d.Path != e.Device || d.WWID != e.WWID || d.Size != e.Size {
			continue
		}
		// A hotplug during rediscovery can replace the device node after
		// we opened it. Export only the descriptor that was verified.
		opened, err := disk.Stat()
		if err != nil {
			return liberr.Wrap(err)
		}
		current, err := os.Stat(e.Device)
		if err != nil {
			return liberr.Wrap(err)
		}
		if os.SameFile(node, opened) && os.SameFile(opened, current) && os.SameFile(d.Node, opened) {
			return nil
		}
		break
	}
	return liberr.New("disk no longer matches the eligible device found at startup")
}

func waitReady(ready *os.File, pid int) (err error) {
	err = ready.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		err = liberr.Wrap(err, "waiting for nbdkit readiness")
		return
	}
	if line != strconv.Itoa(pid)+"\n" {
		err = liberr.New("unexpected nbdkit readiness PID")
	}
	return
}
