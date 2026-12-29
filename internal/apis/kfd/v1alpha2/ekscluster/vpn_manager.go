// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ekscluster

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/create"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/private"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/vpn"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/distribution"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

var (
	// ErrVPNUsesFuryagent is returned by the VPN commands on distributions that still pin furyagent.
	ErrVPNUsesFuryagent = errors.New(
		"this distribution version manages the VPN with furyagent, " +
			"run 'furyagent configure openvpn-client --client-name <name>' with the furyagent.yml of the cluster",
	)
	ErrVPNNotConfigured = errors.New("the cluster has no VPN because spec.infrastructure.vpn is not configured")
)

// VPNManager is the cluster.VPNManager of the EKSCluster kind.
type VPNManager struct {
	furyctlConf private.EksclusterKfdV1Alpha2
	kfdManifest config.KFD
	configPath  string
	distroPath  string
	workDir     string
	binPath     string
}

func (v *VPNManager) SetProperties(props []cluster.VPNManagerProperty) {
	for _, prop := range props {
		v.SetProperty(prop.Name, prop.Value)
	}
}

func (v *VPNManager) SetProperty(name string, value any) {
	switch strings.ToLower(name) {
	case cluster.VPNManagerPropertyFuryctlConf:
		cluster.SetPropertyValue(value, &v.furyctlConf)
	case cluster.VPNManagerPropertyKfdManifest:
		cluster.SetPropertyValue(value, &v.kfdManifest)
	case cluster.VPNManagerPropertyConfigPath:
		cluster.SetPropertyValue(value, &v.configPath)
	case cluster.VPNManagerPropertyDistroPath:
		cluster.SetPropertyValue(value, &v.distroPath)
	case cluster.VPNManagerPropertyWorkDir:
		cluster.SetPropertyValue(value, &v.workDir)
	case cluster.VPNManagerPropertyBinPath:
		cluster.SetPropertyValue(value, &v.binPath)
	default:
		logrus.Debugf("ignoring unknown property %q", name)
	}
}

// Open returns the VPN PKI manager of the cluster and its VPN servers. It reads the infrastructure
// state from the state backend as the preflight phase does, so it works on any machine with access
// to the cluster's AWS account and not only on the one that ran apply.
func (v *VPNManager) Open(ctx context.Context) (*vpnpki.Manager, []vpnpki.Server, error) {
	if !distribution.HasFeature(v.kfdManifest, distribution.FeatureNativeVPN) {
		return nil, nil, ErrVPNUsesFuryagent
	}

	if v.furyctlConf.Spec.Infrastructure == nil || !v.furyctlConf.Spec.Infrastructure.Vpn.IsConfigured() {
		return nil, nil, ErrVPNNotConfigured
	}

	infraOutputsPath := cluster.NewOperationPhase(
		path.Join(v.workDir, cluster.OperationPhaseInfrastructure),
		v.kfdManifest.Tools,
		v.binPath,
	).TerraformOutputsPath

	preflight, err := create.NewPreFlight(
		v.furyctlConf,
		v.kfdManifest,
		cluster.CreatorPaths{
			ConfigPath: v.configPath,
			WorkDir:    v.workDir,
			DistroPath: v.distroPath,
			BinPath:    v.binPath,
		},
		false,
		false,
		true,
		nil,
		infraOutputsPath,
		"",
		"",
		false,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("error while preparing to read the infrastructure: %w", err)
	}

	if err := preflight.Prepare(); err != nil {
		return nil, nil, fmt.Errorf("error while preparing to read the infrastructure: %w", err)
	}

	if err := preflight.TFRunnerInfra.Init(); err != nil {
		return nil, nil, fmt.Errorf("error while reading the infrastructure state: %w", err)
	}

	manager, servers, err := vpn.NewNativeManager(ctx, vpn.NativeParams{
		State:  preflight.TFRunnerInfra,
		Region: string(v.furyctlConf.Spec.Region),
		AWS:    preflight.AWSRunner,
		Vpn:    v.furyctlConf.Spec.Infrastructure.Vpn,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("error while reading the VPN configuration: %w", err)
	}

	return manager, servers, nil
}
