// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

func TestEnsureServerPKIKeepsExisting(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	before := snapshot(t, s)

	m := vpnpki.Manager{Store: s}

	created, err := m.EnsureServerPKI(t.Context())
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, before, snapshot(t, s), "nothing may change on a furyagent PKI")
}

func TestEnsureServerPKIFromScratch(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	m := vpnpki.Manager{Store: s}

	created, err := m.EnsureServerPKI(t.Context())
	require.NoError(t, err)
	assert.True(t, created)

	keys, err := s.List(t.Context(), "")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		vpnpki.KeyCACert, vpnpki.KeyCAKey, vpnpki.KeyCRL,
		vpnpki.KeyServerCert, vpnpki.KeyServerKey, vpnpki.KeyTAKey,
	}, keys)

	before := snapshot(t, s)

	created, err = m.EnsureServerPKI(t.Context())
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, before, snapshot(t, s))
}

func TestEnsureServerPKICompletesHalfDoneRun(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()

	oldCA, err := s.Get(ctx, vpnpki.KeyCACert)
	require.NoError(t, err)

	oldTA, err := s.Get(ctx, vpnpki.KeyTAKey)
	require.NoError(t, err)

	// A server certificate without its key is unusable, so a new pair is issued.
	require.NoError(t, s.Move(ctx, vpnpki.KeyServerKey, "elsewhere"))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	created, err := m.EnsureServerPKI(ctx)
	require.NoError(t, err)
	assert.True(t, created)

	ca, err := s.Get(ctx, vpnpki.KeyCACert)
	require.NoError(t, err)
	assert.Equal(t, oldCA, ca)

	ta, err := s.Get(ctx, vpnpki.KeyTAKey)
	require.NoError(t, err)
	sameSecret(t, oldTA, ta, "the tls-auth key is kept")

	server, err := s.Get(ctx, vpnpki.KeyServerCert)
	require.NoError(t, err)
	require.NoError(t, verifyChain(t, ca, server, x509.ExtKeyUsageServerAuth, fixtureNow(t)))
}

func TestEnsureServerPKIRefusesInconsistentCA(t *testing.T) {
	t.Parallel()

	// The CA certificate furyagent created, without its key.
	s := vpnpki.NewMemStore()
	require.NoError(t, s.Put(t.Context(), vpnpki.KeyCACert, readFixture(t, "vpn/ca.crt")))

	m := vpnpki.Manager{Store: s}

	_, err := m.EnsureServerPKI(t.Context())
	require.ErrorIs(t, err, vpnpki.ErrInconsistentPKI)
}

func TestClientMaterialReusesFuryagentClient(t *testing.T) {
	t.Parallel()

	p := fixturePKI(t)
	s := furyagentStore(t)
	before := snapshot(t, s)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	b, err := m.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)

	assert.Equal(t, p.CACert, b.CACert)
	assert.Equal(t, p.Alice, b.Cert)
	sameSecret(t, p.AliceKey, b.Key, "the key of alice is reused")
	sameSecret(t, p.TAKey, b.TAKey, "the tls-auth key is the stored one")
	assert.Equal(t, before, snapshot(t, s), "reusing a client writes nothing")
}

func TestClientMaterialIssuesNewClient(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	b, err := m.ClientMaterial(t.Context(), "carol")
	require.NoError(t, err)
	require.NoError(t, verifyChain(t, b.CACert, b.Cert, x509.ExtKeyUsageClientAuth, fixtureNow(t)))

	cert, key := b.Cert, b.Key

	storedCert, err := s.Get(t.Context(), "pki/vpn-client/carol.crt")
	require.NoError(t, err)
	assert.Equal(t, cert, storedCert)

	storedKey, err := s.Get(t.Context(), "pki/vpn-client/carol.key")
	require.NoError(t, err)
	sameSecret(t, key, storedKey, "the key is stored")

	// A second request returns the same material.
	b2, err := m.ClientMaterial(t.Context(), "carol")
	require.NoError(t, err)
	assert.Equal(t, cert, b2.Cert)
	sameSecret(t, key, b2.Key, "the stored key is reused")
}

func TestClientMaterialRenewsExpiringClient(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	aliceExpiry := parseCert(t, fixturePKI(t).Alice).NotAfter
	nearExpiry := aliceExpiry.Add(-10 * 24 * time.Hour)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return nearExpiry }}

	b, err := m.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)
	assert.NotEqual(t, fixturePKI(t).Alice, b.Cert)
	assert.True(t, parseCert(t, b.Cert).NotAfter.After(aliceExpiry))
}

