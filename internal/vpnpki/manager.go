// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpnpki

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// Object keys, the same as furyagent 0.4.0.
const (
	ServerPrefix  = "pki/vpn/"
	ClientPrefix  = "pki/vpn-client/"
	RevokedPrefix = "pki/vpn-client/revoked/"

	KeyCACert     = ServerPrefix + "ca.crt"
	KeyCAKey      = ServerPrefix + "ca.key"
	KeyCRL        = ServerPrefix + "ca.crl"
	KeyServerCert = ServerPrefix + "server.crt"
	KeyServerKey  = ServerPrefix + "server.key"
	KeyTAKey      = ServerPrefix + "ta.key"

	certExt = ".crt"
	keyExt  = ".key"

	// ReuseMinValidity is how long an existing client certificate must still be
	// valid to be reused in a new profile; otherwise a new one is issued.
	ReuseMinValidity = 30 * 24 * time.Hour

	// InitWait is how long InitServerPKI waits for another run that is creating the same PKI.
	InitWait = 30 * time.Second
	// Every initPoll InitServerPKI checks again whether the other run is done.
	initPoll = time.Second

	// The common prefix of ServerPrefix and ClientPrefix, so that one listing gives the whole PKI. S3
	// lists consistently, and the AWS CLI splits only a PKI of more than 1000 objects into pages.
	pkiPrefix = "pki/vpn"
)

var (
	// ErrInconsistentPKI is returned when the CA certificate exists without its key, or the other way round.
	ErrInconsistentPKI = errors.New("inconsistent VPN PKI")
	// ErrClientNotFound is returned when a client has no active certificate.
	ErrClientNotFound = errors.New("VPN client not found")
	// ErrMissingCRL is returned when the CA exists without its revocation list.
	ErrMissingCRL = errors.New("the VPN revocation list is missing")
)

// ClientBundle is what a client profile needs, PEM encoded.
type ClientBundle struct {
	CACert []byte
	Cert   []byte
	Key    []byte
	TAKey  []byte
}

// ClientStatus describes a client certificate.
type ClientStatus struct {
	Name      string    `json:"name"`
	NotAfter  time.Time `json:"notAfter"`
	RevokedAt time.Time `json:"revokedAt,omitzero"`
	Expired   bool      `json:"expired"`
	Revoked   bool      `json:"revoked"`
}

