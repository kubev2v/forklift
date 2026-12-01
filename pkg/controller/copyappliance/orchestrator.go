package copyappliance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strconv"

	"golang.org/x/crypto/ssh"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
	"github.com/kubev2v/forklift/pkg/nbd/credentials"
)

// Orchestrator controls the NBD service on the appliance over SSH.
type Orchestrator struct {
	context *ApplianceContext
	ssh     *SSHClient
}

// NewOrchestrator logs in. The caller owns the result and must Close it.
func NewOrchestrator(ctx context.Context, ac *ApplianceContext) (*Orchestrator, bool, error) {
	client, ready, err := ac.SSHClient(ctx)
	if err != nil || !ready {
		return nil, ready, err
	}
	return &Orchestrator{context: ac, ssh: client}, true, nil
}

// Close disconnects from the appliance.
func (r *Orchestrator) Close() error {
	return r.ssh.Close()
}

// EnsureStarted configures and starts the baked service. A lost SSH reply
// returns done=false so the next pass can check the guest again.
func (r *Orchestrator) EnsureStarted() (done bool, err error) {
	ready, err := r.disksEnumerated()
	if err != nil || !ready {
		return false, err
	}
	ip := net.ParseIP(r.ssh.Address)
	if ip == nil {
		return false, liberr.New("invalid guest IP", "address", r.ssh.Address)
	}
	files, err := r.context.tlsData(announce.CACert, announce.CAKey)
	if err != nil {
		return
	}
	check := fmt.Sprintf(`pid=$(systemctl show -p MainPID --value %s) || exit 1;
exec /usr/local/bin/nbd-orchestrator -active-pid="$pid" -check-config=%s -ca-sha256=%x -tls=%t`,
		orchestratorUnit, ip, sha256.Sum256(files[announce.CACert]), r.context.NbdSsl)
	err = r.ssh.RunCommand(check)
	switch exitStatus(err) {
	case credentials.Invalid:
		cert, key, err := mintServerTLS(files[announce.CACert], files[announce.CAKey], ip)
		if err != nil {
			return false, err
		}
		err = r.configure(files[announce.CACert], cert, key)
		if err != nil {
			return r.retryOnDisconnect(err)
		}
	case credentials.Inactive:
		// The previous pass published valid settings but the unit did not load them.
	default:
		return r.retryOnDisconnect(err)
	}
	err = r.ssh.RunCommand("systemctl restart " + orchestratorUnit)
	if err != nil {
		return r.retryOnDisconnect(err)
	}
	return r.retryOnDisconnect(r.ssh.RunCommand(check))
}

func (r *Orchestrator) configure(ca, cert, key []byte) (err error) {
	name := announce.Generation(ca, cert)
	dir := applianceCertsDir + "/" + name
	err = r.ssh.RunCommand("install -d -m 0700 " + applianceCertsDir + " " + dir)
	if err != nil {
		return
	}
	for file, data := range map[string][]byte{
		announce.CACert: ca, announce.ServerCert: cert, announce.ServerKey: key,
		"orchestrator.env": []byte(credentials.Environment(dir, r.context.NbdSsl)),
	} {
		err = r.ssh.RunWithStdin("install -m 0600 /dev/stdin "+dir+"/"+file, bytes.NewReader(data))
		if err != nil {
			return
		}
	}
	// Publish only a complete generation. Running children retain their original directory.
	err = r.ssh.RunCommand("cd " + applianceCertsDir + " && ln -sfnT " + name + " current.tmp && mv -Tf current.tmp current")
	return
}

func exitStatus(err error) int {
	var exited *ssh.ExitError
	if errors.As(err, &exited) {
		return exited.ExitStatus()
	}
	return -1
}

func (r *Orchestrator) retryOnDisconnect(err error) (bool, error) {
	if err != nil && r.ssh.disconnected(err) {
		r.context.Log.Info("Lost the connection while activating the appliance.", "address", r.ssh.Address, "error", err.Error())
		return false, nil
	}
	return err == nil, err
}

// disksEnumerated waits for guest discovery after vCenter has attached the source disks.
func (r *Orchestrator) disksEnumerated() (ready bool, err error) {
	count := len(r.context.Appliance.Spec.AttachDisks)
	if count == 0 {
		return true, nil
	}
	err = r.ssh.RunCommand("/usr/local/bin/nbd-orchestrator -check-disks=" + strconv.Itoa(count))
	if exitStatus(err) == 75 {
		return false, nil
	}
	return r.retryOnDisconnect(err)
}

// Restart reloads the supervisor once the guest has enumerated the attached disks.
func (r *Orchestrator) Restart() (done bool, err error) {
	done, err = r.disksEnumerated()
	if err != nil || !done {
		return
	}
	err = r.ssh.RunCommand("systemctl reset-failed " + orchestratorUnit + " && systemctl restart " + orchestratorUnit)
	done, err = r.retryOnDisconnect(err)
	return
}
