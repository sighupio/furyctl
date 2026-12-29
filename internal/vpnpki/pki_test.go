// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

var taKeyFormat = regexp.MustCompile(
	`^#\n# 2048 bit OpenVPN static key\n#\n-----BEGIN OpenVPN Static key V1-----\n` +
		`([0-9a-f]{32}\n){16}-----END OpenVPN Static key V1-----\n$`)

func parseCert(t *testing.T, data []byte) *x509.Certificate {
	t.Helper()

	cert, err := vpnpki.ParseCert(data)
	require.NoError(t, err)

	return cert
}

func verifyChain(t *testing.T, caPEM, certPEM []byte, usage x509.ExtKeyUsage, at time.Time) error {
	t.Helper()

	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(caPEM))

	_, err := parseCert(t, certPEM).Verify(x509.VerifyOptions{
		Roots:       roots,
		KeyUsages:   []x509.ExtKeyUsage{usage},
		CurrentTime: at,
	})

	return err //nolint:wrapcheck // the test asserts on the raw error.
}

func TestNewBundle(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

	b, err := vpnpki.NewBundle(now)
	require.NoError(t, err)

	ca := parseCert(t, b.CACert)
	assert.True(t, ca.IsCA)
	assert.Equal(t, vpnpki.CACommonName, ca.Subject.CommonName)
	assert.Equal(t, []string{vpnpki.Organization}, ca.Subject.Organization)
	assert.NotZero(t, ca.KeyUsage&x509.KeyUsageCertSign)
	assert.NotZero(t, ca.KeyUsage&x509.KeyUsageCRLSign, "OpenSSL 3 needs CRLSign on the CRL issuer")
	assert.Equal(t, now.Add(10*365*24*time.Hour), ca.NotAfter)
	assert.Positive(t, ca.SerialNumber.Sign())

	server := parseCert(t, b.ServerCert)
	assert.Equal(t, vpnpki.ServerCommonName, server.Subject.CommonName)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, server.ExtKeyUsage)
	assert.Equal(t, now.Add(365*24*time.Hour), server.NotAfter)
	assert.Equal(t, ca.NotBefore, server.NotBefore)
	require.NoError(t, verifyChain(t, b.CACert, b.ServerCert, x509.ExtKeyUsageServerAuth, now))

	block, _ := pem.Decode(b.ServerKey)
	require.NotNil(t, block)
	assert.Equal(t, "RSA PRIVATE KEY", block.Type)

	crl, err := vpnpki.ParseCRL(b.CRL)
	require.NoError(t, err)
	require.NoError(t, crl.CheckSignatureFrom(ca))
	assert.Empty(t, crl.RevokedCertificateEntries)
	assert.Equal(t, now.AddDate(10, 0, 0), crl.NextUpdate)

	// Boolean checks, so that a failure does not print the key.
	assert.True(t, taKeyFormat.Match(b.TAKey), "the tls-auth key has the OpenVPN static key format")
}

func TestIssueClient(t *testing.T) {
	t.Parallel()

	p := fixturePKI(t)
	caCert, caKey, now := p.CACert, p.CAKey, p.Now

	cert, key, err := vpnpki.IssueClient(caCert, caKey, "mario.rossi@example.com", now)
	require.NoError(t, err)
	assert.NotEmpty(t, key)

	c := parseCert(t, cert)
	assert.Equal(t, "mario.rossi@example.com", c.Subject.CommonName)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, c.ExtKeyUsage)
	require.NoError(t, verifyChain(t, caCert, cert, x509.ExtKeyUsageClientAuth, now))

	for _, bad := range []string{"", "../x", "a/b", "-x", "a b", strings.Repeat("a", 129)} {
		_, _, err := vpnpki.IssueClient(caCert, caKey, bad, now)
		require.ErrorIs(t, err, vpnpki.ErrInvalidClientName, bad)
	}
}

func TestRevokeKeepsFuryagentEntries(t *testing.T) {
	t.Parallel()

	// A CRL signed as furyagent signs it, without a CRL number, that lists bob.
	p := fixturePKI(t)
	caCert, caKey, oldCRL, alice := p.CACert, p.CAKey, p.CRL, p.Alice
	bob := parseCert(t, p.Bob)
	now := p.Now

	newCRL, err := vpnpki.Revoke(caCert, caKey, oldCRL, alice, now)
	require.NoError(t, err)

	list, err := vpnpki.ParseCRL(newCRL)
	require.NoError(t, err)
	require.NoError(t, list.CheckSignatureFrom(parseCert(t, caCert)))

	serials := make([]string, 0, len(list.RevokedCertificateEntries))
	for _, e := range list.RevokedCertificateEntries {
		serials = append(serials, e.SerialNumber.String())
	}

	assert.ElementsMatch(t, []string{bob.SerialNumber.String(), parseCert(t, alice).SerialNumber.String()}, serials)

	// Revoking again changes nothing.
	again, err := vpnpki.Revoke(caCert, caKey, newCRL, alice, now.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, newCRL, again)

	// The CRL number grows, so that newer lists are recognisable.
	next, err := vpnpki.Revoke(caCert, caKey, newCRL, nil, now)
	require.NoError(t, err)

	nextList, err := vpnpki.ParseCRL(next)
	require.NoError(t, err)
	assert.Equal(t, 1, nextList.Number.Cmp(list.Number))
}

