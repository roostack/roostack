// Package labnet is the network between a lab's servers (SPEC.md §10.2):
// the controller's certificate authority, each server's certificate,
// join codes, and the mutual TLS every controller ↔ node request uses on
// top of WireGuard.
package labnet

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/fsutil"
)

// Validity periods. Servers renew their certificates when RenewBefore is
// left (renew.go); the CA isn't renewed yet.
const (
	caValidity   = 20 * 365 * 24 * time.Hour
	certValidity = 365 * 24 * time.Hour
	// RenewBefore is how long before expiry a certificate is renewed.
	RenewBefore = 120 * 24 * time.Hour
)

// CA is the controller's certificate authority. Its key never leaves the
// controller.
type CA struct {
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// CADir is where the controller keeps its CA.
func CADir(stateDir string) string { return filepath.Join(stateDir, "labca") }

// LoadOrCreateCA reads the CA in dir, creating it on first use.
func LoadOrCreateCA(dir, labName string) (*CA, error) {
	certFile, keyFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if _, err := os.Stat(certFile); err == nil {
		cert, err := readCert(certFile)
		if err != nil {
			return nil, err
		}
		key, err := readKey(keyFile)
		if err != nil {
			return nil, err
		}
		return &CA{Cert: cert, Key: key}, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	// No SerialNumber: x509.CreateCertificate makes a random one.
	tmpl := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "Roostack " + labName + " servers"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, _ := x509.ParseCertificate(der)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := writeKey(keyFile, key); err != nil {
		return nil, err
	}
	if err := writeFile(certFile, certPEM(der)); err != nil {
		return nil, err
	}
	return &CA{Cert: cert, Key: key}, nil
}

// Fingerprint identifies the CA in join codes (SHA-256 of its certificate).
func (ca *CA) Fingerprint() string { return Fingerprint(ca.Cert) }

// Fingerprint is a certificate's SHA-256, base64url.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Issue signs a server's certificate: its node ID as the name and its
// overlay address, usable as both TLS server and client.
func (ca *CA) Issue(csrDER []byte, nodeID string, addr netip.Addr) ([]byte, *x509.Certificate, error) {
	return ca.issue(csrDER, nodeID, addr, certValidity)
}

// IssueController signs the controller's own certificate: a server's,
// with the role and the epoch it runs the lab in (ControllerEpoch).
// own is its own address too, when it isn't ControllerAddr (a server that
// took the job over from another; zero for none).
func (ca *CA) IssueController(csrDER []byte, nodeID string, epoch int, own netip.Addr) ([]byte, *x509.Certificate, error) {
	return ca.issueRole(csrDER, nodeID, ControllerAddr, certValidity, epoch, own)
}

func (ca *CA) issue(csrDER []byte, nodeID string, addr netip.Addr, validity time.Duration) ([]byte, *x509.Certificate, error) {
	return ca.issueRole(csrDER, nodeID, addr, validity, -1, netip.Addr{})
}

// controllerURIPrefix starts the URI a controller's certificate carries:
// "roostack:controller:" and its epoch, the number that goes up each time
// the lab's controller changes (docs/CONTROLLER-HANDOVER-PLAN.md,
// decision 3). Servers follow the controller with the highest epoch.
const controllerURIPrefix = "roostack:controller:"

// ControllerEpoch is the epoch a certificate says its server runs the lab
// in; ok is false for a certificate that isn't a controller's. A
// controller's certificate from before epochs (no URI, issued to
// ControllerAddr) is epoch 0.
func ControllerEpoch(c *x509.Certificate) (epoch int, ok bool) {
	for _, u := range c.URIs {
		if rest, found := strings.CutPrefix(u.String(), controllerURIPrefix); found {
			n, err := strconv.Atoi(rest)
			if err != nil || n < 0 {
				return 0, false
			}
			return n, true
		}
	}
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok && a.Unmap() == ControllerAddr {
			return 0, true
		}
	}
	return 0, false
}

// issueRole signs a certificate; epoch ≥ 0 makes it a controller's.
func (ca *CA) issueRole(csrDER []byte, nodeID string, addr netip.Addr, validity time.Duration, epoch int, also netip.Addr) ([]byte, *x509.Certificate, error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, err
	}
	// No SerialNumber: x509.CreateCertificate makes a random one.
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: nodeID},
		DNSNames:    []string{nodeID},
		IPAddresses: []net.IP{addr.AsSlice()},
		NotBefore:   time.Now().Add(-time.Hour),
		NotAfter:    time.Now().Add(validity),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if also.IsValid() && also != addr {
		tmpl.IPAddresses = append(tmpl.IPAddresses, also.AsSlice())
	}
	if epoch >= 0 {
		u, err := url.Parse(controllerURIPrefix + strconv.Itoa(epoch))
		if err != nil {
			return nil, nil, err
		}
		tmpl.URIs = []*url.URL{u}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, csr.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return certPEM(der), cert, nil
}

// Serial is how the controller records a certificate.
func Serial(c *x509.Certificate) string { return c.SerialNumber.Text(16) }

// Identity is this server's key and certificate on the lab network, with
// the CA that signed it. Every server, the controller included, has one.
type Identity struct {
	Dir string
}

// IdentityDir is where a server keeps its network identity.
func IdentityDir(stateDir string) string { return filepath.Join(stateDir, "labnet") }

func (id Identity) keyFile() string  { return filepath.Join(id.Dir, "node.key") }
func (id Identity) certFile() string { return filepath.Join(id.Dir, "node.crt") }
func (id Identity) caFile() string   { return filepath.Join(id.Dir, "ca.crt") }

// CSR creates this server's key (if needed) and a signing request.
func (id Identity) CSR(nodeID string) ([]byte, error) {
	key, err := readKey(id.keyFile())
	if errors.Is(err, os.ErrNotExist) {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(id.Dir, 0o700); err != nil {
			return nil, err
		}
		err = writeKey(id.keyFile(), key)
	}
	if err != nil {
		return nil, err
	}
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: nodeID}}, key)
}

// Save stores the signed certificate and the CA.
func (id Identity) Save(certPEMBytes, caPEM []byte) error {
	if err := writeFile(id.certFile(), certPEMBytes); err != nil {
		return err
	}
	return writeFile(id.caFile(), caPEM)
}

// Cert is this server's current certificate.
func (id Identity) Cert() (*x509.Certificate, error) { return readCert(id.certFile()) }

// NeedsRenewal reports whether the certificate should be renewed: it
// expires within RenewBefore, or was issued for longer than certificates
// are now (before renewal existed).
func (id Identity) NeedsRenewal(now time.Time) (bool, error) {
	c, err := id.Cert()
	if err != nil {
		return false, err
	}
	return c.NotAfter.Sub(now) < RenewBefore || c.NotAfter.Sub(c.NotBefore) > certValidity+24*time.Hour, nil
}

// writeFile replaces a file in one step, so a reader never sees half of it.
func writeFile(file string, data []byte) error {
	return fsutil.WriteFile(file, data, 0o644)
}

// Exists reports whether the server has a signed certificate.
func (id Identity) Exists() bool {
	_, err := os.Stat(id.certFile())
	return err == nil
}

// CertPEM encodes a certificate.
func CertPEM(c *x509.Certificate) []byte { return certPEM(c.Raw) }

func certPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func readCert(file string) (*x509.Certificate, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%s: not a PEM certificate", file)
	}
	return x509.ParseCertificate(b.Bytes)
}

func readKey(file string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, fmt.Errorf("%s: not a PEM key", file)
	}
	return x509.ParseECPrivateKey(b.Bytes)
}

func writeKey(file string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(file, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}
