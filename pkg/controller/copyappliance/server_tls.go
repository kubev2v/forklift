package copyappliance

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"time"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
)

// mintServerTLS issues a serving keypair for the announce hostname and the NBD URI host.
func mintServerTLS(caPEM, keyPEM []byte, ip net.IP) (cert, private []byte, err error) {
	certBlock, _ := pem.Decode(caPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		err = liberr.New("appliance secret missing CA material for server cert mint")
		return
	}
	ca, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	caKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		err = liberr.New(announce.CAKey + " is not an ECDSA private key")
		return
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return
	}
	now := time.Now()
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: announce.ServerName},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{announce.ServerName},
		IPAddresses:           []net.IP{ip},
	}, ca, &key.PublicKey, caKey)
	if err != nil {
		err = liberr.Wrap(err, "sign server certificate")
		return
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return
	}
	cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	private = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return
}
