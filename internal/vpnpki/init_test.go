// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"context"
	"fmt"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

// hookStore is a view of a shared [vpnpki.MemStore] that runs a hook after some calls, so that a test
// can stop a run at an exact point while another one goes on.
type hookStore struct {
	*vpnpki.MemStore

	afterList   func(prefix string, keys []string)
	afterExists func(key string, ok bool)
	afterCreate func(key string, err error)
	afterPut    func(key string)
}

func (h *hookStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := h.MemStore.List(ctx, prefix)
	if h.afterList != nil {
		h.afterList(prefix, keys)
	}

	return keys, err //nolint:wrapcheck // a test double.
}

func (h *hookStore) Exists(ctx context.Context, key string) (bool, error) {
	ok, err := h.MemStore.Exists(ctx, key)
	if h.afterExists != nil {
		h.afterExists(key, ok)
	}

	return ok, err //nolint:wrapcheck // a test double.
}

func (h *hookStore) Create(ctx context.Context, key string, data []byte) error {
	err := h.MemStore.Create(ctx, key, data)
	if h.afterCreate != nil {
		h.afterCreate(key, err)
	}

	return err //nolint:wrapcheck // a test double.
}

func (h *hookStore) Put(ctx context.Context, key string, data []byte) error {
	err := h.MemStore.Put(ctx, key, data)
	if h.afterPut != nil {
		h.afterPut(key)
	}

	return err //nolint:wrapcheck // a test double.
}

// pause returns a hook point that stops its run the first time it is reached, until resume is closed,
// and the channel that tells the test it was reached.
func pause(resume <-chan struct{}) (func(), <-chan struct{}) {
	reached := make(chan struct{}, 1)

	var once sync.Once

	return func() {
		once.Do(func() {
			reached <- struct{}{}
			<-resume
		})
	}, reached
}

// receive waits for a value of ch, and fails the test instead of hanging when the code under test never
// reaches the point that sends it. It orchestrates nothing, the channels do.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the other run never reached the expected point")

		var zero T

		return zero
	}
}

// fakeClock is the clock of a run that waits, which moves on only when the run sleeps.
type fakeClock struct {
	now    time.Time
	sleeps int
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps++
	c.now = c.now.Add(d)

	return nil
}

func (c *fakeClock) manager(s vpnpki.Store) *vpnpki.Manager {
	return &vpnpki.Manager{Store: s, Now: c.Now, Sleep: c.Sleep}
}

// requireOnePKI checks that the store holds one complete PKI and that every client bundle belongs to it.
func requireOnePKI(t *testing.T, s vpnpki.Store, bundles map[string]*vpnpki.ClientBundle) {
	t.Helper()

	ctx := t.Context()

	caCert, err := s.Get(ctx, vpnpki.KeyCACert)
	require.NoError(t, err)

	serverCert, err := s.Get(ctx, vpnpki.KeyServerCert)
	require.NoError(t, err)

	serverKey, err := s.Get(ctx, vpnpki.KeyServerKey)
	require.NoError(t, err)

	require.NoError(t, vpnpki.CheckIssued(caCert, serverCert, serverKey, ""))

	for name, b := range bundles {
		assert.Equal(t, caCert, b.CACert, name)
		require.NoError(t, vpnpki.CheckIssued(caCert, b.Cert, b.Key, name), name)
	}
}

// requireRefused checks that InitServerPKI fails on s without writing anything.
func requireRefused(t *testing.T, m *vpnpki.Manager, s vpnpki.Store, wait time.Duration) error {
	t.Helper()

	before := snapshot(t, s)

	_, err := m.InitServerPKI(t.Context(), wait)
	require.ErrorIs(t, err, vpnpki.ErrInconsistentPKI)
	assert.NotContains(t, err.Error(), "remove")
	assert.Equal(t, before, snapshot(t, s))

	return err //nolint:wrapcheck // the test reads it as it is.
}

func TestInitServerPKIFromScratch(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	m := vpnpki.Manager{Store: s}

	created, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.True(t, created)

	keys, err := s.List(t.Context(), vpnpki.ServerPrefix)
	require.NoError(t, err)
	assert.Equal(t, []string{
		vpnpki.KeyCRL, vpnpki.KeyCACert, vpnpki.KeyCAKey, vpnpki.KeyServerCert, vpnpki.KeyServerKey, vpnpki.KeyTAKey,
	}, keys)

	requireOnePKI(t, s, nil)

	// A second run reuses everything.
	before := snapshot(t, s)

	created, err = m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, before, snapshot(t, s))
}

func TestInitServerPKIKeepsFuryagentPKI(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	before := snapshot(t, s)

	m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

	created, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, before, snapshot(t, s))
}