// Manager manages the VPN PKI kept in a [Store].
type Manager struct {
	Store Store
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// Sleep waits for d or until ctx ends, between two checks of InitServerPKI. Nil means a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// EnsureServerPKI creates what is missing of the server side PKI, that is the CA,
// the CRL, the server certificate and the tls-auth key. The only object it
// overwrites is a server pair that does not match, which it repairs.
func (m *Manager) EnsureServerPKI(ctx context.Context) (bool, error) {
	return m.prepareServerPKI(ctx, false, time.Time{})
}

// InitServerPKI is EnsureServerPKI for a store that several runs of furyctl may initialise at the
// same time, as the bucket of a cluster made with the installer-eks modules without furyctl. It
// writes every missing object with [Store.Create], so that of two runs only the one that creates
// ca.key creates the CA, and the other one uses it.
//
// It never replaces nor repairs an object. A CA or a tls-auth key that is missing while the store
// holds client certificates is refused, since a new one would invalidate every existing profile, and
// so is a CA missing while the store holds any other object of the PKI. A CA key without its
// certificate, or a server pair that is incomplete or does not match, can be another run between two
// writes, so it checks again until wait has passed since the start, the time of the checks included,
// and then returns [ErrInconsistentPKI]. The objects it created before such an error, as a missing CRL,
// stay in the store.
func (m *Manager) InitServerPKI(ctx context.Context, wait time.Duration) (bool, error) {
	return m.prepareServerPKI(ctx, true, m.now().Add(wait))
}

// ClientMaterial returns what a profile for name needs, that is the CA
// certificate, the client certificate and key and the tls-auth key. An existing
// client certificate is reused when it is still valid for at least
// [ReuseMinValidity], signed by the CA, issued for name and stored with its key.
// Otherwise a new one is issued and stored, and the previous certificate of name
// is revoked first, so that a renewal never leaves two valid certificates for
// the same client.
func (m *Manager) ClientMaterial(ctx context.Context, name string) (*ClientBundle, error) {
	if err := ValidateClientName(name); err != nil {
		return nil, err
	}

	caCert, caKey, err := m.loadCA(ctx)
	if err != nil {
		return nil, err
	}

	taKey, err := m.get(ctx, KeyTAKey)
	if err != nil {
		return nil, err
	}

	cert, key, superseded, err := m.reusableClient(ctx, caCert, name)
	if err != nil {
		return nil, err
	}

	if cert == nil {
		if superseded != nil {
			if err := m.revokeSuperseded(ctx, caCert, caKey, superseded); err != nil {
				return nil, fmt.Errorf("error while revoking the previous certificate of %s: %w", name, err)
			}
		}

		cert, key, err = IssueClient(caCert, caKey, name, m.now())
		if err != nil {
			return nil, err
		}

		// The key first, as in EnsureServerPKI.
		if err := m.put(ctx, clientKey(name), key); err != nil {
			return nil, err
		}

		if err := m.put(ctx, clientCert(name), cert); err != nil {
			return nil, err
		}
	}

	return &ClientBundle{CACert: caCert, Cert: cert, Key: key, TAKey: taKey}, nil
}

// RevokeClient adds the certificate of name to the CRL, then moves it under
// the revoked prefix. The client key stays where it is, as with furyagent.
func (m *Manager) RevokeClient(ctx context.Context, name string) error {
	if err := ValidateClientName(name); err != nil {
		return err
	}

	cert, err := m.Store.Get(ctx, clientCert(name))
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrClientNotFound, name)
	}

	if err != nil {
		return fmt.Errorf("error while reading %s: %w", clientCert(name), err)
	}

	caCert, caKey, err := m.loadCA(ctx)
	if err != nil {
		return err
	}

	crl, err := m.get(ctx, KeyCRL)
	if err != nil {
		return err
	}

	newCRL, err := Revoke(caCert, caKey, crl, cert, m.now())
	if err != nil {
		return err
	}

	// The CRL goes first, because the certificate must never be out of the active list while still
	// accepted.
	if err := m.put(ctx, KeyCRL, newCRL); err != nil {
		return err
	}

	if err := m.Store.Move(ctx, clientCert(name), RevokedPrefix+name+certExt); err != nil {
		return fmt.Errorf("error while moving the certificate of %s to %s: %w", name, RevokedPrefix, err)
	}

	return nil
}

// ListClients returns the status of every active and revoked client certificate, sorted by name.
func (m *Manager) ListClients(ctx context.Context) ([]ClientStatus, error) {
	keys, err := m.Store.List(ctx, ClientPrefix)
	if err != nil {
		return nil, fmt.Errorf("error while listing %s: %w", ClientPrefix, err)
	}

	crlData, err := m.get(ctx, KeyCRL)
	if err != nil {
		return nil, err
	}

	crl, err := ParseCRL(crlData)
	if err != nil {
		return nil, err
	}

	revokedAt := map[string]time.Time{}
	for _, e := range crl.RevokedCertificateEntries {
		revokedAt[e.SerialNumber.String()] = e.RevocationTime
	}

	now := m.now()
	statuses := []ClientStatus{}

	for _, k := range keys {
		if !isClientCertKey(k) {
			continue
		}

		data, err := m.get(ctx, k)
		if err != nil {
			return nil, err
		}

		cert, err := ParseCert(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}

		at, revoked := revokedAt[cert.SerialNumber.String()]

		statuses = append(statuses, ClientStatus{
			Name:      strings.TrimSuffix(path.Base(k), certExt),
			NotAfter:  cert.NotAfter,
			Expired:   now.After(cert.NotAfter),
			Revoked:   revoked,
			RevokedAt: at,
		})
	}

	slices.SortStableFunc(statuses, func(a, b ClientStatus) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}

		// Active before revoked, for the same name.
		switch {
		case a.Revoked == b.Revoked:
			return 0
		case b.Revoked:
			return -1
		default:
			return 1
		}
	})

	return statuses, nil
}

// RenewServer issues a new server certificate and key, replacing the current ones.
func (m *Manager) RenewServer(ctx context.Context) error {
	caCert, caKey, err := m.loadCA(ctx)
	if err != nil {
		return err
	}

	cert, key, err := IssueServer(caCert, caKey, m.now())
	if err != nil {
		return err
	}

	if err := m.put(ctx, KeyServerKey, key); err != nil {
		return err
	}

	return m.put(ctx, KeyServerCert, cert)
}

