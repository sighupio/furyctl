// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

// The furyagent 0.4.0 fixtures hold only public material, see testdata/furyagent/README.md. The
// private keys the tests need come from a PKI generated at run time with the same layout.
const fixturesDir = "testdata/furyagent/pki"

// testPKI is a PKI generated at run time and laid out as furyagent 0.4.0 leaves it in the bucket,
// with alice active and bob revoked. Its private keys never leave the test process.
type testPKI struct {
	CACert, CAKey         []byte
	ServerCert, ServerKey []byte
	TAKey                 []byte
	CRL                   []byte
	Alice, AliceKey       []byte
	Bob, BobKey           []byte
	// Now is a time at which every certificate is valid.
	Now time.Time
}

// objects returns the PKI under the bucket keys that furyagent uses.
func (p *testPKI) objects() map[string][]byte {
	return map[string][]byte{
		vpnpki.KeyCACert:                 p.CACert,
		vpnpki.KeyCAKey:                  p.CAKey,
		vpnpki.KeyCRL:                    p.CRL,
		vpnpki.KeyServerCert:             p.ServerCert,
		vpnpki.KeyServerKey:              p.ServerKey,
		vpnpki.KeyTAKey:                  p.TAKey,
		"pki/vpn-client/alice.crt":       p.Alice,
		"pki/vpn-client/alice.key":       p.AliceKey,
		"pki/vpn-client/bob.key":         p.BobKey,
		"pki/vpn-client/revoked/bob.crt": p.Bob,
	}
}

var (
	errNotRSAKey = errors.New("the CA key is not a PEM RSA key")

	// RSA keys are slow to generate, so the tests share one PKI and each of them gets its own store.
	sharedPKI = sync.OnceValues(newTestPKI)
)

func newTestPKI() (*testPKI, error) {
	issued := time.Now().UTC().Truncate(time.Second)

	b, err := vpnpki.NewBundle(issued)
	if err != nil {
		return nil, err //nolint:wrapcheck // test helper.
	}

	p := &testPKI{
		CACert: b.CACert, CAKey: b.CAKey, ServerCert: b.ServerCert, ServerKey: b.ServerKey, TAKey: b.TAKey,
		Now: issued.Add(24 * time.Hour),
	}

	if p.Alice, p.AliceKey, err = vpnpki.IssueClient(b.CACert, b.CAKey, "alice", issued); err != nil {
		return nil, err //nolint:wrapcheck // test helper.
	}

	if p.Bob, p.BobKey, err = vpnpki.IssueClient(b.CACert, b.CAKey, "bob", issued); err != nil {
		return nil, err //nolint:wrapcheck // test helper.
	}

	if p.CRL, err = furyagentCRL(b.CACert, b.CAKey, issued, p.Bob); err != nil {
		return nil, err
	}

	return p, nil
}

// furyagentCRL signs a revocation list as furyagent 0.4.0 does in pkg/component/openvpnclient.go, with
// the deprecated Certificate.CreateCRL of the standard library. The list has an Authority Key
// Identifier and no CRL number, valid for 10 years, which is the shape of the ca.crl fixture.
func furyagentCRL(caCert, caKey []byte, now time.Time, revoked ...[]byte) ([]byte, error) {
	ca, err := vpnpki.ParseCert(caCert)
	if err != nil {
		return nil, err //nolint:wrapcheck // test helper.
	}

	block, _ := pem.Decode(caKey)
	if block == nil {
		return nil, errNotRSAKey
	}

	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNotRSAKey, err)
	}

	entries := make([]pkix.RevokedCertificate, 0, len(revoked))

	for _, r := range revoked {
		c, err := vpnpki.ParseCert(r)
		if err != nil {
			return nil, err //nolint:wrapcheck // test helper.
		}

		entries = append(entries, pkix.RevokedCertificate{SerialNumber: c.SerialNumber, RevocationTime: now})
	}

	//nolint:staticcheck // furyagent uses the deprecated API, and the test reproduces its output.
	der, err := ca.CreateCRL(rand.Reader, key, entries, now, now.AddDate(10, 0, 0))
	if err != nil {
		return nil, fmt.Errorf("error while signing the CRL: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}), nil
}

// fixturePKI returns the PKI generated for this test run.
func fixturePKI(t *testing.T) *testPKI {
	t.Helper()

	p, err := sharedPKI()
	require.NoError(t, err)

	return p
}

// fixtureNow is a time at which the generated PKI is valid.
func fixtureNow(t *testing.T) time.Time {
	t.Helper()

	return fixturePKI(t).Now
}

// furyagentStore returns a new store with the generated PKI in the furyagent layout.
func furyagentStore(t *testing.T) *vpnpki.MemStore {
	t.Helper()

	s := vpnpki.NewMemStore()

	for k, v := range fixturePKI(t).objects() {
		require.NoError(t, s.Put(t.Context(), k, v))
	}

	return s
}

// publicFuryagentStore returns a new store with the public furyagent fixtures under their bucket keys.
func publicFuryagentStore(t *testing.T) *vpnpki.MemStore {
	t.Helper()

	s := vpnpki.NewMemStore()
	root := filepath.Dir(fixturesDir)

	err := filepath.WalkDir(fixturesDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := os.ReadFile(p)
		if err != nil {
			return err //nolint:wrapcheck // test helper.
		}

		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err //nolint:wrapcheck // test helper.
		}

		return s.Put(t.Context(), filepath.ToSlash(rel), data)
	})
	require.NoError(t, err)

	return s
}

