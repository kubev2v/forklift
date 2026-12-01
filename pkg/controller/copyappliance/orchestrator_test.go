package copyappliance

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"

	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kubev2v/forklift/pkg/nbd/announce"
)

var _ = Describe("Orchestrator", func() {
	It("checks discovery and restarts the unit", func() {
		t := GinkgoTB()
		_, server, orch := orchestratorLogin(t)
		done, err := orch.Restart()
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
		want := []string{
			"/usr/local/bin/nbd-orchestrator -check-disks=2",
			"systemctl reset-failed " + orchestratorUnit + " && systemctl restart " + orchestratorUnit,
		}
		Expect(server.Ran()).To(Equal(want))
	})

	It("propagates a refused SSH session during activation and restart", func() {
		t := GinkgoTB()
		_, server, orch := orchestratorLogin(t)
		server.mutex.Lock()
		server.rejectSession = true
		server.mutex.Unlock()
		for _, run := range []func() (bool, error){orch.EnsureStarted, orch.Restart} {
			done, err := run()
			Expect(err).To(HaveOccurred())
			Expect(done).To(BeFalse())
		}
	})
})

// --- fixtures ---

// orchestratorLogin is the supervisor on an appliance that refuses the named
// commands.
func orchestratorLogin(t testing.TB, failing ...string) (*ApplianceContext, *sshServer, *Orchestrator) {
	t.Helper()
	private, public := testKeyPair(t)
	server := startSSHServer(t, public, failing...)
	ac := sshContext(t, private, server.addr)
	orch := &Orchestrator{context: ac, ssh: loginAt(t, private, server.addr)}
	t.Cleanup(func() { _ = orch.Close() })
	return ac, server, orch
}

// tlsMaterial is one CA and the two halves signed by it.
type tlsMaterial struct {
	// data is the TLS secret as the operator creates it.
	data map[string][]byte
	// server is the keypair the appliance's announce endpoint serves with, and
	// pool the CA to verify it against.
	server tls.Certificate
	pool   *x509.CertPool
}

var applianceTLS = sync.OnceValue(newTLSMaterial)

func newTLSMaterial() *tlsMaterial {
	caKey, caCert, caPEM := issue(nil, nil, "Test CA", true, "")
	_, _, serverCertPEM, serverKeyPEM := leaf(caCert, caKey, announce.ServerName, x509.ExtKeyUsageServerAuth)
	_, _, clientCertPEM, clientKeyPEM := leaf(caCert, caKey, "client", x509.ExtKeyUsageClientAuth)

	server, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		panic(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	caDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		panic(err)
	}
	return &tlsMaterial{
		data: map[string][]byte{
			announce.CACert:     caPEM,
			announce.CAKey:      pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: caDER}),
			announce.ServerCert: serverCertPEM,
			announce.ServerKey:  serverKeyPEM,
			announce.ClientCert: clientCertPEM,
			announce.ClientKey:  clientKeyPEM,
		},
		server: server,
		pool:   pool,
	}
}

func leaf(ca *x509.Certificate, caKey *ecdsa.PrivateKey, name string, eku x509.ExtKeyUsage) (*ecdsa.PrivateKey, *x509.Certificate, []byte, []byte) {
	key, cert, certPEM := issue(ca, caKey, name, false, "", eku)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return key, cert, certPEM, keyPEM
}

// issue signs a certificate, self-signing it when there is no parent. The name
// goes in both the subject and a DNS SAN, which is what a client verifies.
func issue(parent *x509.Certificate, parentKey *ecdsa.PrivateKey, name string, ca bool, _ string, eku ...x509.ExtKeyUsage) (*ecdsa.PrivateKey, *x509.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           eku,
		BasicConstraintsValid: true,
	}
	if ca {
		template.IsCA = true
		template.KeyUsage |= x509.KeyUsageCertSign
	} else {
		template.DNSNames = []string{name}
	}

	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent, parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
	if err != nil {
		panic(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	return key, cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
