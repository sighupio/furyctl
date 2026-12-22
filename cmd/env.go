// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sighupio/furyctl/internal/airgap"
	"github.com/sighupio/furyctl/internal/flags"
)

var errEnvArgs = errors.New("furyctl env takes no arguments. To run a command with the tools, use furyctl exec")

func NewEnvCmd() *cobra.Command {
	envCmd := &cobra.Command{
		Use:   "env [flags]",
		Short: "Print the environment of the tools that furyctl uses for the cluster, for eval in a shell",
		Long: "Print the export lines that put the tools that furyctl downloads for the cluster first in PATH, " +
			"for a POSIX shell, for example bash or zsh. It is the same environment that \"furyctl exec\" gives " +
			"its command. Give the lines to eval to use the pinned tools in the current shell until it exits. " +
			"Your shell configuration runs before them, so it cannot put other versions first.\n" +
			"To run one command with the pinned tools, without a change to the current shell, use \"furyctl exec\".\n" +
			"If a tool is missing, run \"furyctl download dependencies\" first.",
		Example: `  # Use the pinned tools in the current shell, until it exits
  eval "$(furyctl env)"

  # Use the tools of another configuration file
  eval "$(furyctl env -c ~/clusters/mycluster/furyctl.yaml)"
`,
		PreRun: func(cmd *cobra.Command, _ []string) {
			toolsPreRun(cmd, flags.CommandEnv)
		},
		Run: func(_ *cobra.Command, args []string) {
			if err := runEnv(args); err != nil {
				execFail(err)
			}
		},
	}

	addToolsFlags(envCmd)

	return envCmd
}

func runEnv(args []string) error {
	if len(args) > 0 {
		return errEnvArgs
	}

	if err := airgap.MaybePrepare(); err != nil {
		return fmt.Errorf("error preparing air-gapped bundle: %w", err)
	}

	dirs, env, err := pinnedToolDirs()
	if err != nil {
		return err
	}

	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Printf("export %s=%s\n", k, shellQuote(env[k]))
	}

	fmt.Printf("export PATH=%s:\"$PATH\"\n", shellQuote(strings.Join(dirs, string(os.PathListSeparator))))

	return nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
