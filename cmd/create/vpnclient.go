// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/cmd/vpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

var ErrVPNClientNotCreated = errors.New("error while creating the VPN client")

func NewVPNClientCmd() *cobra.Command {
	vpnClientCmd := &cobra.Command{
		Use:   "vpn-client <name>",
		Short: "Create the OpenVPN profile of a VPN client of an EKSCluster",
		Long: "Create the OpenVPN client profile <name>.ovpn of an EKSCluster, issuing its certificate if needed. " +
			"An existing certificate valid for at least 30 more days is reused, so running the command again " +
			"gives the same profile. Otherwise furyctl issues a new certificate and revokes the previous one, so " +
			"the previous profile stops working within 5 minutes.\n\n" +
			"The profile holds the client private key, so keep it private. " +
			"Requires a distribution where furyctl manages the VPN (without furyagent).",
		Example: `  furyctl create vpn-client alice                              Write the profile of alice to ./alice.ovpn
  furyctl create vpn-client alice --output ~/vpn/alice.ovpn    Write the profile to another file
  furyctl create vpn-client alice --config mycluster.yaml      Use a custom configuration file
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

			manager, servers, err := vpn.Manager("create")
			if err != nil {
				return err //nolint:wrapcheck // already explained.
			}

			bundle, err := manager.ClientMaterial(cmd.Context(), name)
			if err != nil {
				if errors.Is(err, vpnpki.ErrNotFound) {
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

	vpnClientCmd.Flags().String(
		"output",
		"",
		"Path of the profile to write (default \"./<name>.ovpn\")",
	)

	return vpnClientCmd
}