// The sequence of the first review, where bob finds no CA, stops, alice creates the PKI and her
// profile, then bob goes on. Bob must use the CA of alice instead of writing his own.
func TestInitServerPKIRunThatLosesTheCA(t *testing.T) {
	t.Parallel()

	mem := vpnpki.NewMemStore()
	resume := make(chan struct{})
	stop, paused := pause(resume)

	bobStore := &hookStore{MemStore: mem, afterList: func(_ string, keys []string) {
		if len(keys) == 0 {
			stop()
		}
	}}

	type result struct {
		bundle *vpnpki.ClientBundle
		err    error
	}

	bobDone := make(chan result, 1)

	go func() {
		bob := vpnpki.Manager{Store: bobStore}

		if _, err := bob.InitServerPKI(t.Context(), vpnpki.InitWait); err != nil {
			bobDone <- result{err: err}

			return
		}

		b, err := bob.ClientMaterial(t.Context(), "bob")
		bobDone <- result{bundle: b, err: err}
	}()

	receive(t, paused)

	alice := vpnpki.Manager{Store: mem}

	created, err := alice.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.True(t, created)

	aliceBundle, err := alice.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)

	close(resume)

	r := receive(t, bobDone)
	require.NoError(t, r.err)

	requireOnePKI(t, mem, map[string]*vpnpki.ClientBundle{"alice": aliceBundle, "bob": r.bundle})
}

// Alice stops between ca.key and ca.crt. Bob finds the key alone, waits, and uses her CA once she ends.
func TestInitServerPKIWaitsForTheRunInProgress(t *testing.T) {
	t.Parallel()

	mem := vpnpki.NewMemStore()
	resume := make(chan struct{})
	stop, paused := pause(resume)
	aliceDone := make(chan error, 1)

	aliceStore := &hookStore{MemStore: mem, afterCreate: func(key string, err error) {
		if key == vpnpki.KeyCAKey && err == nil {
			stop()
		}
	}}

	go func() {
		alice := vpnpki.Manager{Store: aliceStore}
		_, err := alice.InitServerPKI(t.Context(), vpnpki.InitWait)
		aliceDone <- err
	}()

	receive(t, paused)

	sleeps := 0
	bob := vpnpki.Manager{Store: mem, Sleep: func(context.Context, time.Duration) error {
		sleeps++

		if sleeps == 1 {
			close(resume)
			require.NoError(t, receive(t, aliceDone))
		}

		return nil
	}}

	created, err := bob.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, 1, sleeps)

	bobBundle, err := bob.ClientMaterial(t.Context(), "bob")
	require.NoError(t, err)

	requireOnePKI(t, mem, map[string]*vpnpki.ClientBundle{"bob": bobBundle})
}

// Bob finds the CA and no CRL, and stops. Alice creates the CRL, the server pair and her profile. Bob
// then finds her certificate, and must see the CRL she created instead of refusing a missing one.
func TestInitServerPKICRLCreatedByAnotherRun(t *testing.T) {
	t.Parallel()

	mem := vpnpki.NewMemStore()
	caCert, caKey, err := vpnpki.NewCA(time.Now())
	require.NoError(t, err)
	require.NoError(t, mem.Put(t.Context(), vpnpki.KeyCAKey, caKey))
	require.NoError(t, mem.Put(t.Context(), vpnpki.KeyCACert, caCert))

	resume := make(chan struct{})
	stop, paused := pause(resume)
	bobDone := make(chan error, 1)

	bobStore := &hookStore{MemStore: mem, afterExists: func(key string, ok bool) {
		if key == vpnpki.KeyCRL && !ok {
			stop()
		}
	}}

	go func() {
		bob := vpnpki.Manager{Store: bobStore}
		_, err := bob.InitServerPKI(t.Context(), vpnpki.InitWait)
		bobDone <- err
	}()

	receive(t, paused)

	alice := vpnpki.Manager{Store: mem}

	_, err = alice.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)

	aliceBundle, err := alice.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)

	close(resume)
	require.NoError(t, receive(t, bobDone))

	requireOnePKI(t, mem, map[string]*vpnpki.ClientBundle{"alice": aliceBundle})
}