// ServerNotAfter returns the expiry of the server certificate.
func (m *Manager) ServerNotAfter(ctx context.Context) (time.Time, error) {
	data, err := m.get(ctx, KeyServerCert)
	if err != nil {
		return time.Time{}, err
	}

	cert, err := ParseCert(data)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", KeyServerCert, err)
	}

	return cert.NotAfter, nil
}

// HasPKI tells whether the store holds any object of the VPN PKI. A PKI that lost some objects still
// counts, so that the commands on it report what is missing instead of offering to create a new one.
func (m *Manager) HasPKI(ctx context.Context) (bool, error) {
	keys, err := m.Store.List(ctx, pkiPrefix)
	if err != nil {
		return false, fmt.Errorf("error while listing %s: %w", pkiPrefix, err)
	}

	return len(keys) > 0, nil
}

// prepareServerPKI is EnsureServerPKI, and InitServerPKI when standalone, with deadline as the end of its
// wait. Standalone selects the conditional writes, the checks against a lost CA or tls-auth key and the
// wait for another run instead of the repair of the server pair.
//
//nolint:revive // standalone selects the behaviour of InitServerPKI, documented above.
func (m *Manager) prepareServerPKI(ctx context.Context, standalone bool, deadline time.Time) (bool, error) {
	newCA, err := m.ensureCA(ctx, standalone, deadline)
	if err != nil {
		return false, err
	}

	caCert, caKey, err := m.loadCA(ctx)
	if err != nil {
		return false, err
	}

	// A lost CRL or tls-auth key is checked before any of the remaining server side objects is created,
	// so that a refused PKI gets nothing more than ensureCA wrote. A CA that already existed may have
	// revoked clients, so its list must never be replaced by a new empty one that accepts
	// them again. A standalone run keeps the tls-auth key of the existing profiles in the same way.
	var lostCRL, lostTA error
	if !newCA {
		lostCRL = ErrMissingCRL
	}

	if standalone {
		lostTA = ErrInconsistentPKI
	}

	crlMissing, err := m.missing(ctx, KeyCRL, lostCRL, "an empty list would accept the revoked ones again")
	if err != nil {
		return false, err
	}

	taMissing, err := m.missing(ctx, KeyTAKey, lostTA,
		"a new key would make every existing profile fail the tls-auth check")
	if err != nil {
		return false, err
	}

	// The writes go by the checks above and never read an object again, so one lost after its check is
	// never created blindly.
	var crlCreated, taCreated bool

	if crlMissing {
		crl, err := Revoke(caCert, caKey, nil, nil, m.now())
		if err != nil {
			return false, err
		}

		if crlCreated, err = m.writeObject(ctx, standalone, KeyCRL, crl); err != nil {
			return false, err
		}
	}

	var serverCreated bool

	if standalone {
		serverCreated, err = m.awaitServerCert(ctx, caCert, caKey, deadline)
	} else {
		serverCreated, err = m.ensureServerCert(ctx, caCert, caKey)
	}

	if err != nil {
		return false, err
	}

	if taMissing {
		ta, err := NewTAKey()
		if err != nil {
			return false, err
		}

		if taCreated, err = m.writeObject(ctx, standalone, KeyTAKey, ta); err != nil {
			return false, err
		}
	}

	return newCA || crlCreated || serverCreated || taCreated, nil
}

// ensureCA creates the CA when the store has none, and tells whether this run created it.
func (m *Manager) ensureCA(ctx context.Context, standalone bool, deadline time.Time) (bool, error) {
	for {
		keys, err := m.caKeys(ctx, standalone)
		if err != nil {
			return false, err
		}

		hasCert := slices.Contains(keys, KeyCACert)
		hasKey := slices.Contains(keys, KeyCAKey)

		switch {
		case hasCert && hasKey:
			return false, nil

		case hasCert || (hasKey && !standalone):
			return false, fmt.Errorf("%w: %s and %s must both exist or both be missing", ErrInconsistentPKI, KeyCACert, KeyCAKey)

		case hasKey:
			// The key without the certificate, as another run leaves it between the two writes.
			over, err := m.waitFor(ctx, deadline)
			if err != nil {
				return false, err
			}

			if over {
				return false, fmt.Errorf("%w, %s exists without %s and no other furyctl completed it in time. "+
					"Restore %s from the versioning of the bucket", ErrInconsistentPKI, KeyCAKey, KeyCACert, KeyCACert)
			}

			continue

		case standalone && len(keys) > 0:
			// The other objects come only after the CA, so this is no run in progress but a CA that was lost.
			return false, fmt.Errorf("%w, the CA is missing while the bucket holds other objects of the VPN PKI, "+
				"such as %s, and a new CA would invalidate them. Restore %s and %s from the versioning of the bucket",
				ErrInconsistentPKI, keys[0], KeyCACert, KeyCAKey)

		default:
			created, err := m.createCA(ctx, standalone)
			if err != nil || created {
				return created, err
			}
		}
	}
}

