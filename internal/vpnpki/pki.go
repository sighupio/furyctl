// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpnpki

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// These mirror what furyagent 0.4.0 produced, so that new and existing
// material are interchangeable.
const (
	rsaKeyBits       = 2048
	caValidity       = 10 * 365 * 24 * time.Hour
	certValidity     = 365 * 24 * time.Hour
	crlValidityYears = 10
	taKeyBytes       = 256
	taKeyLineChars   = 32

	// Organization is the subject organization of every certificate.
	Organization = "SIGHUP s.r.l."
	// CACommonName is the subject common name of the CA.
	CACommonName = "openvpn"
	// ServerCommonName is the subject common name of the server certificate.
	ServerCommonName = "SIGHUP s.r.l. Server"

	pemTypeCertificate = "CERTIFICATE"
	pemTypeRSAKey      = "RSA PRIVATE KEY"
	pemTypePKCS8Key    = "PRIVATE KEY"
	pemTypeCRL         = "X509 CRL"

	taKeyHeader = "#\n# 2048 bit OpenVPN static key\n#\n-----BEGIN OpenVPN Static key V1-----\n"
	taKeyFooter = "-----END OpenVPN Static key V1-----\n"
)

var (
	// ErrInvalidPEM is returned when a PEM input cannot be decoded as expected.
	ErrInvalidPEM = errors.New("invalid PEM data")
	// ErrInvalidClientName is returned for a client name that is not safe as an object key.
	ErrInvalidClientName = errors.New("invalid client name")
	// ErrNotIssuedByCA is returned when a certificate was not signed by the given CA.
	ErrNotIssuedByCA = errors.New("certificate not issued by this CA")
	// ErrKeyMismatch is returned when a private key is not the one of its certificate.
	ErrKeyMismatch = errors.New("the private key does not match the certificate")
	// ErrWrongIdentity is returned when a certificate has another common name than the expected one.
	ErrWrongIdentity = errors.New("the certificate belongs to another name")
	// ErrCAExpired is returned when the CA certificate has expired and cannot sign anymore.
	ErrCAExpired = errors.New("the VPN CA certificate has expired")

	clientNameRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,127}$`)
)

// Bundle is the server side PKI of a new VPN, PEM encoded.
type Bundle struct {
	CACert     []byte
	CAKey      []byte
	CRL        []byte
	ServerCert []byte
	ServerKey  []byte
	TAKey      []byte
}

// NewBundle creates a new CA, an empty CRL, a server certificate and a tls-auth key.
func NewBundle(now time.Time) (*Bundle, error) {
	caCert, caKey, err := NewCA(now)
	if err != nil {
		return nil, err
	}

	crl, err := Revoke(caCert, caKey, nil, nil, now)
	if err != nil {
		return nil, err
	}

	serverCert, serverKey, err := IssueServer(caCert, caKey, now)
	if err != nil {
		return nil, err
	}

	taKey, err := NewTAKey()
	if err != nil {
		return nil, err
	}

	return &Bundle{
		CACert:     caCert,
		CAKey:      caKey,
		CRL:        crl,
		ServerCert: serverCert,
		ServerKey:  serverKey,
		TAKey:      taKey,
	}, nil
}

// NewCA creates a self-signed CA certificate and its key, PEM encoded.
// The CA can sign CRLs (KeyUsageCRLSign), as OpenSSL 3 requires for crl-verify.
func NewCA(now time.Time) ([]byte, []byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, rsaKeyBits)
	if err != nil {
		return nil, nil, fmt.Errorf("error while generating the CA key: %w", err)
	}

	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}

	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   CACommonName,
			Organization: []string{Organization},
		},
		NotBefore: now.UTC(),
		NotAfter:  now.Add(caValidity).UTC(),
		KeyUsage: x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature |
			x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, key.Public(), key)
	if err != nil {
		return nil, nil, fmt.Errorf("error while creating the CA certificate: %w", err)
	}

	return encodeCert(der), encodeKey(key), nil
}

// IssueServer signs a new server certificate (serverAuth) with the CA.
func IssueServer(caCert, caKey []byte, now time.Time) ([]byte, []byte, error) {
	return issue(caCert, caKey, ServerCommonName, x509.ExtKeyUsageServerAuth, now)
}

// IssueClient signs a new client certificate (clientAuth) for name with the CA.
func IssueClient(caCert, caKey []byte, name string, now time.Time) ([]byte, []byte, error) {
	if err := ValidateClientName(name); err != nil {
		return nil, nil, err
	}

	return issue(caCert, caKey, name, x509.ExtKeyUsageClientAuth, now)
}

// ValidateClientName checks that name can be used as a certificate CN and as part of an object key.
func ValidateClientName(name string) error {
	if !clientNameRegex.MatchString(name) {
		return fmt.Errorf("%w %q, use letters, digits, '.', '_', '@' and '-', up to 128 characters",
			ErrInvalidClientName, name)
	}

	return nil
}

// Revoke returns a new CRL, signed by the CA, with the entries of crl plus clientCert.
// A nil crl starts an empty list; a nil clientCert only re-signs the list.
// Revoking a certificate that is already in the list returns the list unchanged.
func Revoke(caCert, caKey, crl, clientCert []byte, now time.Time) ([]byte, error) {
	ca, key, err := parseCA(caCert, caKey)
	if err != nil {
		return nil, err
	}

	entries := []x509.RevocationListEntry{}
	number := big.NewInt(1)

	if crl != nil {
		list, err := ParseCRL(crl)
		if err != nil {
			return nil, err
		}

		if err := list.CheckSignatureFrom(ca); err != nil {
			return nil, fmt.Errorf("the CRL is not signed by this CA: %w", err)
		}

		entries = append(entries, list.RevokedCertificateEntries...)

		if list.Number != nil {
			number = new(big.Int).Add(list.Number, big.NewInt(1))
		}
	}

	if clientCert != nil {
		cert, err := ParseCert(clientCert)
		if err != nil {
			return nil, err
		}

		if err := cert.CheckSignatureFrom(ca); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotIssuedByCA, err)
		}

		for _, e := range entries {
			if e.SerialNumber.Cmp(cert.SerialNumber) == 0 {
				return crl, nil
			}
		}

		entries = append(entries, x509.RevocationListEntry{
			SerialNumber:   cert.SerialNumber,
			RevocationTime: now.UTC(),
		})
	}

	return signCRL(ca, key, entries, number, now)
}

// NewTAKey returns a new OpenVPN static key (tls-auth), in the format of "openvpn --genkey secret".
func NewTAKey() ([]byte, error) {
	raw := make([]byte, taKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("error while generating the tls-auth key: %w", err)
	}

	hexKey := hex.EncodeToString(raw)
	lines := make([]string, 0, len(hexKey)/taKeyLineChars)

	for i := 0; i < len(hexKey); i += taKeyLineChars {
		lines = append(lines, hexKey[i:i+taKeyLineChars])
	}

	return []byte(taKeyHeader + strings.Join(lines, "\n") + "\n" + taKeyFooter), nil
}

// CheckIssued checks that cert is signed by the CA and that key is its private key. When commonName
// is not empty, it also checks that the certificate was issued for that name.
func CheckIssued(caCert, cert, key []byte, commonName string) error {
	ca, err := ParseCert(caCert)
	if err != nil {
		return fmt.Errorf("CA certificate: %w", err)
	}

	c, err := ParseCert(cert)
	if err != nil {
		return err
	}

	if err := c.CheckSignatureFrom(ca); err != nil {
		return fmt.Errorf("%w: %w", ErrNotIssuedByCA, err)
	}

	if commonName != "" && c.Subject.CommonName != commonName {
		return fmt.Errorf("%w %q instead of %q", ErrWrongIdentity, c.Subject.CommonName, commonName)
	}

	k, err := parseRSAKey(key)
	if err != nil {
		return err
	}

	pub, ok := c.PublicKey.(*rsa.PublicKey)
	if !ok || !pub.Equal(&k.PublicKey) {
		return ErrKeyMismatch
	}

	return nil
}

// ParseCert decodes a PEM certificate.
func ParseCert(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != pemTypeCertificate {
		return nil, fmt.Errorf("%w: expected a %s block", ErrInvalidPEM, pemTypeCertificate)
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("error while parsing certificate: %w", err)
	}

	return cert, nil
}

// ParseCRL decodes a PEM CRL.
func ParseCRL(data []byte) (*x509.RevocationList, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != pemTypeCRL {
		return nil, fmt.Errorf("%w: expected a %s block", ErrInvalidPEM, pemTypeCRL)
	}

	list, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("error while parsing CRL: %w", err)
	}

	return list, nil
}

func issue(
	caCert, caKey []byte,
	commonName string,
	usage x509.ExtKeyUsage,
	now time.Time,
) ([]byte, []byte, error) {
	ca, signer, err := parseCA(caCert, caKey)
	if err != nil {
		return nil, nil, err
	}

	key, err := rsa.GenerateKey(rand.Reader, rsaKeyBits)
	if err != nil {
		return nil, nil, fmt.Errorf("error while generating the certificate key: %w", err)
	}

	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}

	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{Organization},
		},
		// Valid from the CA's start as with kubeadm, which furyagent used, so that
		// clock skew between the operator's machine and the bastion does not matter.
		NotBefore:             ca.NotBefore,
		NotAfter:              now.Add(certValidity).UTC(),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, ca, key.Public(), signer)
	if err != nil {
		return nil, nil, fmt.Errorf("error while signing the certificate for %q: %w", commonName, err)
	}

	return encodeCert(der), encodeKey(key), nil
}

func signCRL(
	ca *x509.Certificate,
	key *rsa.PrivateKey,
	entries []x509.RevocationListEntry,
	number *big.Int,
	now time.Time,
) ([]byte, error) {
	thisUpdate := now.UTC()
	nextUpdate := now.AddDate(crlValidityYears, 0, 0).UTC()

	var (
		der []byte
		err error
	)

	if len(ca.SubjectKeyId) == 0 {
		// CAs created by furyagent builds older than Go 1.15 have no Subject Key
		// Identifier, which x509.CreateRevocationList requires. Sign those CRLs
		// with the legacy API, as furyagent did.
		revoked := make([]pkix.RevokedCertificate, 0, len(entries))
		for _, e := range entries {
			revoked = append(revoked, pkix.RevokedCertificate{
				SerialNumber:   e.SerialNumber,
				RevocationTime: e.RevocationTime,
			})
		}

		//nolint:staticcheck // CreateCRL is deprecated, but it is the only way to sign with a CA without SKID.
		der, err = ca.CreateCRL(rand.Reader, key, revoked, thisUpdate, nextUpdate)
	} else {
		der, err = x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
			Number:                    number,
			ThisUpdate:                thisUpdate,
			NextUpdate:                nextUpdate,
			RevokedCertificateEntries: entries,
		}, ca, key)
	}

	if err != nil {
		return nil, fmt.Errorf("error while signing the CRL: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: pemTypeCRL, Bytes: der}), nil
}

func parseCA(caCert, caKey []byte) (*x509.Certificate, *rsa.PrivateKey, error) {
	ca, err := ParseCert(caCert)
	if err != nil {
		return nil, nil, fmt.Errorf("CA certificate: %w", err)
	}

	key, err := parseRSAKey(caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("CA key: %w", err)
	}

	return ca, key, nil
}

// parseRSAKey decodes a PEM RSA private key, in the PKCS#1 form that furyagent and furyctl write or in
// the PKCS#8 form.
func parseRSAKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%w: expected a private key block", ErrInvalidPEM)
	}

	switch block.Type {
	case pemTypeRSAKey:
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("error while parsing the private key: %w", err)
		}

		return key, nil

	case pemTypePKCS8Key:
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("error while parsing the private key: %w", err)
		}

		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%w: the private key is not an RSA key", ErrInvalidPEM)
		}

		return key, nil

	default:
		return nil, fmt.Errorf("%w: unexpected %s block", ErrInvalidPEM, block.Type)
	}
}

func newSerial() (*big.Int, error) {
	// A uniform random value in [1, MaxInt64), as kubeadm does it.
	serial, err := rand.Int(rand.Reader, big.NewInt(math.MaxInt64-1))
	if err != nil {
		return nil, fmt.Errorf("error while generating a serial number: %w", err)
	}

	return serial.Add(serial, big.NewInt(1)), nil
}

// encodeCert and encodeKey do not reuse clusterpki.EncodeCertPEM and clusterpki.EncodePrivateKey on
// purpose. The VPN files must stay byte-compatible with the PEM certificates and PKCS#1 "RSA PRIVATE
// KEY" keys that furyagent wrote, which existing VPN servers and client profiles use. The
// clusterpki package produces the same bytes today, but it serves the kubeadm PKI and may change
// for it, and its EncodePrivateKey logs an encoding error and returns nil instead of the error.
func encodeCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: der})
}

func encodeKey(key *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: pemTypeRSAKey, Bytes: x509.MarshalPKCS1PrivateKey(key)})
}