// readFixture reads a public furyagent fixture.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(fixturesDir, name))
	require.NoError(t, err)

	return data
}

// snapshot returns a digest of every object of s, so that a failed comparison prints no private key.
func snapshot(t *testing.T, s vpnpki.Store) map[string]string {
	t.Helper()

	keys, err := s.List(t.Context(), "")
	require.NoError(t, err)

	out := map[string]string{}

	for _, k := range keys {
		data, err := s.Get(t.Context(), k)
		require.NoError(t, err)

		sum := sha256.Sum256(data)
		out[k] = hex.EncodeToString(sum[:])
	}

	return out
}

// sameSecret asserts that two private values are equal without printing them on failure.
func sameSecret(t *testing.T, want, got []byte, msg string) {
	t.Helper()

	assert.True(t, bytes.Equal(want, got), msg)
}

// pemBody returns the lines between the BEGIN and END lines of the PEM-like block in data, without
// the final newline. The OpenVPN static key has a comment before its BEGIN line, which is skipped.
func pemBody(t *testing.T, data []byte) string {
	t.Helper()

	lines := strings.Split(string(data), "\n")
	begin, end := -1, -1

	for i, l := range lines {
		if begin < 0 && strings.HasPrefix(l, "-----BEGIN ") {
			begin = i
		}

		if begin >= 0 && strings.HasPrefix(l, "-----END ") {
			end = i

			break
		}
	}

	require.True(t, begin >= 0 && end > begin+1, "not a PEM-like block")

	return strings.Join(lines[begin+1:end], "\n")
}

func TestFixturesHoldNoPrivateMaterial(t *testing.T) {
	t.Parallel()

	err := filepath.WalkDir("testdata", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		assert.NotEqual(t, ".key", filepath.Ext(p), p)

		data, err := os.ReadFile(p)
		if err != nil {
			return err //nolint:wrapcheck // test helper.
		}

		for _, armor := range []string{"PRIVATE KEY-----\n", "OpenVPN Static key V1-----\n"} {
			for _, rest := range strings.Split(string(data), "-----BEGIN ")[1:] {
				if !strings.Contains(rest, armor) {
					continue
				}

				body := strings.SplitN(rest, armor, 2)[1]
				assert.True(t, strings.HasPrefix(body, "@@"), "%s holds a private key instead of a placeholder", p)
			}
		}

		return nil
	})
	require.NoError(t, err)
}

func TestFuryagentStoreLayout(t *testing.T) {
	t.Parallel()

	public, err := publicFuryagentStore(t).List(t.Context(), "")
	require.NoError(t, err)

	generated, err := furyagentStore(t).List(t.Context(), "")
	require.NoError(t, err)

	// The generated PKI has the objects furyagent wrote, plus the private keys removed from the fixtures.
	assert.ElementsMatch(t, append(public,
		vpnpki.KeyCAKey, vpnpki.KeyServerKey, vpnpki.KeyTAKey,
		"pki/vpn-client/alice.key", "pki/vpn-client/bob.key"), generated)
}
