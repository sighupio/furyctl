// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpn_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/private"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/vpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

var errNoState = errors.New("no state backend")

// fakeState answers `tofu state pull` with a canned raw state.
type fakeState struct {
	pull  string
	err   error
	calls int
}

func (f *fakeState) StatePull() (string, error) {
	f.calls++

	return f.pull, f.err
}

// rawState is the raw state of a cluster with two VPN instances, as `tofu state pull` prints it. It
// has the "vpc" attribute that AWS provider v6 removed from aws_eip, and the NAT EIPs of the VPC
// module, which are not VPN servers.
const rawState = `{
  "version": 4,
  "terraform_version": "1.10.0",
  "resources": [
    {
      "module": "module.vpc[0].module.vpc",
      "mode": "managed",
      "type": "aws_eip",
      "name": "nat",
      "instances": [{"index_key": 0, "attributes": {"public_ip": "198.51.100.1", "vpc": true}}]
    },
    {
      "module": "module.vpn[0]",
      "mode": "data",
      "type": "aws_eip",
      "name": "vpn",
      "instances": [{"index_key": 0, "attributes": {"public_ip": "198.51.100.2"}}]
    },
    {
      "module": "module.vpn[0]",
      "mode": "managed",
      "type": "aws_eip",
      "name": "vpn",
      "instances": [
        {"index_key": 1, "attributes": {"domain": "vpc", "public_ip": "203.0.113.11", "vpc": true}},
        {"index_key": 0, "attributes": {"domain": "vpc", "public_ip": "203.0.113.10", "vpc": true}}
      ]
    },
    {
      "module": "module.vpn[0]",
      "mode": "managed",
      "type": "aws_s3_bucket",
      "name": "furyagent",
      "instances": [{"attributes": {"arn": "arn:aws:s3:::fury-vpn-bucket-123", "bucket": "fury-vpn-bucket-123"}}]
    }
  ]
}`

func clusterState() *fakeState {
	return &fakeState{pull: rawState}
}

func TestServers(t *testing.T) {
	t.Parallel()

	port := private.TypesTcpPort(1195)

	testCases := []struct {
		desc string
		cfg  *private.SpecInfrastructureVpn
		want []vpnpki.Server
	}{
		{
			desc: "defaults to one instance on port 1194",
			cfg:  &private.SpecInfrastructureVpn{},
			want: []vpnpki.Server{{Host: "203.0.113.10", Port: 1194}},
		},
		{
			desc: "two instances in order, custom port",
			cfg:  &private.SpecInfrastructureVpn{Instances: new(2), Port: &port},
			want: []vpnpki.Server{{Host: "203.0.113.10", Port: 1195}, {Host: "203.0.113.11", Port: 1195}},
		},
	}

	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			t.Parallel()

			state := clusterState()

			got, err := vpn.Servers(state, tC.cfg)
			require.NoError(t, err)
			assert.Equal(t, tC.want, got)
			assert.Equal(t, 1, state.calls, "one read of the raw state")
		})
	}
}

func TestServersErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		desc    string
		state   *fakeState
		wantErr error
	}{
		{desc: "more instances than in the state", state: clusterState(), wantErr: vpn.ErrVPNServerNotFound},
		{desc: "empty state", state: &fakeState{}, wantErr: vpn.ErrVPNServerNotFound},
		{desc: "no state backend", state: &fakeState{err: errNoState}, wantErr: errNoState},
	}

	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			t.Parallel()

			_, err := vpn.Servers(tC.state, &private.SpecInfrastructureVpn{Instances: new(3)})
			require.ErrorIs(t, err, tC.wantErr)
		})
	}

	_, err := vpn.Servers(&fakeState{pull: "not json"}, nil)
	require.ErrorContains(t, err, "error parsing the infrastructure state")
}