func TestRevokeRejectsForeignCertificate(t *testing.T) {
	t.Parallel()

	now := time.Now()

	other, err := vpnpki.NewBundle(now)
	require.NoError(t, err)

	foreign, _, err := vpnpki.IssueClient(other.CACert, other.CAKey, "eve", now)
	require.NoError(t, err)

	p := fixturePKI(t)

	_, err = vpnpki.Revoke(p.CACert, p.CAKey, p.CRL, foreign, now)
	require.ErrorIs(t, err, vpnpki.ErrNotIssuedByCA)
}

func TestNewTAKey(t *testing.T) {
	t.Parallel()

	a, err := vpnpki.NewTAKey()
	require.NoError(t, err)

	b, err := vpnpki.NewTAKey()
	require.NoError(t, err)

	// Boolean checks, so that a failure does not print the keys.
	assert.True(t, taKeyFormat.Match(a), "the tls-auth key has the OpenVPN static key format")
	assert.False(t, bytes.Equal(a, b), "every tls-auth key is new")
}

// The tests below run the real tools when they are installed, as the bastion and
// the users' machines do. They are skipped otherwise.

func TestOpenSSLAcceptsGeneratedPKI(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}

	now := time.Now()

	b, err := vpnpki.NewBundle(now)
	require.NoError(t, err)

	alive, _, err := vpnpki.IssueClient(b.CACert, b.CAKey, "alive", now)
	require.NoError(t, err)

	revoked, _, err := vpnpki.IssueClient(b.CACert, b.CAKey, "revoked", now)
	require.NoError(t, err)

	crl, err := vpnpki.Revoke(b.CACert, b.CAKey, b.CRL, revoked, now)
	require.NoError(t, err)

	dir := t.TempDir()
	files := map[string][]byte{
		"ca.crt": b.CACert, "ca.crl": crl, "server.crt": b.ServerCert, "alive.crt": alive, "revoked.crt": revoked,
	}

	for name, data := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
	}

	verify := func(cert string) error {
		cmd := exec.CommandContext(t.Context(), "openssl", "verify", "-CAfile", "ca.crt",
			"-crl_check", "-CRLfile", "ca.crl", cert)
		cmd.Dir = dir

		return cmd.Run()
	}

	require.NoError(t, verify("server.crt"))
	require.NoError(t, verify("alive.crt"))
	require.Error(t, verify("revoked.crt"))
}

func TestOpenVPNAcceptsTAKey(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("openvpn"); err != nil {
		t.Skip("openvpn not installed")
	}

	ta, err := vpnpki.NewTAKey()
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "ta.key")
	require.NoError(t, os.WriteFile(path, ta, 0o600))

	out, err := exec.CommandContext(t.Context(), "openvpn", "--test-crypto", "--secret", path,
		"--cipher", "AES-256-CBC", "--auth", "SHA512", "--verb", "1").CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "SUCCEEDED")
}

func TestRevokeWithCAWithoutSubjectKeyID(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}

	// Very old furyagent builds (Go < 1.15) created CAs without a Subject Key
	// Identifier. The openssl CLI can still produce one, to check the fallback signer.
	dir := t.TempDir()

	gen := exec.CommandContext(t.Context(), "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
		"-keyout", "k.pem", "-out", "ca.crt", "-days", "2", "-subj", "/O=SIGHUP s.r.l./CN=openvpn",
		"-addext", "subjectKeyIdentifier=none", "-addext", "authorityKeyIdentifier=none",
		"-addext", "basicConstraints=critical,CA:TRUE",
		"-addext", "keyUsage=critical,digitalSignature,keyEncipherment,keyCertSign,cRLSign")
	gen.Dir = dir
	out, err := gen.CombinedOutput()
	require.NoError(t, err, string(out))

	conv := exec.CommandContext(t.Context(), "openssl", "rsa", "-in", "k.pem", "-traditional", "-out", "ca.key")
	conv.Dir = dir
	out, err = conv.CombinedOutput()
	require.NoError(t, err, string(out))

	caCert, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	require.NoError(t, err)

	caKey, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	require.NoError(t, err)

	require.Empty(t, parseCert(t, caCert).SubjectKeyId)

	now := time.Now()

	client, _, err := vpnpki.IssueClient(caCert, caKey, "old", now)
	require.NoError(t, err)

	crl, err := vpnpki.Revoke(caCert, caKey, nil, client, now)
	require.NoError(t, err)

	list, err := vpnpki.ParseCRL(crl)
	require.NoError(t, err)
	require.NoError(t, list.CheckSignatureFrom(parseCert(t, caCert)))
	assert.Len(t, list.RevokedCertificateEntries, 1)
}

