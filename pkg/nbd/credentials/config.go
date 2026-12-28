// Package credentials identifies and validates the native NBD service configuration.
package credentials

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kubev2v/forklift/pkg/nbd/announce"
)

// Exit statuses returned by the guest configuration check.
const (
	Invalid  = 3
	Inactive = 4
)

// Environment returns the complete EnvironmentFile for this generation.
// tlsProfile is the clamped appliance-serveable profile (see
// clusterprofile.ApplianceValue); the appliance maps it with FromEnv.
func Environment(dir string, encrypted bool, tlsProfile string) string {
	return fmt.Sprintf("NBD_CERTS_DIR=%s\nNBD_TLS=%t\nFORKLIFT_TLS_PROFILE=%s\n", dir, encrypted, tlsProfile)
}

// Installed verifies the published settings and identities and returns the immutable certs directory.
func Installed(root, caHash, ip string, encrypted bool, tlsProfile string) (dir string, err error) {
	name, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil {
		return
	}
	if !strings.HasPrefix(name, "certs-") || filepath.Base(name) != name {
		return "", fmt.Errorf("invalid configuration directory")
	}
	dir = filepath.Join(root, name)
	for _, path := range []string{root, dir} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return "", fmt.Errorf("missing or non-private directory: %s", path)
		}
	}
	files := make(map[string][]byte)
	for _, file := range []string{announce.CACert, announce.ServerCert, announce.ServerKey, "orchestrator.env"} {
		path := filepath.Join(dir, file)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return "", fmt.Errorf("missing or non-private file: %s", path)
		}
		files[file], err = os.ReadFile(path)
		if err != nil {
			return "", err
		}
	}
	ca, cert := files[announce.CACert], files[announce.ServerCert]
	if fmt.Sprintf("%x", sha256.Sum256(ca)) != caHash || announce.Generation(ca, cert) != name ||
		!bytes.Equal(files["orchestrator.env"], []byte(Environment(dir, encrypted, tlsProfile))) {
		return "", fmt.Errorf("installed configuration differs from requested configuration")
	}
	pair, err := tls.X509KeyPair(cert, files[announce.ServerKey])
	if err != nil {
		return
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return "", fmt.Errorf("invalid CA certificate")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: ip})
	if err != nil {
		return
	}
	err = leaf.VerifyHostname(announce.ServerName)
	return
}