func TestClientMaterialSkipsRevokedActiveCertificate(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()

	// A revocation interrupted after the CRL update leaves bob's certificate among the active ones.
	bob := fixturePKI(t).Bob
	require.NoError(t, s.Put(ctx, "pki/vpn-client/bob.crt", bob))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	b, err := m.ClientMaterial(ctx, "bob")
	require.NoError(t, err)
	assert.NotEqual(t, bob, b.Cert)
}

func TestRevokeClient(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	alice := fixturePKI(t).Alice

	require.NoError(t, m.RevokeClient(ctx, "alice"))

	ok, err := s.Exists(ctx, "pki/vpn-client/alice.crt")
	require.NoError(t, err)
	assert.False(t, ok)

	moved, err := s.Get(ctx, "pki/vpn-client/revoked/alice.crt")
	require.NoError(t, err)
	assert.Equal(t, alice, moved)

	ok, err = s.Exists(ctx, "pki/vpn-client/alice.key")
	require.NoError(t, err)
	assert.True(t, ok, "the key stays, as with furyagent")

	clients, err := m.ListClients(ctx)
	require.NoError(t, err)
	require.Len(t, clients, 2)

	for _, c := range clients {
		assert.True(t, c.Revoked, c.Name)
	}

	require.ErrorIs(t, m.RevokeClient(ctx, "alice"), vpnpki.ErrClientNotFound)
	require.ErrorIs(t, m.RevokeClient(ctx, "nobody"), vpnpki.ErrClientNotFound)
	require.ErrorIs(t, m.RevokeClient(ctx, "../x"), vpnpki.ErrInvalidClientName)
}

func TestListClients(t *testing.T) {
	t.Parallel()

	// The public furyagent objects are enough to list the clients, and the generated PKI has the same.
	furyagentNow := parseCert(t, readFixture(t, "vpn/ca.crt")).NotBefore.Add(24 * time.Hour)

	testCases := []struct {
		desc  string
		store vpnpki.Store
		now   time.Time
	}{
		{desc: "furyagent 0.4.0 objects", store: publicFuryagentStore(t), now: furyagentNow},
		{desc: "generated PKI", store: furyagentStore(t), now: fixtureNow(t)},
	}

	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			t.Parallel()

			m := vpnpki.Manager{Store: tC.store, Now: func() time.Time { return tC.now }}

			clients, err := m.ListClients(t.Context())
			require.NoError(t, err)
			require.Len(t, clients, 2)

			assert.Equal(t, "alice", clients[0].Name)
			assert.False(t, clients[0].Revoked)
			assert.False(t, clients[0].Expired)

			assert.Equal(t, "bob", clients[1].Name)
			assert.True(t, clients[1].Revoked)
			assert.False(t, clients[1].RevokedAt.IsZero())
		})
	}
}

func TestRenewServer(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()
	later := fixtureNow(t).Add(300 * 24 * time.Hour)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return later }}

	oldExpiry, err := m.ServerNotAfter(ctx)
	require.NoError(t, err)

	require.NoError(t, m.RenewServer(ctx))

	newExpiry, err := m.ServerNotAfter(ctx)
	require.NoError(t, err)
	assert.Equal(t, later.Add(365*24*time.Hour).UTC(), newExpiry)
	assert.True(t, newExpiry.After(oldExpiry))

	server, err := s.Get(ctx, vpnpki.KeyServerCert)
	require.NoError(t, err)
	require.NoError(t, verifyChain(t, fixturePKI(t).CACert, server, x509.ExtKeyUsageServerAuth, later))

	// The CA and the tls-auth key, which every profile embeds, do not change.
	ca, err := s.Get(ctx, vpnpki.KeyCACert)
	require.NoError(t, err)
	assert.Equal(t, fixturePKI(t).CACert, ca)
}

// crlHas tells whether the CRL in the store lists the serial number of cert.
func crlHas(t *testing.T, s vpnpki.Store, cert []byte) bool {
	t.Helper()

	data, err := s.Get(t.Context(), vpnpki.KeyCRL)
	require.NoError(t, err)

	crl, err := vpnpki.ParseCRL(data)
	require.NoError(t, err)

	serial := parseCert(t, cert).SerialNumber

	for _, e := range crl.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(serial) == 0 {
			return true
		}
	}

	return false
}

