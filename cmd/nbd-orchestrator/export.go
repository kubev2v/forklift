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

func (c *config) serve(ctx context.Context, srv *announce.Server, log *slog.Logger, e announce.Export, node os.FileInfo) error {
	disk, err := os.Open(e.Device)
	if err != nil {
		return liberr.Wrap(err)
	}
	defer func() { _ = disk.Close() }()
	opened, err := disk.Stat()
	if err != nil {
		return liberr.Wrap(err)
	}
	if !os.SameFile(node, opened) {
		return liberr.New("disk no longer matches the device found at startup")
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
