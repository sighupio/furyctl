// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/private"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

const (
	// DefaultPort is the OpenVPN port when spec.infrastructure.vpn.port is not set.
	DefaultPort = 1194

	// The module of the VPN resources in the infrastructure state, the same since installer-eks v1.
	vpnModule = "module.vpn[0]"
	// A resource without count has noIndex as its index.
	noIndex = -1

	// ServerCertWarning is how long before its expiry furyctl warns about the server certificate.
	ServerCertWarning = 30 * 24 * time.Hour
)

var (
	ErrVPNBucketNotFound = errors.New("VPN bucket not found in the infrastructure")
	ErrVPNServerNotFound = errors.New("VPN server IP not found in the infrastructure")
)

// StateReader reads the raw infrastructure state, and *terraform.Runner implements it.
type StateReader interface {
	StatePull() (string, error)
}

// NativeParams is what furyctl needs to manage the VPN PKI without furyagent.
type NativeParams struct {
	// State reads the infrastructure state, already initialized.
	State  StateReader
	Region string
	AWS    vpnpki.AWSCLI
	Vpn    *private.SpecInfrastructureVpn
}

// NativeSource builds the PKI manager and the VPN servers when they are needed.
type NativeSource func(ctx context.Context) (*vpnpki.Manager, []vpnpki.Server, error)

// NewNativeManager returns the PKI manager on the cluster's VPN bucket, and the VPN servers. It reads
// both from one copy of the infrastructure state, so the bucket always belongs to the same
// infrastructure as the servers.
func NewNativeManager(_ context.Context, p NativeParams) (*vpnpki.Manager, []vpnpki.Server, error) {
	s, err := pullState(p.State)
	if err != nil {
		return nil, nil, fmt.Errorf("error getting the VPN configuration: %w", err)
	}

	bucket, err := s.bucketName()
	if err != nil {
		return nil, nil, err
	}

	servers, err := s.servers(p.Vpn)
	if err != nil {
		return nil, nil, err
	}

	return &vpnpki.Manager{Store: vpnpki.NewS3Store(p.AWS, bucket, p.Region)}, servers, nil
}

// BucketName returns the VPN bucket, read from the infrastructure state as furyctl has always done.
func BucketName(state StateReader) (string, error) {
	s, err := pullState(state)
	if err != nil {
		return "", fmt.Errorf("error getting the VPN bucket name: %w", err)
	}

	return s.bucketName()
}

// Servers returns the VPN servers in instance order, with the public IPs of the EIPs and the
// configured port.
// The order and the values are the ones furyagent received, so the profiles do not change.
func Servers(state StateReader, cfg *private.SpecInfrastructureVpn) ([]vpnpki.Server, error) {
	s, err := pullState(state)
	if err != nil {
		return nil, fmt.Errorf("error getting the VPN instances: %w", err)
	}

	return s.servers(cfg)
}

func (s *tfState) bucketName() (string, error) {
	name := s.attribute("aws_s3_bucket", "furyagent", noIndex, "bucket")
	if name == "" {
		return "", ErrVPNBucketNotFound
	}

	return name, nil
}

func (s *tfState) servers(cfg *private.SpecInfrastructureVpn) ([]vpnpki.Server, error) {
	port := DefaultPort
	instances := 1

	if cfg != nil {
		port = int(lo.FromPtrOr(cfg.Port, DefaultPort))
		instances = lo.FromPtrOr(cfg.Instances, 1)
	}

	servers := make([]vpnpki.Server, 0, instances)

	for i := range instances {
		ip := s.attribute("aws_eip", "vpn", i, "public_ip")
		if ip == "" {
			return nil, fmt.Errorf("%w: instance %d", ErrVPNServerNotFound, i)
		}

		servers = append(servers, vpnpki.Server{Host: ip, Port: port})
	}

	return servers, nil
}

// StateSource is a [NativeSource] over an initialized infrastructure state.
func StateSource(
	state StateReader,
	region string,
	cfg *private.SpecInfrastructureVpn,
	aws vpnpki.AWSCLI,
) NativeSource {
	return func(ctx context.Context) (*vpnpki.Manager, []vpnpki.Server, error) {
		return NewNativeManager(ctx, NativeParams{
			State:  state,
			Region: region,
			AWS:    aws,
			Vpn:    cfg,
		})
	}
}

// tfState is the part of the raw infrastructure state, as `tofu state pull` prints it, that furyctl
// reads. The raw state does not go through the provider schema, unlike `tofu state show`, which in a
// working directory initialized with another major version of the AWS provider prints an empty state
// and still exits with success.
type tfState struct {
	Resources []tfResource `json:"resources"`
}

type tfResource struct {
	Module    string       `json:"module"`
	Mode      string       `json:"mode"`
	Type      string       `json:"type"`
	Name      string       `json:"name"`
	Instances []tfInstance `json:"instances"`
}

type tfInstance struct {
	IndexKey   any            `json:"index_key"` //nolint:tagliatelle // the field name of the state format.
	Attributes map[string]any `json:"attributes"`
}

func pullState(state StateReader) (*tfState, error) {
	out, err := state.StatePull()
	if err != nil {
		return nil, fmt.Errorf("error reading the infrastructure state: %w", err)
	}

	s := &tfState{}

	// A backend without a state prints nothing.
	if strings.TrimSpace(out) == "" {
		return s, nil
	}

	if err := json.Unmarshal([]byte(out), s); err != nil {
		return nil, fmt.Errorf("error parsing the infrastructure state: %w", err)
	}

	return s, nil
}

// attribute returns the string attribute attr of the managed resource typ.name of the VPN module, at
// index or, with noIndex, without count. It returns an empty string when there is none.
func (s *tfState) attribute(typ, name string, index int, attr string) string {
	for _, r := range s.Resources {
		if r.Module != vpnModule || r.Mode != "managed" || r.Type != typ || r.Name != name {
			continue
		}

		for _, in := range r.Instances {
			// JSON numbers decode to float64, and a resource without count has no index key.
			key, ok := in.IndexKey.(float64)
			if index == noIndex && in.IndexKey != nil || index != noIndex && (!ok || key != float64(index)) {
				continue
			}

			if value, ok := in.Attributes[attr].(string); ok {
				return value
			}

			return ""
		}
	}

	return ""
}
