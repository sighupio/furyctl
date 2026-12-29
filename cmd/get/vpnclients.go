// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package get

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/cmd/vpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

var ErrUnsupportedOutput = errors.New("unsupported output format")

// VPNClientsReport is the JSON output of get vpn-clients.
type VPNClientsReport struct {
	ServerCertificateNotAfter time.Time             `json:"serverCertificateNotAfter"`
	Clients                   []vpnpki.ClientStatus `json:"clients"`
}

func NewVPNClientsCmd() *cobra.Command {
	vpnClientsCmd := &cobra.Command{
		Use:   "vpn-clients",
		Short: "List the VPN clients of an EKSCluster",
		Long: "List the VPN clients with the expiry and revocation of their certificates, " +
			"and the expiry of the VPN server certificate.\n\n" +
			"Requires a distribution where furyctl manages the VPN (without furyagent). For a cluster made with " +
			"the installer-eks modules without SD, where furyctl only manages the VPN and its certificates, give " +
			"--bucket and --region instead.",
		Example: `  furyctl get vpn-clients                            List the VPN clients in a table
  furyctl get vpn-clients --format json              List the VPN clients in JSON
  furyctl get vpn-clients --config mycluster.yaml    Use a custom configuration file
  furyctl get vpn-clients --bucket <vpn_bucket_name> --region eu-west-1
                                                     Use the output of the installer-eks vpn module
`,
		Args:   cobra.NoArgs,
		PreRun: vpn.PreRun("get"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			format := viper.GetString("format")
			if format != "table" && format != "json" {
				return fmt.Errorf("%w: %q, use table or json", ErrUnsupportedOutput, format)
			}

			// With debug the log stays, because it was asked for.
			if !viper.GetBool("debug") {
				QuietLogForJSON(format)
			}

			manager, _, err := vpn.Manager(cmd, "")
			if err != nil {
				return err //nolint:wrapcheck // already explained.
			}

			clients, err := manager.ListClients(cmd.Context())
			if err != nil {
				return fmt.Errorf("error while listing the VPN clients: %w", err)
			}

			notAfter, err := manager.ServerNotAfter(cmd.Context())
			if err != nil {
				return fmt.Errorf("error while reading the VPN server certificate: %w", err)
			}

			report := VPNClientsReport{ServerCertificateNotAfter: notAfter, Clients: clients}

			return WriteVPNClients(os.Stdout, format, report)
		},
	}

	vpn.AddCommonFlags(vpnClientsCmd)

	vpnClientsCmd.Flags().StringP(
		"format",
		"f",
		"table",
		"Output format. Supported values: table, json",
	)

	return vpnClientsCmd
}

// QuietLogForJSON logs only errors when the output is JSON, because furyctl writes its log to stdout,
// where the JSON goes, and a script reading the JSON would find the log lines before it.
func QuietLogForJSON(format string) {
	if format == "json" {
		logrus.SetLevel(logrus.ErrorLevel)
	}
}

// WriteVPNClients prints the report as a table or as JSON.
func WriteVPNClients(w io.Writer, format string, report VPNClientsReport) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")

		if err := enc.Encode(report); err != nil {
			return fmt.Errorf("error while writing the VPN clients: %w", err)
		}

		return nil
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0) //nolint:mnd // column padding.

	fmt.Fprintf(tw, "VPN server certificate expires on %s\n\nNAME\tSTATUS\tEXPIRES\tREVOKED\n",
		report.ServerCertificateNotAfter.Format(time.DateOnly))

	for _, c := range report.Clients {
		var status string

		revoked := "-"

		switch {
		case c.Revoked:
			status = "revoked"

			if !c.RevokedAt.IsZero() {
				revoked = c.RevokedAt.Format(time.DateOnly)
			}

		case c.Expired:
			status = "expired"

		default:
			status = "active"
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Name, status, c.NotAfter.Format(time.DateOnly), revoked)
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("error while writing the VPN clients: %w", err)
	}

	return nil
}