// A renewal stops between server.key and server.crt. A run that finds the pair that does not match
// waits for the renewal instead of writing a pair of its own.
func TestInitServerPKIWaitsForARenewal(t *testing.T) {
	t.Parallel()

	mem := furyagentStore(t)
	now := fixtureNow(t)
	resume := make(chan struct{})
	stop, paused := pause(resume)
	renewDone := make(chan error, 1)

	renewStore := &hookStore{MemStore: mem, afterPut: func(key string) {
		if key == vpnpki.KeyServerKey {
			stop()
		}
	}}

	go func() {
		renew := vpnpki.Manager{Store: renewStore, Now: func() time.Time { return now }}
		renewDone <- renew.RenewServer(t.Context())
	}()

	receive(t, paused)

	sleeps := 0
	m := vpnpki.Manager{Store: mem, Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) error {
		sleeps++

		if sleeps == 1 {
			close(resume)
			require.NoError(t, receive(t, renewDone))
		}

		return nil
	}}

	before := snapshot(t, mem)

	created, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, 1, sleeps)
	assert.Equal(t, before[vpnpki.KeyServerKey], snapshot(t, mem)[vpnpki.KeyServerKey])

	requireOnePKI(t, mem, nil)
}

// Two runs that find a server pair that does not match never write one each, which could leave the key
// of one with the certificate of the other. Both report it and leave the pair to an explicit renewal.
func TestInitServerPKIConcurrentServerRepair(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	require.NoError(t, s.Put(t.Context(), vpnpki.KeyServerKey, fixturePKI(t).BobKey))

	var wg sync.WaitGroup

	now := fixtureNow(t)
	errs := make([]error, 2)
	before := snapshot(t, s)

	for i := range errs {
		wg.Go(func() {
			clock := &fakeClock{now: now}
			_, errs[i] = clock.manager(s).InitServerPKI(t.Context(), 2*time.Second)
		})
	}

	wg.Wait()

	for _, err := range errs {
		require.ErrorIs(t, err, vpnpki.ErrInconsistentPKI)
		assert.Contains(t, err.Error(), "furyctl renew vpn-server-certificate with the same --bucket and --region")
	}

	assert.Equal(t, before, snapshot(t, s))
}

func TestInitServerPKIRefusesServerKeyAlone(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyServerCert, "lost/server.crt"))

	clock := &fakeClock{now: fixtureNow(t)}
	requireRefused(t, clock.manager(s), s, 2*time.Second)
	assert.Equal(t, 2, clock.sleeps)
}

// A CA key without its certificate may be a run in progress, so the run waits, then stops without
// writing and without suggesting to remove a key that may have signed every certificate of the PKI.
func TestInitServerPKIKeepsOrphanCAKey(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyCACert, "lost/ca.crt"))

	clock := &fakeClock{now: fixtureNow(t)}
	err := requireRefused(t, clock.manager(s), s, 3*time.Second)
	assert.Contains(t, err.Error(), "Restore "+vpnpki.KeyCACert)
	assert.Equal(t, 3, clock.sleeps)
}

// A CA lost while clients exist would be replaced by a new one that invalidates every profile.
func TestInitServerPKIRefusesMissingCAWithExistingClients(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyCACert, "lost/ca.crt"))
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyCAKey, "lost/ca.key"))

	clock := &fakeClock{now: fixtureNow(t)}
	requireRefused(t, clock.manager(s), s, vpnpki.InitWait)
	assert.Zero(t, clock.sleeps, "a lost CA is no run in progress")
}

func TestInitServerPKIRefusesMissingCAWithServerMaterial(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	require.NoError(t, s.Put(t.Context(), vpnpki.KeyTAKey, []byte("tls-auth key")))

	clock := &fakeClock{now: time.Now()}
	requireRefused(t, clock.manager(s), s, vpnpki.InitWait)
	assert.Zero(t, clock.sleeps)
}

func TestInitServerPKIStopsWhenTheWaitIsCancelled(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	require.NoError(t, s.Put(t.Context(), vpnpki.KeyCAKey, fixturePKI(t).CAKey))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	m := vpnpki.Manager{Store: s}

	_, err := m.InitServerPKI(ctx, vpnpki.InitWait)
	require.ErrorIs(t, err, context.Canceled)
}

func TestInitServerPKIRefusesCACertAlone(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	require.NoError(t, s.Put(t.Context(), vpnpki.KeyCACert, fixturePKI(t).CACert))

	clock := &fakeClock{now: fixtureNow(t)}
	requireRefused(t, clock.manager(s), s, vpnpki.InitWait)
	assert.Zero(t, clock.sleeps)
}

func TestHasPKI(t *testing.T) {
	t.Parallel()

	m := vpnpki.Manager{Store: vpnpki.NewMemStore()}

	ok, err := m.HasPKI(t.Context())
	require.NoError(t, err)
	assert.False(t, ok)

	// Client certificates alone are a damaged PKI, not a missing one.
	require.NoError(t, m.Store.Put(t.Context(), "pki/vpn-client/alice.crt", []byte("alice")))

	ok, err = m.HasPKI(t.Context())
	require.NoError(t, err)
	assert.True(t, ok)
}

