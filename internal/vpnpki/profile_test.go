// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

// The servers the furyagent fixtures were generated with (see testdata/furyagent/README.md).
var fixtureServers = []vpnpki.Server{
	{Host: "203.0.113.10", Port: 1194},
	{Host: "203.0.113.11", Port: 1195},
}

// TestRenderProfileMatchesFuryagent compares RenderProfile with the profile furyagent 0.4.0 printed for
// alice. The golden file is that profile with the body of each embedded block replaced by a
// placeholder, and the test puts the generated material in its place.
func TestRenderProfileMatchesFuryagent(t *testing.T) {
	t.Parallel()

	golden, err := os.ReadFile("testdata/furyagent/alice.ovpn.golden")
	require.NoError(t, err)

	p := fixturePKI(t)
	bundle := &vpnpki.ClientBundle{CACert: p.CACert, Cert: p.Alice, Key: p.AliceKey, TAKey: p.TAKey}

	bodies := []struct{ placeholder, body string }{
		{"@@CA_CERTIFICATE@@", pemBody(t, bundle.CACert)},
		{"@@CLIENT_CERTIFICATE@@", pemBody(t, bundle.Cert)},
		{"@@CLIENT_KEY@@", pemBody(t, bundle.Key)},
		{"@@TLS_AUTH_KEY@@", pemBody(t, bundle.TAKey)},
	}

	want := string(golden)

	for _, b := range bodies {
		require.Equal(t, 1, strings.Count(want, b.placeholder), b.placeholder)

		want = strings.Replace(want, b.placeholder, b.body, 1)
	}

	got, err := vpnpki.RenderProfile(fixtureServers, bundle)
	require.NoError(t, err)

	// The comparison with the placeholders back in place shows a readable difference without the keys.
	redacted := string(got)

	for _, b := range bodies {
		redacted = strings.Replace(redacted, b.body, b.placeholder, 1)
	}

	assert.Equal(t, string(golden), redacted, "the profile must have the layout furyagent 0.4.0 printed")
	sameSecret(t, []byte(want), got, "the profile must be byte for byte the furyagent one with the generated material")
}

func TestRenderProfileDefaultsAndErrors(t *testing.T) {
	t.Parallel()

	b := &vpnpki.ClientBundle{CACert: []byte("ca\n"), Cert: []byte("cert\n"), Key: []byte("key\n"), TAKey: []byte("ta\n")}

	got, err := vpnpki.RenderProfile([]vpnpki.Server{{Host: "198.51.100.1"}}, b)
	require.NoError(t, err)
	assert.Contains(t, string(got), "\nremote 198.51.100.1 1194\n")

	_, err = vpnpki.RenderProfile(nil, b)
	require.ErrorIs(t, err, vpnpki.ErrNoServers)
}

func TestOpenVPNParsesProfile(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("openvpn"); err != nil {
		t.Skip("openvpn not installed")
	}

	m := vpnpki.Manager{Store: vpnpki.NewMemStore()}

	_, err := m.EnsureServerPKI(t.Context())
	require.NoError(t, err)

	b, err := m.ClientMaterial(t.Context(), "parse-check")
	require.NoError(t, err)

	profile, err := vpnpki.RenderProfile([]vpnpki.Server{{Host: "127.0.0.1", Port: 1}}, b)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "client.ovpn")
	require.NoError(t, os.WriteFile(path, profile, 0o600))

	// With no route to a server and no root privileges, openvpn stops after
	// parsing; option errors would show up as "Options error".
	cmd := exec.CommandContext(t.Context(), "openvpn", "--config", path, "--verb", "4", "--connect-retry-max", "1",
		"--connect-timeout", "1", "--dev", "null", "--route-noexec", "--ifconfig-noexec")
	// The connection is expected to fail, only the parsing is checked.
	out, _ := cmd.CombinedOutput()

	assert.NotContains(t, string(out), "Options error", string(out))
	assert.Contains(t, string(out), "OpenVPN 2.")
}

func TestWriteProfileReplacesMode(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "alice.ovpn")

	// An existing profile readable by everyone.
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o644))

	require.NoError(t, vpnpki.WriteProfile(path, []byte("new")))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, []byte("new"), data)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}
