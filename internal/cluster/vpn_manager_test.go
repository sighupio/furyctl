// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package cluster_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/cluster"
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
