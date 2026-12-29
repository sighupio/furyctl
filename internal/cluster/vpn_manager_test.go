// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package cluster_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/config"
	_ "github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable"
	_ "github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/kfddistribution"
	_ "github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/onpremises"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/distribution"
)

func TestNewVPNManagerUnknownKind(t *testing.T) {
	t.Parallel()

	_, err := cluster.NewVPNManager(
		config.Furyctl{APIVersion: "kfd.sighup.io/v1alpha2", Kind: "NotAKind"},
		config.KFD{}, "", "", "", "",
	)
	require.Error(t, err)
}

func TestUnsupportedVPNManager(t *testing.T) {
	t.Parallel()

	m := &cluster.UnsupportedVPNManager{Kind: "OnPremises"}

	_, _, err := m.Open(t.Context())
	require.ErrorIs(t, err, cluster.ErrVPNNotSupported)
	require.ErrorContains(t, err, "OnPremises")
}

// The kinds without a VPN managed by furyctl get a new manager at each call that still names its kind.
func TestUnsupportedVPNManagerFactories(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{
		distribution.ImmutableKind, distribution.OnPremisesKind, distribution.KFDDistributionKind,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			conf := filepath.Join(t.TempDir(), "furyctl.yaml")
			require.NoError(t, os.WriteFile(conf, []byte("apiVersion: kfd.sighup.io/v1alpha2\nkind: "+kind+
				"\nmetadata:\n  name: test\n"), 0o600))

			minimal := config.Furyctl{APIVersion: distribution.APIVersionV1Alpha2, Kind: kind}

			first, err := cluster.NewVPNManager(minimal, config.KFD{}, "", conf, "", "")
			require.NoError(t, err)

			second, err := cluster.NewVPNManager(minimal, config.KFD{}, "", conf, "", "")
			require.NoError(t, err)
			require.NotSame(t, first, second)

			_, _, err = first.Open(t.Context())
			require.ErrorIs(t, err, cluster.ErrVPNNotSupported)
			require.ErrorContains(t, err, kind)
		})
	}
}