func TestCheckIssued(t *testing.T) {
	t.Parallel()

	p := fixturePKI(t)
	ca, alice, aliceKey := p.CACert, p.Alice, p.AliceKey

	otherCA, otherCAKey, err := vpnpki.NewCA(time.Now())
	require.NoError(t, err)

	foreign, foreignKey, err := vpnpki.IssueClient(otherCA, otherCAKey, "alice", time.Now())
	require.NoError(t, err)

	testCases := []struct {
		desc    string
		cert    []byte
		key     []byte
		name    string
		wantErr error
	}{
		{desc: "the pair of alice", cert: alice, key: aliceKey, name: "alice"},
		{desc: "no name to check", cert: alice, key: aliceKey},
		{desc: "another name", cert: alice, key: aliceKey, name: "bob", wantErr: vpnpki.ErrWrongIdentity},
		{
			desc: "the key of another client", cert: alice, key: p.BobKey,
			name: "alice", wantErr: vpnpki.ErrKeyMismatch,
		},
		{desc: "signed by another CA", cert: foreign, key: foreignKey, name: "alice", wantErr: vpnpki.ErrNotIssuedByCA},
	}

	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			t.Parallel()

			err := vpnpki.CheckIssued(ca, tC.cert, tC.key, tC.name)
			if tC.wantErr == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tC.wantErr)
		})
	}
}

// TestFuryagentPublicFixtures checks the vpnpki functions on the objects furyagent 0.4.0 wrote, and
// that the CRL the tests sign has the same shape as furyagent's.
func TestFuryagentPublicFixtures(t *testing.T) {
	t.Parallel()

	caPEM := readFixture(t, "vpn/ca.crt")
	ca := parseCert(t, caPEM)
	at := ca.NotBefore.Add(24 * time.Hour)

	assert.True(t, ca.IsCA)
	assert.Equal(t, vpnpki.CACommonName, ca.Subject.CommonName)
	assert.Equal(t, []string{vpnpki.Organization}, ca.Subject.Organization)
	assert.NotZero(t, ca.KeyUsage&x509.KeyUsageCertSign)
	assert.NotZero(t, ca.KeyUsage&x509.KeyUsageCRLSign)
	assert.NotEmpty(t, ca.SubjectKeyId)

	server := readFixture(t, "vpn/server.crt")
	assert.Equal(t, vpnpki.ServerCommonName, parseCert(t, server).Subject.CommonName)
	require.NoError(t, verifyChain(t, caPEM, server, x509.ExtKeyUsageServerAuth, at))

	alice := readFixture(t, "vpn-client/alice.crt")
	bob := readFixture(t, "vpn-client/revoked/bob.crt")

	for name, cert := range map[string][]byte{"alice": alice, "bob": bob} {
		c := parseCert(t, cert)
		assert.Equal(t, name, c.Subject.CommonName)
		assert.Equal(t, ca.SubjectKeyId, c.AuthorityKeyId)
		require.NoError(t, verifyChain(t, caPEM, cert, x509.ExtKeyUsageClientAuth, at))
	}

	// CheckIssued accepts the signature and the name of the furyagent certificate before it gets to
	// the key, which the fixtures no longer have.
	require.ErrorIs(t, vpnpki.CheckIssued(caPEM, alice, fixturePKI(t).AliceKey, "alice"), vpnpki.ErrKeyMismatch)
	require.ErrorIs(t, vpnpki.CheckIssued(caPEM, alice, fixturePKI(t).AliceKey, "bob"), vpnpki.ErrWrongIdentity)

	crl, err := vpnpki.ParseCRL(readFixture(t, "vpn/ca.crl"))
	require.NoError(t, err)
	require.NoError(t, crl.CheckSignatureFrom(ca))
	assert.Nil(t, crl.Number, "furyagent writes no CRL number")
	assert.Equal(t, ca.SubjectKeyId, crl.AuthorityKeyId)
	require.Len(t, crl.RevokedCertificateEntries, 1)
	assert.Equal(t, parseCert(t, bob).SerialNumber, crl.RevokedCertificateEntries[0].SerialNumber)

	generated, err := vpnpki.ParseCRL(fixturePKI(t).CRL)
	require.NoError(t, err)
	assert.Nil(t, generated.Number, "the generated CRL has the furyagent shape")
	assert.Equal(t, parseCert(t, fixturePKI(t).CACert).SubjectKeyId, generated.AuthorityKeyId)
	assert.Equal(t, crl.NextUpdate.Sub(crl.ThisUpdate), generated.NextUpdate.Sub(generated.ThisUpdate))
}