func TestEnsureServerPKIRefusesMissingCRL(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()

	// The CRL of a CA with clients lists revocations, and an empty one would drop them.
	require.NoError(t, s.Move(ctx, vpnpki.KeyCRL, "elsewhere"))

	before := snapshot(t, s)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	_, err := m.EnsureServerPKI(ctx)
	require.ErrorIs(t, err, vpnpki.ErrMissingCRL)
	assert.Equal(t, before, snapshot(t, s), "nothing is written")
}

func TestEnsureServerPKICreatesMissingCRLWithoutClients(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := vpnpki.NewMemStore()

	// A first run interrupted after the CA, before the CRL and any client.
	require.NoError(t, s.Put(ctx, vpnpki.KeyCACert, fixturePKI(t).CACert))
	require.NoError(t, s.Put(ctx, vpnpki.KeyCAKey, fixturePKI(t).CAKey))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	created, err := m.EnsureServerPKI(ctx)
	require.NoError(t, err)
	assert.True(t, created)

	ok, err := s.Exists(ctx, vpnpki.KeyCRL)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestEnsureServerPKIRepairsMismatchedServerPair(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()

	// A renewal interrupted after the new key, before the new certificate.
	require.NoError(t, s.Put(ctx, vpnpki.KeyServerKey, fixturePKI(t).BobKey))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	created, err := m.EnsureServerPKI(ctx)
	require.NoError(t, err)
	assert.True(t, created)

	cert, err := s.Get(ctx, vpnpki.KeyServerCert)
	require.NoError(t, err)

	key, err := s.Get(ctx, vpnpki.KeyServerKey)
	require.NoError(t, err)

	require.NoError(t, vpnpki.CheckIssued(fixturePKI(t).CACert, cert, key, ""))

	// A matching pair is left as it is.
	before := snapshot(t, s)

	created, err = m.EnsureServerPKI(ctx)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, before, snapshot(t, s))
}

func TestClientMaterialRevokesRenewedCertificate(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	alice := fixturePKI(t).Alice
	nearExpiry := parseCert(t, alice).NotAfter.Add(-10 * 24 * time.Hour)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return nearExpiry }}

	b, err := m.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)
	assert.NotEqual(t, alice, b.Cert)
	assert.True(t, crlHas(t, s, alice), "the previous certificate is revoked")
	assert.False(t, crlHas(t, s, b.Cert))
}

func TestClientMaterialRepairsMismatchedKey(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()
	alice := fixturePKI(t).Alice

	// A renewal interrupted after the new key, before the new certificate.
	require.NoError(t, s.Put(ctx, "pki/vpn-client/alice.key", fixturePKI(t).BobKey))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	b, err := m.ClientMaterial(ctx, "alice")
	require.NoError(t, err)
	assert.NotEqual(t, alice, b.Cert)
	require.NoError(t, vpnpki.CheckIssued(b.CACert, b.Cert, b.Key, "alice"))
	assert.True(t, crlHas(t, s, alice), "the previous certificate is revoked")
}

func TestClientMaterialDoesNotRevokeCertificateOfAnotherName(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()
	alice := fixturePKI(t).Alice

	// The certificate of alice stored under another name.
	require.NoError(t, s.Put(ctx, "pki/vpn-client/dave.crt", alice))
	require.NoError(t, s.Put(ctx, "pki/vpn-client/dave.key", fixturePKI(t).AliceKey))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	b, err := m.ClientMaterial(ctx, "dave")
	require.NoError(t, err)
	assert.Equal(t, "dave", parseCert(t, b.Cert).Subject.CommonName)
	assert.False(t, crlHas(t, s, alice), "alice keeps her certificate")
}

func TestClientMaterialRefusesCRLOfAnotherCA(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	ctx := t.Context()

	otherCA, otherCAKey, err := vpnpki.NewCA(fixtureNow(t))
	require.NoError(t, err)

	crl, err := vpnpki.Revoke(otherCA, otherCAKey, nil, nil, fixtureNow(t))
	require.NoError(t, err)
	require.NoError(t, s.Put(ctx, vpnpki.KeyCRL, crl))

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	_, err = m.ClientMaterial(ctx, "alice")
	require.ErrorContains(t, err, "not signed by the CA")
}

func TestClientMaterialRefusesExpiredCA(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	afterCA := parseCert(t, fixturePKI(t).CACert).NotAfter.Add(time.Hour)
	m := vpnpki.Manager{Store: s, Now: func() time.Time { return afterCA }}

	_, err := m.ClientMaterial(t.Context(), "carol")
	require.ErrorIs(t, err, vpnpki.ErrCAExpired)
}
