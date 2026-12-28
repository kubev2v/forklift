package copyappliance

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kubev2v/forklift/pkg/nbd/announce"
	"github.com/kubev2v/forklift/pkg/nbd/credentials"
)

type checkStatus int

func (s checkStatus) Error() string { return fmt.Sprintf("check exited %d", s) }
func (s checkStatus) ExitCode() int { return int(s) }

var _ = Describe("Service activation over SSH", func() {
	It("repairs incomplete configuration and preserves a valid invocation after a lost reply", func() {
		if runtime.GOOS != "linux" {
			Skip("emulated appliance commands use GNU userland (install /dev/stdin, ln/mv -T); runs on Linux")
		}
		t := GinkgoTB()
		private, public := testKeyPair(t)
		server := startSSHServer(t, public)
		ac := sshContext(t, private, server.addr)
		ac.Appliance.Spec.AttachDisks = nil
		ac.NbdSsl = true
		ac.TLSProfile = "intermediate"
		guest := filepath.Join(t.TempDir(), "nbd")
		const start = "systemctl restart " + orchestratorUnit
		var active string
		var mu sync.Mutex
		server.exec = func(command string, stdin []byte) error {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case command == start:
				dir, err := filepath.EvalSymlinks(filepath.Join(guest, "current"))
				active = dir
				return err
			case strings.Contains(command, "-check-config="):
				args := strings.Fields(command)
				ip := strings.TrimPrefix(args[len(args)-4], "-check-config=")
				ca := strings.TrimPrefix(args[len(args)-3], "-ca-sha256=")
				encrypted, err := strconv.ParseBool(strings.TrimPrefix(args[len(args)-2], "-tls="))
				if err != nil {
					return err
				}
				tlsProfile := strings.TrimPrefix(args[len(args)-1], "-tls-profile=")
				dir, err := credentials.Installed(guest, ca, ip, encrypted, tlsProfile)
				if err != nil {
					return checkStatus(credentials.Invalid)
				}
				if active != dir {
					return checkStatus(credentials.Inactive)
				}
				return nil
			case strings.Contains(command, applianceCertsDir):
				cmd := exec.Command("sh", "-c", strings.ReplaceAll(command, applianceCertsDir, guest))
				cmd.Stdin = bytes.NewReader(bytes.ReplaceAll(stdin, []byte(applianceCertsDir), []byte(guest)))
				return cmd.Run()
			default:
				return fmt.Errorf("unexpected command: %s", command)
			}
		}
		activate := func() (bool, error) {
			orch := Orchestrator{context: ac, ssh: loginAt(t, private, server.addr)}
			defer func() { _ = orch.Close() }()
			return orch.EnsureStarted()
		}
		server.dropOn(start)
		done, err := activate()
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
		current := filepath.Join(guest, "current")
		read := func(name string) []byte {
			data, err := os.ReadFile(filepath.Join(current, name))
			Expect(err).NotTo(HaveOccurred())
			return data
		}
		cert := read(announce.ServerCert)
		pair, err := tls.X509KeyPair(cert, read(announce.ServerKey))
		Expect(err).NotTo(HaveOccurred())
		for _, host := range []string{"nbd-server", "127.0.0.1"} {
			_, err = pair.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: applianceTLS().pool})
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(read(announce.CACert)).To(Equal(ac.ApplianceSecret.Data[announce.CACert]))
		entries, err := os.ReadDir(current)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(4))
		for _, entry := range entries {
			info, err := entry.Info()
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))
		}
		// A restart on retry would lose its reply again.
		Expect(activate()).To(BeTrue())
		Expect(read(announce.ServerCert)).To(Equal(cert))
		server.mutex.Lock()
		delete(server.dropping, start)
		server.mutex.Unlock()
		for _, file := range []string{announce.ServerKey, announce.CACert, announce.ServerCert, "orchestrator.env"} {
			Expect(os.WriteFile(filepath.Join(current, file), nil, 0600)).To(Succeed())
			Expect(activate()).To(BeTrue(), "repair %s", file)
			Expect(read(file)).NotTo(BeEmpty())
		}
		ac.NbdSsl = false
		Expect(activate()).To(BeTrue())
		Expect(string(read("orchestrator.env"))).To(ContainSubstring("NBD_TLS=false\n"))
		// A cluster profile change to TLS 1.3-only re-triggers
		// (re)configuration and propagates as clamped "modern".
		ac.TLSProfile = "modern"
		Expect(activate()).To(BeTrue())
		Expect(string(read("orchestrator.env"))).To(ContainSubstring("FORKLIFT_TLS_PROFILE=modern\n"))
	})

	It("fails clearly against an appliance whose nbd-orchestrator predates -tls-profile", func() {
		t := GinkgoTB()
		private, public := testKeyPair(t)
		server := startSSHServer(t, public)
		ac := sshContext(t, private, server.addr)
		ac.Appliance.Spec.AttachDisks = nil
		ac.NbdSsl = true
		ac.TLSProfile = "modern"
		server.exec = func(command string, _ []byte) error {
			if strings.Contains(command, "-tls-profile=") {
				// The Go flag package exits 2 on an undefined flag.
				return checkStatus(2)
			}
			return fmt.Errorf("unexpected command: %s", command)
		}
		orch := Orchestrator{context: ac, ssh: loginAt(t, private, server.addr)}
		defer func() { _ = orch.Close() }()
		done, err := orch.EnsureStarted()
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(err.Error()).To(ContainSubstring("does not support -tls-profile"))
		// It must not try to reconfigure: an old binary cannot learn the flag.
		for _, command := range server.Ran() {
			Expect(command).NotTo(ContainSubstring(applianceCertsDir))
		}
	})
})