// caKeys returns the objects that ensureCA decides on. A standalone run lists the whole PKI in one call,
// so that the other objects show a lost CA, while EnsureServerPKI checks only the two CA objects.
//
//nolint:revive // standalone selects the behaviour of InitServerPKI.
func (m *Manager) caKeys(ctx context.Context, standalone bool) ([]string, error) {
	if standalone {
		keys, err := m.Store.List(ctx, pkiPrefix)
		if err != nil {
			return nil, fmt.Errorf("error while listing %s: %w", pkiPrefix, err)
		}

		return keys, nil
	}

	keys := []string{}

	for _, key := range []string{KeyCACert, KeyCAKey} {
		ok, err := m.Store.Exists(ctx, key)
		if err != nil {
			return nil, wrapExists(key, err)
		}

		if ok {
			keys = append(keys, key)
		}
	}

	return keys, nil
}

// createCA writes a new CA and tells whether it did. The key goes first, so a run that stops halfway
// never leaves a CA certificate without its key. In a standalone run the key also decides which run creates
// the CA, and a run that finds it there already writes nothing.
func (m *Manager) createCA(ctx context.Context, standalone bool) (bool, error) {
	caCert, caKey, err := NewCA(m.now())
	if err != nil {
		return false, err
	}

	created, err := m.writeObject(ctx, standalone, KeyCAKey, caKey)
	if err != nil || !created {
		return false, err
	}

	created, err = m.writeObject(ctx, standalone, KeyCACert, caCert)
	if err != nil {
		return false, err
	}

	if !created {
		return false, fmt.Errorf("%w, %s appeared while this run was creating the CA", ErrInconsistentPKI, KeyCACert)
	}

	return true, nil
}

// awaitServerCert creates the server pair when the store has none, and never replaces one. A pair that
// is incomplete or does not match is checked again until deadline, since another run may be between
// its two writes, as the creation of the PKI and furyctl renew vpn-server-certificate are.
func (m *Manager) awaitServerCert(ctx context.Context, caCert, caKey []byte, deadline time.Time) (bool, error) {
	for {
		hasCert, err := m.Store.Exists(ctx, KeyServerCert)
		if err != nil {
			return false, wrapExists(KeyServerCert, err)
		}

		hasKey, err := m.Store.Exists(ctx, KeyServerKey)
		if err != nil {
			return false, wrapExists(KeyServerKey, err)
		}

		if !hasCert && !hasKey {
			cert, key, err := IssueServer(caCert, caKey, m.now())
			if err != nil {
				return false, err
			}

			created, err := m.writeObject(ctx, true, KeyServerKey, key)
			if err == nil && created {
				created, err = m.writeObject(ctx, true, KeyServerCert, cert)
			}

			if err != nil || created {
				return created, err
			}

			// Another run wrote first, and its pair is checked from the start.
			continue
		}

		if hasCert && hasKey {
			ok, err := m.serverPairMatches(ctx, caCert)
			if err != nil || ok {
				return false, err
			}
		}

		over, err := m.waitFor(ctx, deadline)
		if err != nil {
			return false, err
		}

		if over {
			return false, fmt.Errorf("%w, %s and %s are not a pair of the CA and no other furyctl completed them "+
				"in time. furyctl renew vpn-server-certificate with the same --bucket and --region issues a new pair",
				ErrInconsistentPKI, KeyServerCert, KeyServerKey)
		}
	}
}

// writeObject writes a new object and tells whether it did. A standalone run writes it only when it does
// not exist, and leaves the one that another run wrote first.
//
//nolint:revive // standalone selects the conditional write of InitServerPKI.
func (m *Manager) writeObject(ctx context.Context, standalone bool, key string, data []byte) (bool, error) {
	if !standalone {
		err := m.put(ctx, key, data)

		return err == nil, err
	}

	err := m.Store.Create(ctx, key, data)
	if errors.Is(err, ErrExists) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("error while creating %s: %w", key, err)
	}

	return true, nil
}