func TestBucketName(t *testing.T) {
	t.Parallel()

	state := clusterState()
	got, err := vpn.BucketName(state)
	require.NoError(t, err)
	assert.Equal(t, "fury-vpn-bucket-123", got)

	_, err = vpn.BucketName(&fakeState{})
	require.ErrorIs(t, err, vpn.ErrVPNBucketNotFound)

	_, err = vpn.BucketName(&fakeState{err: errNoState})
	require.ErrorIs(t, err, errNoState)
}

// recordingAWS records the arguments of each aws s3api call and answers with an empty listing.
type recordingAWS struct {
	calls [][]string
}

func (r *recordingAWS) S3Api(_ bool, params ...string) (string, error) {
	r.calls = append(r.calls, params)

	return "{}", nil
}

func (r *recordingAWS) S3ApiProbe(params ...string) (string, error) {
	return r.S3Api(false, params...)
}

func TestNewNativeManager(t *testing.T) {
	t.Parallel()

	// The bucket and the servers come from the same copy of the state, downloaded once, so the bucket
	// always belongs to the same infrastructure as the servers.
	state := clusterState()
	aws := &recordingAWS{}

	manager, servers, err := vpn.NewNativeManager(context.Background(), vpn.NativeParams{
		State:  state,
		Region: "eu-west-1",
		AWS:    aws,
		Vpn:    &private.SpecInfrastructureVpn{Instances: new(2)},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, state.calls)
	assert.Equal(t, []vpnpki.Server{
		{Host: "203.0.113.10", Port: vpn.DefaultPort},
		{Host: "203.0.113.11", Port: vpn.DefaultPort},
	}, servers)

	_, err = manager.Store.Exists(context.Background(), "pki/vpn/ca.crt")
	require.NoError(t, err)
	require.NotEmpty(t, aws.calls)
	assert.Contains(t, aws.calls[0], "fury-vpn-bucket-123")

	_, _, err = vpn.NewNativeManager(context.Background(), vpn.NativeParams{State: &fakeState{}, AWS: aws})
	require.ErrorIs(t, err, vpn.ErrVPNBucketNotFound)

	_, _, err = vpn.NewNativeManager(context.Background(), vpn.NativeParams{State: &fakeState{err: errNoState}, AWS: aws})
	require.ErrorIs(t, err, errNoState)
}

// nativeConnector returns a connector in native mode (no furyagent version) working in a temp dir.
func nativeConnector(t *testing.T, store vpnpki.Store) (*vpn.Connector, string) {
	t.Helper()

	dir := t.TempDir()
	certDir := filepath.Join(dir, "secrets")
	require.NoError(t, os.MkdirAll(certDir, 0o700))
	t.Chdir(dir)

	c, err := vpn.NewConnector("mycluster", certDir, "/nonexistent/bin", "", false, true,
		&private.SpecInfrastructureVpn{Instances: new(2)})
	require.NoError(t, err)
	require.True(t, c.IsNative())

	servers, err := vpn.Servers(clusterState(), &private.SpecInfrastructureVpn{Instances: new(2)})
	require.NoError(t, err)

	c.SetNativeSource(func(context.Context) (*vpnpki.Manager, []vpnpki.Server, error) {
		return &vpnpki.Manager{Store: store}, servers, nil
	})

	return c, dir
}

//nolint:paralleltest // t.Chdir: the connector copies the profile to the working directory.
func TestGenerateCertificatesNative(t *testing.T) {
	store := vpnpki.NewMemStore()
	c, dir := nativeConnector(t, store)

	// The furyagent binary does not exist, so any call to it would fail the test.
	require.NoError(t, c.GenerateCertificates())

	profile, err := os.ReadFile(filepath.Join(dir, "secrets", "mycluster.ovpn"))
	require.NoError(t, err)

	copied, err := os.ReadFile(filepath.Join(dir, "mycluster.ovpn"))
	require.NoError(t, err)
	// The profiles hold a private key, so a failure must not print them.
	assert.True(t, bytes.Equal(profile, copied), "the profile is copied to the working directory")

	// The profile is exactly what RenderProfile gives for the cluster's client.
	m := vpnpki.Manager{Store: store}
	bundle, err := m.ClientMaterial(t.Context(), "mycluster")
	require.NoError(t, err)

	want, err := vpnpki.RenderProfile([]vpnpki.Server{
		{Host: "203.0.113.10", Port: 1194}, {Host: "203.0.113.11", Port: 1194},
	}, bundle)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(want, profile), "the profile is the one RenderProfile gives")

	// The server PKI is in the bucket.
	keys, err := store.List(t.Context(), vpnpki.ServerPrefix)
	require.NoError(t, err)
	assert.Len(t, keys, 6)

	// An existing profile is left alone, as with furyagent.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secrets", "mycluster.ovpn"), []byte("mine"), 0o600))
	require.NoError(t, c.GenerateCertificates())

	kept, err := os.ReadFile(filepath.Join(dir, "secrets", "mycluster.ovpn"))
	require.NoError(t, err)
	assert.Equal(t, "mine", string(kept))
}

