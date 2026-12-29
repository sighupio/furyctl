// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cluster

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/vpnpki"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

const (
	VPNManagerPropertyFuryctlConf = "furyctlconf"
	VPNManagerPropertyConfigPath  = "configpath"
	VPNManagerPropertyKfdManifest = "kfdmanifest"
	VPNManagerPropertyDistroPath  = "distropath"
	VPNManagerPropertyBinPath     = "binpath"
	VPNManagerPropertyWorkDir     = "workdir"
)

var (
	ErrVPNNotSupported = errors.New("the VPN commands are not supported")

	vpnManagerFactories = make(map[string]map[string]VPNManagerFactory) //nolint:gochecknoglobals, lll // This patterns requires vpnManagerFactories as global to work with init function.
)

type VPNManagerFactory func(configPath string, props []VPNManagerProperty) (VPNManager, error) //nolint:lll // This pattern requires VPNManagerFactory as global to work with init function.

type VPNManagerProperty struct {
	Name  string
	Value any
}

// VPNManager gives access to the VPN of a cluster, that is the PKI of its clients and its servers.
type VPNManager interface {
	SetProperties(props []VPNManagerProperty)
	SetProperty(name string, value any)
	// Open returns the manager of the cluster's VPN PKI and the VPN servers the client profiles
	// connect to.
	Open(ctx context.Context) (*vpnpki.Manager, []vpnpki.Server, error)
}

func NewVPNManager(
	minimalConf config.Furyctl,
	kfdManifest config.KFD,
	distroPath string,
	configPath string,
	workDir string,
	binPath string,
) (VPNManager, error) {
	lcAPIVersion := strings.ToLower(minimalConf.APIVersion)
	lcResourceType := strings.ToLower(minimalConf.Kind)

	if factoryFn, ok := vpnManagerFactories[lcAPIVersion][lcResourceType]; ok {
		return factoryFn(configPath, []VPNManagerProperty{
			{
				Name:  VPNManagerPropertyKfdManifest,
				Value: kfdManifest,
			},
			{
				Name:  VPNManagerPropertyDistroPath,
				Value: distroPath,
			},
			{
				Name:  VPNManagerPropertyWorkDir,
				Value: workDir,
			},
			{
				Name:  VPNManagerPropertyBinPath,
				Value: binPath,
			},
		})
	}

	return nil, fmt.Errorf("%w -  type '%s' api version '%s'", errResourceNotSupported, lcResourceType, lcAPIVersion)
}

func RegisterVPNManagerFactory(apiVersion, kind string, factory VPNManagerFactory) {
	lcAPIVersion := strings.ToLower(apiVersion)
	lcKind := strings.ToLower(kind)

	if _, ok := vpnManagerFactories[lcAPIVersion]; !ok {
		vpnManagerFactories[lcAPIVersion] = make(map[string]VPNManagerFactory)
	}

	vpnManagerFactories[lcAPIVersion][lcKind] = factory
}

// NewVPNManagerFactory returns a factory that builds a new manager with newManager at each call, so that
// a manager never changes because another one was built after it.
func NewVPNManagerFactory[T VPNManager, S any](newManager func() T) VPNManagerFactory {
	return func(configPath string, props []VPNManagerProperty) (VPNManager, error) {
		furyctlConf, err := yamlx.FromFileV3[S](configPath)
		if err != nil {
			return nil, err
		}

		manager := newManager()
		manager.SetProperty(VPNManagerPropertyConfigPath, configPath)
		manager.SetProperty(VPNManagerPropertyFuryctlConf, furyctlConf)
		manager.SetProperties(props)

		return manager, nil
	}
}

// UnsupportedVPNManager is the VPNManager of the kinds without a VPN managed by furyctl.
type UnsupportedVPNManager struct {
	Kind string
}

func (*UnsupportedVPNManager) SetProperties(_ []VPNManagerProperty) {}

func (*UnsupportedVPNManager) SetProperty(_ string, _ any) {}

func (u *UnsupportedVPNManager) Open(_ context.Context) (*vpnpki.Manager, []vpnpki.Server, error) {
	return nil, nil, fmt.Errorf(
		"%w for the %s kind, only EKSCluster supports a furyctl-managed VPN",
		ErrVPNNotSupported,
		u.Kind,
	)
}
