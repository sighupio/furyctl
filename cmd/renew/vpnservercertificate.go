// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package renew

import (
	"errors"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/cmd/vpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

func NewVPNServerCertificateCmd() *cobra.Command {
	renewCmd := &cobra.Command{
		Use:   "vpn-server-certificate",
		Short: "Renew the certificate of the VPN server of an EKSCluster",
		Long: "Issue a new certificate for the VPN server, signed by the same CA, so the client profiles keep " +
			"working. The certificate lasts 1 year and furyctl apply warns 30 days before it expires.\n\n" +
			"The VPN instances install it within 5 minutes and restart OpenVPN, and the connected clients " +
			"reconnect on their own.\n\n" +
			"Requires a distribution where furyctl manages the VPN (without furyagent). For a cluster made with " +
			"the installer-eks modules without SD, where furyctl only manages the VPN and its certificates, give " +
			"--bucket and --region instead. There it also " +
			"issues a new pair when the certificate is missing, as an interrupted first run leaves it.",
		Example: `  furyctl renew vpn-server-certificate                            Renew the certificate of the VPN server
  furyctl renew vpn-server-certificate --force                    Renew it without asking for confirmation
  furyctl renew vpn-server-certificate --config mycluster.yaml    Use a custom configuration file
  furyctl renew vpn-server-certificate --bucket <vpn_bucket_name> --region eu-west-1
                                                                  Use the output of the installer-eks vpn module
`,
		Args:   cobra.NoArgs,
		PreRun: vpn.PreRun("renew"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			manager, _, err := vpn.Manager(cmd, "renew")
			if err != nil {
				return err //nolint:wrapcheck // already explained.
			}

			// On a bucket a missing certificate is what an interrupted first run leaves, and a new pair is
			// how to recover. Any other error, as a denied access, stops the command.
			state := "is missing"

			current, err := manager.ServerNotAfter(cmd.Context())
			if err == nil {
				state = "expires on " + current.Format(time.DateOnly)
			} else if !vpn.Standalone(cmd) || !errors.Is(err, vpnpki.ErrNotFound) {
				return fmt.Errorf("error while reading the VPN server certificate: %w", err)
			}

			if !viper.GetBool("force") {
				ok, err := vpn.Confirm(fmt.Sprintf(
					"\nThe VPN server certificate %s. Renewing it restarts OpenVPN on the VPN "+
						"instances within 5 minutes, and the connected clients reconnect on their own.",
					state))
				if err != nil {
					return err //nolint:wrapcheck // already explained.
				}

				if !ok {
					return nil
				}
			}

			if err := manager.RenewServer(cmd.Context()); err != nil {
				return fmt.Errorf("error while renewing the VPN server certificate: %w", err)
			}

			renewed, err := manager.ServerNotAfter(cmd.Context())
			if err != nil {
				return fmt.Errorf("error while reading the VPN server certificate: %w", err)
			}

			logrus.Infof("VPN server certificate renewed and valid until %s, the VPN instances install it within 5 minutes",
				renewed.Format(time.DateOnly))

			statusx.Done("VPN server certificate renewed")

			return nil
		},
	}

	vpn.AddCommonFlags(renewCmd)

	renewCmd.Flags().Bool(
		"force",
		false,
		"WARNING: furyctl won't ask for confirmation and will renew the VPN server certificate.",
	)

	return renewCmd
}
