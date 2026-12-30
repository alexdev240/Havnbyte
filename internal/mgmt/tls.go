package mgmt

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TLSStatus reports current LAN TLS configuration and certificate health.
type TLSStatus struct {
	Enabled     bool     `json:"enabled"`
	Mode        string   `json:"mode"` // "disabled", "local_ca", "custom"
	DNSNames    []string `json:"dnsNames"`
	IPAddresses []string `json:"ipAddresses"`
	NotAfter    *int64   `json:"notAfter,omitempty"`
	DaysLeft    int      `json:"daysLeft,omitempty"`
	HasLocalCA  bool     `json:"hasLocalCa"`
	Warning     string   `json:"warning,omitempty"`
}

// GenerateLocalCAAndLeaf generates a private ECDSA P-256 local Root CA (if absent)
// and a SAN leaf certificate covering the provided LAN hostnames and IP addresses.
func GenerateLocalCAAndLeaf(tlsDir string, dnsNames []string, ips []string) (certPath, keyPath, caCertPath string, err error) {
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return "", "", "", err
	}
	caCertPath = filepath.Join(tlsDir, "ca.crt")
	caKeyPath := filepath.Join(tlsDir, "ca.key")
	certPath = filepath.Join(tlsDir, "server.crt")
	keyPath = filepath.Join(tlsDir, "server.key")

	var caCert *x509.Certificate
	var caKey *ecdsa.PrivateKey

	// Reuse existing CA if present so clients trusting ca.crt stay valid on cert renewal.
	if certPEM, err1 := os.ReadFile(caCertPath); err1 == nil {
		if keyPEM, err2 := os.ReadFile(caKeyPath); err2 == nil {
			cb, _ := pem.Decode(certPEM)
			kb, _ := pem.Decode(keyPEM)
			if cb != nil && kb != nil {
				c, errC := x509.ParseCertificate(cb.Bytes)
				k, errK := x509.ParseECPrivateKey(kb.Bytes)
				if errC == nil && errK == nil {
					caCert, caKey = c, k
				}
			}
		}
	}

	if caCert == nil || caKey == nil {
		var genErr error
		caKey, genErr = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if genErr != nil {
			return "", "", "", genErr
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		tmpl := &x509.Certificate{
			SerialNumber:          serial,
			Subject:               pkix.Name{CommonName: "Havnbyte Local Root CA"},
			NotBefore:             time.Now().Add(-1 * time.Hour),
			NotAfter:              time.Now().AddDate(10, 0, 0),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
			MaxPathLen:            0,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
		if err != nil {
			return "", "", "", err
		}
		caCert, err = x509.ParseCertificate(der)
		if err != nil {
			return "", "", "", err
		}
		keyDER, err := x509.MarshalECPrivateKey(caKey)
		if err != nil {
			return "", "", "", err
		}
		if err := writePEM(caCertPath, "CERTIFICATE", der, 0o644); err != nil {
			return "", "", "", err
		}
		if err := writePEM(caKeyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
			return "", "", "", err
		}
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	var parsedIPs []net.IP
	for _, s := range ips {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			parsedIPs = append(parsedIPs, ip)
		}
	}
	var cleanDNS []string
	for _, d := range dnsNames {
		d = strings.TrimSpace(d)
		if d != "" {
			cleanDNS = append(cleanDNS, d)
		}
	}
	if len(cleanDNS) == 0 && len(parsedIPs) == 0 {
		cleanDNS = []string{"localhost", "havnbyte.local"}
		parsedIPs = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	}
	cn := "havnbyte"
	if len(cleanDNS) > 0 {
		cn = cleanDNS[0]
	} else if len(parsedIPs) > 0 {
		cn = parsedIPs[0].String()
	}

	leafTmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().AddDate(2, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     cleanDNS,
		IPAddresses:  parsedIPs,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return "", "", "", err
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return "", "", "", err
	}
	if err := writePEM(certPath, "CERTIFICATE", leafDER, 0o644); err != nil {
		return "", "", "", err
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", leafKeyDER, 0o600); err != nil {
		return "", "", "", err
	}
	return certPath, keyPath, caCertPath, nil
}

// ValidateAndSaveCustomTLS verifies a user-supplied PEM certificate/key pair before persisting.
func ValidateAndSaveCustomTLS(tlsDir string, certPEM, keyPEM []byte) (string, string, error) {
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return "", "", fmt.Errorf("invalid TLS certificate/key pair: %w", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return "", "", errors.New("invalid PEM certificate block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", "", fmt.Errorf("parse certificate: %w", err)
	}
	if time.Now().After(cert.NotAfter) {
		return "", "", errors.New("certificate is already expired")
	}
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return "", "", err
	}
	certPath := filepath.Join(tlsDir, "custom.crt")
	keyPath := filepath.Join(tlsDir, "custom.key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return "", "", err
	}
	return certPath, keyPath, nil
}

// InspectCert reads SANs and expiry from a PEM cert file.
func InspectCert(certPath string) (dns []string, ips []string, notAfter int64, daysLeft int, err error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, nil, 0, 0, errors.New("invalid PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	for _, ip := range cert.IPAddresses {
		ips = append(ips, ip.String())
	}
	notAfter = cert.NotAfter.Unix()
	daysLeft = int(time.Until(cert.NotAfter).Hours() / 24)
	return cert.DNSNames, ips, notAfter, daysLeft, nil
}

func writePEM(path, blockType string, der []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if err := pem.Encode(f, &pem.Block{Type: blockType, Bytes: der}); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
