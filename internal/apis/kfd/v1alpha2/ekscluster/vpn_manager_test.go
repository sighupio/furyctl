// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package ekscluster_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/distribution"
)

const vpnTestConfig = `apiVersion: kfd.sighup.io/v1alpha2
kind: EKSCluster
metadata:
  name: test
spec:
  distributionVersion: v1.37.0
  region: eu-west-1
  infrastructure:
    vpn:
      instances: %s
`

// newVPNManager builds the VPN manager of an EKSCluster through the factory, as the VPN commands do.
func newVPNManager(t *testing.T, instances string, kfd config.KFD) cluster.VPNManager {
	t.Helper()

	conf := filepath.Join(t.TempDir(), "furyctl.yaml")
	require.NoError(t, os.WriteFile(conf, []byte(fmt.Sprintf(vpnTestConfig, instances)), 0o600))

	m, err := cluster.NewVPNManager(
		config.Furyctl{APIVersion: distribution.APIVersionV1Alpha2, Kind: distribution.EKSClusterKind},
		kfd, "", conf, t.TempDir(), "",
	)
	require.NoError(t, err)
	require.IsType(t, &ekscluster.VPNManager{}, m)

	return m
}

func TestVPNManagerGateOff(t *testing.T) {
	t.Parallel()

	kfd := config.KFD{Tools: config.KFDTools{Eks: config.KFDToolsEks{Furyagent: config.KFDTool{Version: "0.4.0"}}}}

	_, _, err := newVPNManager(t, "1", kfd).Open(t.Context())
	require.ErrorIs(t, err, ekscluster.ErrVPNUsesFuryagent)
}

func TestVPNManagerWithoutVPN(t *testing.T) {
	t.Parallel()

	_, _, err := newVPNManager(t, "0", config.KFD{}).Open(t.Context())
	require.ErrorIs(t, err, ekscluster.ErrVPNNotConfigured)
}

// Each call of the factory builds a new manager, so building a second one with another configuration
// leaves the first one as it was.
func TestVPNManagerFactoryBuildsANewManagerEachTime(t *testing.T) {
	t.Parallel()

	furyagentKFD := config.KFD{Tools: config.KFDTools{Eks: config.KFDToolsEks{Furyagent: config.KFDTool{Version: "0.4.0"}}}}

	first := newVPNManager(t, "0", config.KFD{})
	second := newVPNManager(t, "1", furyagentKFD)
	require.NotSame(t, first, second)

	_, _, err := first.Open(t.Context())
	require.ErrorIs(t, err, ekscluster.ErrVPNNotConfigured)

	_, _, err = second.Open(t.Context())
	require.ErrorIs(t, err, ekscluster.ErrVPNUsesFuryagent)
}