// waitFor waits before the next check of a standalone run, and tells when deadline has passed instead.
func (m *Manager) waitFor(ctx context.Context, deadline time.Time) (bool, error) {
	if !m.now().Before(deadline) {
		return true, nil
	}

	if m.Sleep != nil {
		return false, m.Sleep(ctx, initPoll)
	}

	t := time.NewTimer(initPoll)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return false, fmt.Errorf("error while waiting for the VPN PKI: %w", ctx.Err())
	case <-t.C:
		return false, nil
	}
}

// missing tells whether key is missing and may be created. When lost is set, a key missing while the
// store holds client certificates, which only a PKI that had key can have, is refused with an error
// that wraps lost, and why tells what a new object would do. Without any client it is a first run
// interrupted before key, which may create it.
func (m *Manager) missing(ctx context.Context, key string, lost error, why string) (bool, error) {
	ok, err := m.Store.Exists(ctx, key)
	if err != nil || ok {
		return false, wrapExists(key, err)
	}

	if lost == nil {
		return true, nil
	}

	clients, err := m.Store.List(ctx, ClientPrefix)
	if err != nil {
		return false, fmt.Errorf("error while listing %s: %w", ClientPrefix, err)
	}

	if len(clients) == 0 {
		return true, nil
	}

	// Another run may have created it between the two reads above.
	ok, err = m.Store.Exists(ctx, key)
	if err != nil || ok {
		return false, wrapExists(key, err)
	}

	return false, fmt.Errorf("%w, %s does not exist while the CA has client certificates, and %s. "+
		"Restore its last version from the versioning of the bucket", lost, key, why)
}

func (m *Manager) ensureServerCert(ctx context.Context, caCert, caKey []byte) (bool, error) {
	hasCert, err := m.Store.Exists(ctx, KeyServerCert)
	if err != nil {
		return false, wrapExists(KeyServerCert, err)
	}

	hasKey, err := m.Store.Exists(ctx, KeyServerKey)
	if err != nil {
		return false, wrapExists(KeyServerKey, err)
	}

	// A renewal interrupted between the key and the certificate leaves a pair that does not
	// match, which the VPN instances refuse to install. Issuing a new pair repairs it.
	if hasCert && hasKey {
		ok, err := m.serverPairMatches(ctx, caCert)
		if err != nil || ok {
			return false, err
		}
	}

	// The pair is missing, incomplete or unusable, so a new one is issued.
	cert, key, err := IssueServer(caCert, caKey, m.now())
	if err != nil {
		return false, err
	}

	if err := m.put(ctx, KeyServerKey, key); err != nil {
		return false, err
	}

	return true, m.put(ctx, KeyServerCert, cert)
}

// serverPairMatches tells whether the stored server certificate and key are a pair that the CA signed.
func (m *Manager) serverPairMatches(ctx context.Context, caCert []byte) (bool, error) {
	cert, err := m.get(ctx, KeyServerCert)
	if err != nil {
		return false, err
	}

	key, err := m.get(ctx, KeyServerKey)
	if err != nil {
		return false, err
	}

	return CheckIssued(caCert, cert, key, "") == nil, nil
}

// reusableClient returns the stored certificate and key of name when they can go in a new profile.
// Otherwise it returns no pair and, when the stored certificate is still accepted by the VPN server
// for name, that certificate as superseded, to be revoked before a new one is issued.
func (m *Manager) reusableClient(ctx context.Context, caCert []byte, name string) ([]byte, []byte, []byte, error) {
	cert, err := m.Store.Get(ctx, clientCert(name))
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil, nil
	}

	if err != nil {
		return nil, nil, nil, fmt.Errorf("error while reading %s: %w", clientCert(name), err)
	}

	parsed, err := ParseCert(cert)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", clientCert(name), err)
	}

	// A revocation interrupted between the CRL update and the move leaves a
	// revoked certificate among the active ones, which must never be handed out again.
	revoked, err := m.isRevoked(ctx, caCert, parsed)
	if err != nil || revoked {
		return nil, nil, nil, err
	}

	key, err := m.Store.Get(ctx, clientKey(name))
	if errors.Is(err, ErrNotFound) {
		return nil, nil, cert, nil
	}

	if err != nil {
		return nil, nil, nil, fmt.Errorf("error while reading %s: %w", clientKey(name), err)
	}

	if err := CheckIssued(caCert, cert, key, name); err != nil {
		return nil, nil, supersededBy(err, cert), nil
	}

	if parsed.NotAfter.Sub(m.now()) < ReuseMinValidity {
		return nil, nil, cert, nil
	}

	return cert, key, nil, nil
}

