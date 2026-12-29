// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package create //nolint:testpackage // exercises the unexported parseServers.

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

func TestParseServers(t *testing.T) {
	t.Parallel()

	got, err := parseServers([]string{"203.0.113.10", "203.0.113.11:1195", "2001:db8::1", "[2001:db8::2]:1195"})
	require.NoError(t, err)
	require.Equal(t, []vpnpki.Server{
		{Host: "203.0.113.10", Port: vpnpki.DefaultPort},
		{Host: "203.0.113.11", Port: 1195},
		{Host: "2001:db8::1", Port: vpnpki.DefaultPort},
		{Host: "2001:db8::2", Port: 1195},
	}, got)

	_, err = parseServers(nil)
	require.ErrorIs(t, err, ErrInvalidServer)

	for _, v := range []string{
		"",
		":1194",
		"999.999.999.999",
		"vpn.example.com",
		"-vpn.example.com",
		"vpn..example.com",
		"203.0.113.10:0",
		"203.0.113.10:65536",
		"203.0.113.10:abc",
		"203.0.113.10 1194",
		"203.0.113.10\nremote 198.51.100.1",
		"fe80::1%eth0",
	} {
		_, err := parseServers([]string{v})
		require.ErrorIs(t, err, ErrInvalidServer, v)
	}
}
