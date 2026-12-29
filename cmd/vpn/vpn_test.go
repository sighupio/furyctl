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
		"bucket",
		"region",
	} {
		require.NotNil(t, cmd.Flags().Lookup(name), "flag %q not registered", name)
	}
}

func TestStandalone(t *testing.T) {
	t.Parallel()

	newCmd := func() *cobra.Command {
		cmd := &cobra.Command{}
		vpn.AddCommonFlags(cmd)

		return cmd
	}

	cmd := newCmd()
	require.NoError(t, cmd.ParseFlags([]string{"--bucket", "fury-vpn-bucket-123", "--region", "eu-west-1"}))
	require.True(t, vpn.Standalone(cmd))

	// Only the command line selects the bucket, an empty value or the cluster flags do not.
	for _, args := range [][]string{nil, {"--config", "cluster.yaml"}, {"--region", "eu-west-1"}} {
		cmd := newCmd()
		require.NoError(t, cmd.ParseFlags(args))
		require.False(t, vpn.Standalone(cmd), args)
	}

	require.False(t, vpn.Standalone(&cobra.Command{}), "a command without --bucket")

	// Another command with a flag of the same name is not a VPN command.
	other := &cobra.Command{}
	other.Flags().String("bucket", "", "")
	require.NoError(t, other.ParseFlags([]string{"--bucket", "backups"}))
	require.False(t, vpn.Standalone(other))
}

func TestBucketFlagGroups(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{args: []string{"--bucket", "b", "--region", "eu-west-1"}, ok: true},
		{args: []string{"--config", "cluster.yaml"}, ok: true},
		{args: []string{"--bucket", "b"}},
		{args: []string{"--region", "eu-west-1"}},
		{args: []string{"--bucket", "b", "--region", "eu-west-1", "--config", "cluster.yaml"}},
		{args: []string{"--bucket", "b", "--region", "eu-west-1", "--distro-location", "../distribution"}},
		{args: []string{"--bucket", "b", "--region", "eu-west-1", "--skip-deps-download"}},
	} {
		cmd := &cobra.Command{}
		vpn.AddCommonFlags(cmd)
		require.NoError(t, cmd.ParseFlags(tc.args))

		if tc.ok {
			require.NoError(t, cmd.ValidateFlagGroups(), tc.args)
		} else {
			require.Error(t, cmd.ValidateFlagGroups(), tc.args)
		}
	}
}