// supersededBy returns the certificate to revoke when CheckIssued refused a stored pair with err.
// A certificate that the CA did not sign, or that belongs to another name, is not accepted by the
// VPN server for this client, so there is nothing to revoke. A key that does not match, as an
// interrupted renewal leaves it, keeps the certificate valid, so that one is revoked.
func supersededBy(err error, cert []byte) []byte {
	if errors.Is(err, ErrNotIssuedByCA) || errors.Is(err, ErrWrongIdentity) {
		return nil
	}

	return cert
}

// isRevoked tells whether cert is in the revocation list, after checking that the CA signed the list.
func (m *Manager) isRevoked(ctx context.Context, caCert []byte, cert *x509.Certificate) (bool, error) {
	crl, err := m.loadCRL(ctx, caCert)
	if err != nil {
		return false, err
	}

	for _, e := range crl.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(cert.SerialNumber) == 0 {
			return true, nil
		}
	}

	return false, nil
}

// revokeSuperseded adds a certificate that a new one replaces to the revocation list. An expired
// certificate is already refused by the VPN server and does not need it.
func (m *Manager) revokeSuperseded(ctx context.Context, caCert, caKey, cert []byte) error {
	parsed, err := ParseCert(cert)
	if err != nil {
		return err
	}

	if m.now().After(parsed.NotAfter) {
		return nil
	}

	crl, err := m.get(ctx, KeyCRL)
	if err != nil {
		return err
	}

	newCRL, err := Revoke(caCert, caKey, crl, cert, m.now())
	if err != nil {
		return err
	}

	if bytes.Equal(newCRL, crl) {
		return nil
	}

	return m.put(ctx, KeyCRL, newCRL)
}

func (m *Manager) loadCRL(ctx context.Context, caCert []byte) (*x509.RevocationList, error) {
	data, err := m.get(ctx, KeyCRL)
	if err != nil {
		return nil, err
	}

	crl, err := ParseCRL(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", KeyCRL, err)
	}

	ca, err := ParseCert(caCert)
	if err != nil {
		return nil, fmt.Errorf("CA certificate: %w", err)
	}

	if err := crl.CheckSignatureFrom(ca); err != nil {
		return nil, fmt.Errorf("%s is not signed by the CA: %w", KeyCRL, err)
	}

	return crl, nil
}

// loadCA returns the CA certificate and key, refusing an expired CA that would only sign certificates
// the VPN server rejects.
func (m *Manager) loadCA(ctx context.Context) ([]byte, []byte, error) {
	caCert, err := m.get(ctx, KeyCACert)
	if err != nil {
		return nil, nil, err
	}

	ca, err := ParseCert(caCert)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", KeyCACert, err)
	}

	if m.now().After(ca.NotAfter) {
		return nil, nil, fmt.Errorf("%w on %s", ErrCAExpired, ca.NotAfter.Format(time.DateOnly))
	}

	caKey, err := m.get(ctx, KeyCAKey)
	if err != nil {
		return nil, nil, err
	}

	return caCert, caKey, nil
}

func (m *Manager) get(ctx context.Context, key string) ([]byte, error) {
	data, err := m.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("error while reading %s: %w", key, err)
	}

	return data, nil
}

func (m *Manager) put(ctx context.Context, key string, data []byte) error {
	if err := m.Store.Put(ctx, key, data); err != nil {
		return fmt.Errorf("error while writing %s: %w", key, err)
	}

	return nil
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}

	return time.Now()
}

func wrapExists(key string, err error) error {
	if err != nil {
		return fmt.Errorf("error while checking %s: %w", key, err)
	}

	return nil
}

func isClientCertKey(key string) bool {
	if !strings.HasSuffix(key, certExt) {
		return false
	}

	rest := strings.TrimPrefix(key, ClientPrefix)
	if rest == key {
		return false
	}

	// Active certificates are pki/vpn-client/<name>.crt and revoked ones are
	// pki/vpn-client/revoked/<name>.crt.
	return !strings.Contains(rest, "/") || strings.HasPrefix(key, RevokedPrefix) && !strings.Contains(
		strings.TrimPrefix(key, RevokedPrefix), "/")
}

func clientCert(name string) string {
	return ClientPrefix + name + certExt
}

func clientKey(name string) string {
	return ClientPrefix + name + keyExt
}
