package util

import (
	"bytes"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	liburl "net/url"
	"strconv"
	"strings"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
)

func dialTLSWithTimeout(host string, cfg *tls.Config, timeout time.Duration) (*tls.Conn, error) {
	conn, err := net.DialTimeout("tcp", host, timeout)
	if err != nil {
		return nil, err
	}

	tlsConn := tls.Client(conn, cfg)

	// Set handshake timeout
	err = tlsConn.Handshake()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	return tlsConn, nil
}

func extractServerName(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		// If SplitHostPort fails (likely no port is present), assume the entire address is the host.
		return address
	}
	return host
}

// GetTlsCertificate fetches the endpoint's certificate WITHOUT verifying it.
// The caller is expected to authenticate it afterwards — by fingerprint
// (thumbprint pinning) or with VerifyTlsCertificate. Used by the
// /tls-certificate service and by the provider connect flows.
// A nil profile falls back to FORKLIFT_TLS_PROFILE (Intermediate floor).
func GetTlsCertificate(url *liburl.URL, secret *core.Secret, profile *clusterprofile.Profile) (crt *x509.Certificate, err error) {
	cfg, err := tlsConfig(secret, profile)
	if err != nil {
		return
	}
	host := ""
	if url.Host == "" {
		//There are cases where the URL is provided without a host, e.g. "https://path/to/resource"
		url.Host = url.Path
	}
	host = url.Host

	if host == "" {
		err = liberr.New("URL host or path is empty")
		return
	}
	if url.Port() == "" {
		host += ":443"
	}

	//cfg.ServerName ensures the TLS handshake checks the correct hostname is in the server’s certificate
	cfg.ServerName = extractServerName(host)
	// Deliberately unverified: the whole point is to fetch the certificate
	// before trusting it. Callers authenticate it afterwards (fingerprint
	// pinning or VerifyTlsCertificate).
	cfg.InsecureSkipVerify = true
	conn, err := dialTLSWithTimeout(host, cfg, time.Duration(settings.Settings.TlsConnectionTimeout)*time.Second)
	if err == nil && len(conn.ConnectionState().PeerCertificates) > 0 {
		crt = conn.ConnectionState().PeerCertificates[0]
	} else {
		err = liberr.Wrap(err, "url", url)
	}
	return
}

// tlsConfig builds the base client config from the profile (nil =>
// FORKLIFT_TLS_PROFILE, Intermediate floor) and the trust root from the
// secret (ca.crt/cacert) or the system pool. InsecureSkipVerify is set
// only when the secret explicitly opts in (insecureSkipVerify).
func tlsConfig(secret *core.Secret, profile *clusterprofile.Profile) (cfg *tls.Config, err error) {
	profile = clusterprofile.OrDefault(profile)
	pool := (*x509.CertPool)(nil)
	if InsecureProvider(secret) {
		cfg, err = tlsconfig.Client(profile, nil)
		if err == nil {
			cfg.InsecureSkipVerify = true
		}
		return
	}
	if cacert, ok := GetCACert(secret); ok {
		pool = x509.NewCertPool()
		if ok := pool.AppendCertsFromPEM(cacert); !ok {
			err = liberr.New("failed to parse the specified certificate")
			return
		}
	} else {
		if pool, err = x509.SystemCertPool(); err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	cfg, err = tlsconfig.Client(profile, pool)
	return
}

// NormalizeEndpointHost normalizes an endpoint to its host part: lowercase, without
// scheme, port, path, query or user info.
func NormalizeEndpointHost(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return ""
	}
	if u, err := liburl.Parse(s); err == nil && u.Host != "" {
		s = u.Host
	} else if strings.Contains(s, "://") {
		return ""
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	return strings.TrimSuffix(s, ".")
}

// VerifyTlsCertificate dials the endpoint with certificate verification
// enabled and returns an error when the endpoint certificate cannot be
// authenticated. The trust root is the secret's CA certificate (ca.crt or
// cacert) or the system pool; the server name is taken from the URL and
// verified by the handshake. The explicit insecureSkipVerify mode is not
// affected by this function.
// A nil profile falls back to FORKLIFT_TLS_PROFILE (Intermediate floor).
func VerifyTlsCertificate(url *liburl.URL, secret *core.Secret, profile *clusterprofile.Profile) error {
	cfg, err := tlsConfig(secret, profile)
	if err != nil {
		return liberr.Wrap(err)
	}
	host := url.Host
	if host == "" {
		host = url.Path
	}
	if host == "" {
		return liberr.New("URL host or path is empty")
	}
	cfg.ServerName = extractServerName(host)
	if _, _, err := net.SplitHostPort(host); err != nil {
		host += ":443"
	}
	conn, err := dialTLSWithTimeout(host, cfg, time.Duration(settings.Settings.TlsConnectionTimeout)*time.Second)
	if err != nil {
		return liberr.Wrap(err, "url", url)
	}
	return conn.Close()
}

func Fingerprint(cert *x509.Certificate) string {
	sum := sha1.Sum(cert.Raw)
	var buf bytes.Buffer
	for i, f := range sum {
		if i > 0 {
			fmt.Fprintf(&buf, ":")
		}
		fmt.Fprintf(&buf, "%02X", f)
	}
	return buf.String()
}

func InsecureProvider(secret *core.Secret) bool {
	insecure, found := secret.Data[api.Insecure]
	if !found {
		return false
	}

	insecureSkipVerify, err := strconv.ParseBool(string(insecure))
	if err != nil {
		return false
	}

	return insecureSkipVerify
}

// GetCACert retrieves the CA certificate from a secret.
// It first checks for the standard Kubernetes field "ca.crt",
// then falls back to the legacy "cacert" field for backward compatibility.
// Returns the certificate bytes and a boolean indicating if found.
func GetCACert(secret *core.Secret) ([]byte, bool) {
	// Try standard Kubernetes field first
	if cacrt, ok := secret.Data["ca.crt"]; ok && len(cacrt) > 0 {
		return cacrt, true
	}
	// The following field is deprecated and will be removed in Forklift v2.14.
	if cacert, ok := secret.Data["cacert"]; ok && len(cacert) > 0 {
		return cacert, true
	}
	return nil, false
}

func HasCACert(secret *core.Secret) bool {
	_, ok := GetCACert(secret)
	return ok
}

// SecretWithFallback returns a deep copy of secret where keys that are missing
// or empty are filled from fallback. A nil fallback returns a copy of secret
// unchanged. Existing non-empty values in secret always win, so explicitly
// configured values are never overridden.
func SecretWithFallback(secret, fallback *core.Secret, keys ...string) *core.Secret {
	merged := secret.DeepCopy()
	if merged.Data == nil {
		merged.Data = map[string][]byte{}
	}
	if fallback == nil {
		return merged
	}
	for _, key := range keys {
		if len(merged.Data[key]) > 0 {
			continue
		}
		if value, ok := fallback.Data[key]; ok && len(value) > 0 {
			merged.Data[key] = value
		}
	}
	return merged
}