//nolint:paralleltest // t.Chdir.
func TestGenerateCertificatesNativeKeepsFuryagentPKI(t *testing.T) {
	// A cluster created with furyagent already has its PKI and its client "mycluster" in the bucket.
	store := vpnpki.NewMemStore()
	m := vpnpki.Manager{Store: store}

	_, err := m.EnsureServerPKI(t.Context())
	require.NoError(t, err)

	before, err := m.ClientMaterial(t.Context(), "mycluster")
	require.NoError(t, err)

	c, dir := nativeConnector(t, store)
	require.NoError(t, c.GenerateCertificates())

	profile, err := os.ReadFile(filepath.Join(dir, "secrets", "mycluster.ovpn"))
	require.NoError(t, err)
	assert.True(t, bytes.Contains(profile, before.Cert), "the existing client certificate is reused")
}

func TestGenerateCertificatesNativeWithoutSource(t *testing.T) {
	t.Chdir(t.TempDir())

	c, err := vpn.NewConnector("mycluster", t.TempDir(), "/nonexistent/bin", "", false, true, nil)
	require.NoError(t, err)

	require.ErrorIs(t, c.GenerateCertificates(), vpn.ErrNativeSourceNotSet)
}

func TestConnectorGate(t *testing.T) {
	t.Parallel()

	c, err := vpn.NewConnector("mycluster", t.TempDir(), "/bin", "0.4.0", false, true, nil)
	require.NoError(t, err)
	assert.False(t, c.IsNative(), "a pinned furyagent keeps the furyagent flow")

	c, err = vpn.NewConnector("mycluster", t.TempDir(), "/bin", "", false, true, nil)
	require.NoError(t, err)
	assert.True(t, c.IsNative())
}

//nolint:paralleltest // t.Chdir and the global logger.
func TestGenerateCertificatesWarnsOnServerExpiry(t *testing.T) {
	hook := logtest.NewGlobal()
	defer hook.Reset()

	// A server certificate issued 340 days ago expires in 25 days.
	store := vpnpki.NewMemStore()
	old := vpnpki.Manager{Store: store, Now: func() time.Time { return time.Now().Add(-340 * 24 * time.Hour) }}
	_, err := old.EnsureServerPKI(t.Context())
	require.NoError(t, err)

	c, _ := nativeConnector(t, store)
	require.NoError(t, c.GenerateCertificates())

	warned := false

	for _, e := range hook.AllEntries() {
		if e.Level == logrus.WarnLevel && strings.Contains(e.Message, "furyctl renew vpn-server-certificate") {
			warned = true
		}
	}

	assert.True(t, warned, "a warning must point to the renew command")

	// A fresh certificate gives no warning.
	hook.Reset()

	c, _ = nativeConnector(t, vpnpki.NewMemStore())
	require.NoError(t, c.GenerateCertificates())

	for _, e := range hook.AllEntries() {
		assert.NotEqual(t, logrus.WarnLevel, e.Level, e.Message)
	}
}