// A tls-auth key lost while clients exist would be replaced by a new one that every existing profile
// fails, even though their certificates are still valid.
func TestInitServerPKIRefusesLostTAKeyWithClients(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyTAKey, "lost/ta.key"))

	clock := &fakeClock{now: fixtureNow(t)}
	err := requireRefused(t, clock.manager(s), s, vpnpki.InitWait)
	assert.Contains(t, err.Error(), "Restore its last version")
	assert.Zero(t, clock.sleeps)
}

// A first run interrupted before the tls-auth key, without any client yet, is completed.
func TestInitServerPKICompletesFirstRunWithoutTAKey(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	m := vpnpki.Manager{Store: s}

	_, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyTAKey, "lost/ta.key"))

	created, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	assert.True(t, created)

	ok, err := s.Exists(t.Context(), vpnpki.KeyTAKey)
	require.NoError(t, err)
	assert.True(t, ok)
}

// The recovery of a first run interrupted after server.key, which left no certificate. InitServerPKI
// refuses it, an explicit renewal issues a new pair, and then InitServerPKI accepts it.
func TestInitServerPKIRecoversServerKeyAloneWithRenewal(t *testing.T) {
	t.Parallel()

	s := vpnpki.NewMemStore()
	clock := &fakeClock{now: time.Now()}
	m := clock.manager(s)

	_, err := m.InitServerPKI(t.Context(), vpnpki.InitWait)
	require.NoError(t, err)
	require.NoError(t, s.Move(t.Context(), vpnpki.KeyServerCert, "lost/server.crt"))

	requireRefused(t, m, s, 2*time.Second)

	_, err = m.ServerNotAfter(t.Context())
	require.ErrorIs(t, err, vpnpki.ErrNotFound)
	require.NoError(t, m.RenewServer(t.Context()))

	created, err := m.InitServerPKI(t.Context(), 2*time.Second)
	require.NoError(t, err)
	assert.False(t, created)

	requireOnePKI(t, s, nil)
}

// An object that the checks find and that is lost before the writes is never created again, by
// either path. A new empty CRL would accept the revoked bob again, and a new tls-auth key would break
// every profile. The next command reports the loss instead.
func TestPreparePKINeverRecreatesAnObjectLostAfterTheCheck(t *testing.T) {
	t.Parallel()

	for _, key := range []string{vpnpki.KeyCRL, vpnpki.KeyTAKey} {
		for _, standalone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s standalone=%t", key, standalone), func(t *testing.T) {
				t.Parallel()

				mem := furyagentStore(t)

				var once sync.Once

				s := &hookStore{MemStore: mem, afterExists: func(k string, ok bool) {
					if k == key && ok {
						once.Do(func() { require.NoError(t, mem.Move(t.Context(), key, "lost/"+path.Base(key))) })
					}
				}}

				clock := &fakeClock{now: fixtureNow(t)}
				m := clock.manager(s)

				var err error
				if standalone {
					_, err = m.InitServerPKI(t.Context(), vpnpki.InitWait)
				} else {
					_, err = m.EnsureServerPKI(t.Context())
				}

				require.NoError(t, err)

				ok, err := mem.Exists(t.Context(), key)
				require.NoError(t, err)
				assert.False(t, ok, "recreated after it was lost")
			})
		}
	}
}

// With several objects lost at once, the check of the tls-auth key comes before the new server pair,
// so the refused PKI is left as it is.
func TestInitServerPKIChecksEverythingBeforeWriting(t *testing.T) {
	t.Parallel()

	s := furyagentStore(t)

	for _, key := range []string{vpnpki.KeyServerCert, vpnpki.KeyServerKey, vpnpki.KeyTAKey} {
		require.NoError(t, s.Move(t.Context(), key, "lost/"+path.Base(key)))
	}

	clock := &fakeClock{now: fixtureNow(t)}
	requireRefused(t, clock.manager(s), s, vpnpki.InitWait)
}

// On a complete PKI the CRL and the tls-auth key are read once each.
func TestPreparePKIReadsEachObjectOnce(t *testing.T) {
	t.Parallel()

	for _, standalone := range []bool{false, true} {
		reads := map[string]int{}
		s := &hookStore{MemStore: furyagentStore(t), afterExists: func(k string, _ bool) { reads[k]++ }}
		m := vpnpki.Manager{Store: s, Now: func() time.Time { return fixtureNow(t) }}

		var err error
		if standalone {
			_, err = m.InitServerPKI(t.Context(), vpnpki.InitWait)
		} else {
			_, err = m.EnsureServerPKI(t.Context())
		}

		require.NoError(t, err)
		assert.Equal(t, 1, reads[vpnpki.KeyCRL], "standalone=%t", standalone)
		assert.Equal(t, 1, reads[vpnpki.KeyTAKey], "standalone=%t", standalone)
	}
}
