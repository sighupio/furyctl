// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package del

import (
	"fmt"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/cmd/vpn"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

func NewVPNClientCmd() *cobra.Command {
	vpnClientCmd := &cobra.Command{
		Use:   "vpn-client <name>",
		Short: "Revoke a VPN client of an EKSCluster",
		Long: "Revoke the certificate of the VPN client <name>, so that its profile stops working. " +
			"The VPN instances apply the new revocation list within 5 minutes.\n\n" +
			"Requires a distribution where furyctl manages the VPN (without furyagent). For a cluster made with " +
			"the installer-eks modules without SD, where furyctl only manages the VPN and its certificates, give " +
			"--bucket and --region instead.",
		Example: `  furyctl delete vpn-client alice                            Revoke the VPN client alice
  furyctl delete vpn-client alice --force                    Revoke it without asking for confirmation
  furyctl delete vpn-client alice --config mycluster.yaml    Use a custom configuration file
  furyctl delete vpn-client alice --bucket <vpn_bucket_name> --region eu-west-1
                                                             Use the output of the installer-eks vpn module
`,
		Args:   vpn.ClientNameArg,
		PreRun: vpn.PreRun("delete"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			manager, _, err := vpn.Manager(cmd, "delete")
			if err != nil {
				return err //nolint:wrapcheck // already explained.
			}

			if !viper.GetBool("force") {
				ok, err := vpn.Confirm(fmt.Sprintf("\nWARNING: You are about to revoke the VPN client %q. This action is irreversible.", name))
				if err != nil {
					return err //nolint:wrapcheck // already explained.
				}

				if !ok {
					return nil
				}
			}

			if err := manager.RevokeClient(cmd.Context(), name); err != nil {
				return fmt.Errorf("error while revoking the VPN client %s: %w", name, err)
			}

			logrus.Infof("VPN client %s revoked, the VPN instances apply the revocation within 5 minutes", name)

			statusx.Done("VPN client revoked")

			return nil
		},
	}

	vpn.AddCommonFlags(vpnClientCmd)

	vpnClientCmd.Flags().Bool(
		"force",
		false,
		"WARNING: furyctl won't ask for confirmation and will revoke the VPN client.",
	)

	return vpnClientCmd
}
