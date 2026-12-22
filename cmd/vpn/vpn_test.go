// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpn_test

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/cmd/vpn"
)

func TestClientNameArg(t *testing.T) {
	t.Parallel()

	require.NoError(t, vpn.ClientNameArg(nil, []string{"alice"}))
	require.NoError(t, vpn.ClientNameArg(nil, []string{"mario.rossi@example.com"}))

	for _, args := range [][]string{nil, {"a", "b"}, {""}, {"../etc/passwd"}, {"a b"}, {"-rf"}} {
		require.ErrorIs(t, vpn.ClientNameArg(nil, args), vpn.ErrInvalidArguments, args)
	}
}

func TestAddCommonFlags(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	vpn.AddCommonFlags(cmd)

	// The same flags as the other cluster commands, air-gapped bundle included.
	for _, name := range []string{
		"bin-path",
		"config",
		"distro-location",
		"skip-deps-download",
		"skip-deps-validation",
		"airgap-bundle",
		"force-extract",
	} {
		require.NotNil(t, cmd.Flags().Lookup(name), "flag %q not registered", name)
	}
}
