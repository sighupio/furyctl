// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/cmd/vpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

var (
	ErrVPNClientNotCreated = errors.New("error while creating the VPN client")
	ErrInvalidServer       = errors.New("invalid --server")
)

func NewVPNClientCmd() *cobra.Command {
	vpnClientCmd := &cobra.Command{
		Use:   "vpn-client <name>",
		Short: "Create the OpenVPN profile of a VPN client of an EKSCluster",
		Long: "Create the OpenVPN client profile <name>.ovpn of an EKSCluster, issuing its certificate if needed. " +
			"An existing certificate valid for at least 30 more days is reused, so running the command again " +
			"gives the same profile. Otherwise furyctl issues a new certificate and revokes the previous one, so " +
			"the previous profile stops working within 5 minutes.\n\n" +
			"The profile holds the client private key, so keep it private. " +
			"Requires a distribution where furyctl manages the VPN (without furyagent).\n\n" +
			"For a cluster made with the installer-eks modules without SD, where furyctl only manages the VPN " +
			"and its certificates, give --bucket, --region and --server instead. The first profile then creates the VPN PKI in the bucket, which needs AWS CLI " +
			"2.17.34 or later.",
		Example: `  furyctl create vpn-client alice                              Write the profile of alice to ./alice.ovpn
  furyctl create vpn-client alice --output ~/vpn/alice.ovpn    Write the profile to another file
  furyctl create vpn-client alice --config mycluster.yaml      Use a custom configuration file
  furyctl create vpn-client alice --bucket <vpn_bucket_name> --region eu-west-1 --server <vpn_ip>
                                                               For the installer-eks modules without SD
`,
		Args:   vpn.ClientNameArg,
		PreRun: vpn.PreRun("create"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			output := viper.GetString("output")
			if output == "" {
				output = name + ".ovpn"
			}

			output, err := filepath.Abs(output)
			if err != nil {
				return fmt.Errorf("error while getting the absolute path of %s: %w", output, err)
			}

			standalone := vpn.Standalone(cmd)

			// With --bucket it only checks the AWS CLI, and the bucket is first touched below, after the
			// servers, so a wrong value never leaves a new PKI behind.
			manager, servers, err := vpn.Manager(cmd, "create")
			if err != nil {
				return err //nolint:wrapcheck // already explained.
			}

			if standalone {
				values, err := cmd.Flags().GetStringSlice("server")
				if err != nil {
					return fmt.Errorf("%w: %w", ErrInvalidServer, err)
				}

				if servers, err = parseServers(values); err != nil {
					return err
				}

				// The clusters that furyctl manages get their PKI from furyctl apply. Without SD the vpn
				// module created it with furyagent up to installer-eks v3, so the first profile creates it
				// here, safely when several profiles are created at the same time.
				created, err := manager.InitServerPKI(cmd.Context(), vpnpki.InitWait)
				if err != nil {
					return fmt.Errorf("%w, error while preparing the VPN PKI: %w", ErrVPNClientNotCreated, err)
				}

				if created {
					logrus.Info("VPN PKI updated, the VPN instances will pick it up within 5 minutes")
				}
			}

			bundle, err := manager.ClientMaterial(cmd.Context(), name)
			if err != nil {
				if !standalone && errors.Is(err, vpnpki.ErrNotFound) {
					return fmt.Errorf("%w because the VPN PKI is not in the bucket yet, run 'furyctl apply' first: %w",
						ErrVPNClientNotCreated, err)
				}

				return fmt.Errorf("%w: %w", ErrVPNClientNotCreated, err)
			}

			profile, err := vpnpki.RenderProfile(servers, bundle)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrVPNClientNotCreated, err)
			}

			if err := vpnpki.WriteProfile(output, profile); err != nil {
				return fmt.Errorf("%w: %w", ErrVPNClientNotCreated, err)
			}

			logrus.Infof("VPN profile of %s written to %s", name, output)

			statusx.Done("VPN profile written")

			return nil
		},
	}

	vpn.AddCommonFlags(vpnClientCmd)

	vpnClientCmd.Flags().StringSlice(
		"server",
		nil,
		"Public IP of a VPN instance, the vpn_ip output of the vpn module, with :<port> when it is not 1194. "+
			"Required with --bucket, once for each VPN instance",
	)

	vpnClientCmd.MarkFlagsRequiredTogether("bucket", "region", "server")

	vpnClientCmd.Flags().String(
		"output",
		"",
		"Path of the profile to write (default \"./<name>.ovpn\")",
	)

	return vpnClientCmd
}

// parseServers parses the --server values, each an IP address with an optional :<port>, as the vpn_ip
// output of the installer-eks vpn module gives them.
func parseServers(values []string) ([]vpnpki.Server, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("%w: give at least one VPN instance", ErrInvalidServer)
	}

	servers := make([]vpnpki.Server, 0, len(values))

	for _, v := range values {
		if ap, err := netip.ParseAddrPort(v); err == nil && ap.Port() != 0 && ap.Addr().Zone() == "" {
			servers = append(servers, vpnpki.Server{Host: ap.Addr().String(), Port: int(ap.Port())})

			continue
		}

		if a, err := netip.ParseAddr(v); err == nil && a.Zone() == "" {
			servers = append(servers, vpnpki.Server{Host: a.String(), Port: vpnpki.DefaultPort})

			continue
		}

		return nil, fmt.Errorf("%w %q: expected an IP address with an optional :<port> from 1 to 65535",
			ErrInvalidServer, v)
	}

	return servers, nil
}
