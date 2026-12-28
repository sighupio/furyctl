// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"github.com/spf13/cobra"

	"github.com/sighupio/furyctl/cmd/renew"
)

func NewRenewCmd() *cobra.Command {
	renewCmd := &cobra.Command{
		Use:   "renew",
		Short: "Renew a resource (e.g. certificates) of a cluster, or the VPN server certificate",
	}

	renewCmd.AddCommand(renew.NewCertificatesCmd())
	renewCmd.AddCommand(renew.NewKubeconfigsCmd())
	renewCmd.AddCommand(renew.NewVPNServerCertificateCmd())

	return renewCmd
}
