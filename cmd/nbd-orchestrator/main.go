// Command nbd-orchestrator serves guest disks over read-only NBD and announces
// their ports and identities over mutual TLS.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
	"github.com/kubev2v/forklift/pkg/nbd/blockdev"
	"github.com/kubev2v/forklift/pkg/nbd/credentials"
)

type config struct {
	certsDir  string
	listen    string
	basePort  int
	publishIP string
	tls       bool
}

func main() {
	var cfg config
	ip := flag.String("check-config", "", "verify the installed serving configuration for this guest IP")
	ca := flag.String("ca-sha256", "", "expected CA file digest for -check-config")
	pid := flag.Uint("active-pid", 0, "systemd MainPID for -check-config")
	count := flag.Int("check-disks", -1, "check for at least this many identified guest disks and exit (75 if not yet enumerated)")
	flag.StringVar(&cfg.certsDir, "certs-dir", "/etc/pki/nbd", "directory with the CA certificate, server certificate and key")
	flag.StringVar(&cfg.listen, "listen", ":8443", "address for the HTTPS announce server")
	flag.IntVar(&cfg.basePort, "base-port", 10809, "first port to allocate for exports")
	flag.StringVar(&cfg.publishIP, "publish-ip", "0.0.0.0", "host IP to bind NBD ports to")
	flag.BoolVar(&cfg.tls, "tls", false, "require mutual TLS on NBD exports")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *ip != "" {
		dir, err := credentials.Installed(cfg.certsDir, *ca, *ip, cfg.tls)
		if err != nil {
			log.Warn("invalid service configuration", "err", err)
			os.Exit(credentials.Invalid)
		}
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", *pid))
		want := fmt.Sprintf("/usr/local/bin/nbd-orchestrator\x00-certs-dir=%s\x00-tls=%t\x00", dir, cfg.tls)
		if err != nil || !bytes.Equal(cmdline, []byte(want)) {
			os.Exit(credentials.Inactive)
		}
		return
	}
	if *count >= 0 {
		devices, err := blockdev.Discover(ctx)
		if err != nil {
			log.Error("disk discovery failed", "err", err)
			os.Exit(1)
		}
		identified := 0
		for _, d := range devices {
			if d.WWID != d.Path {
				identified++
			}
		}
		if identified < *count {
			os.Exit(75)
		}
		return
	}
	if err := run(ctx, log, cfg, blockdev.Discover); err != nil {
		log.Error("orchestrator stopped", "err", err)
		os.Exit(1)
	}
}

type discovery func(context.Context, ...string) ([]blockdev.Device, error)

func run(ctx context.Context, log *slog.Logger, cfg config, discover discovery) error {
	srv, err := announce.New(cfg.listen, cfg.certsDir)
	if err != nil {
		return err
	}
	devices, err := discover(ctx)
	if err != nil {
		return err
	}
	if cfg.basePort < 1 || cfg.basePort > 65535 || len(devices) > 65536-cfg.basePort {
		return liberr.New("invalid NBD port range")
	}
	log.Info("discovered devices", "count", len(devices), "tls", cfg.tls)
	ctx, cancel := context.WithCancel(ctx)
	var children sync.WaitGroup
	defer func() {
		cancel()
		children.Wait()
	}()
	for i, d := range devices {
		e := announce.Export{WWID: d.WWID, Device: d.Path, Size: d.Size, Port: cfg.basePort + i}
		children.Go(func() {
			log := log.With("wwid", e.WWID, "device", e.Device, "port", e.Port)
			cfg.supervise(ctx, srv, log, e, d.Node, discover)
		})
	}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
	case err := <-stopped:
		return err
	}
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	err = srv.Shutdown(shutdown)
	<-stopped
	return err
}
