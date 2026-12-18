// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/internal/airgap"
	"github.com/sighupio/furyctl/internal/flags"
	"github.com/sighupio/furyctl/internal/git"
	"github.com/sighupio/furyctl/internal/tool/mise"
	osx "github.com/sighupio/furyctl/internal/x/os"
	"github.com/sighupio/furyctl/pkg/dependencies"
	dist "github.com/sighupio/furyctl/pkg/distribution"
	netx "github.com/sighupio/furyctl/pkg/x/net"
)

var (
	errExecUsage    = errors.New("give the command after --, for example: furyctl exec -- kubectl get pods")
	errExecPrintEnv = errors.New("--print-env runs no command, remove the command after --")
	errExecMissing  = errors.New("run 'furyctl download dependencies' first")

	// A bundle of an older furyctl has no ansible wrapper scripts, and offline the download hint cannot work.
	errExecMissingBundle = errors.New("the air-gapped bundle does not contain all the tools. A bundle of an " +
		"older furyctl does not contain the ansible wrapper scripts. Create the bundle again with " +
		"'furyctl download air-gapped-bundle' of this furyctl version")

	errExecOutdirInData = errors.New("is in a .furyctl folder. A relative outdir is relative to the current " +
		"folder. Give the output folder of the cluster with --outdir, or make outdir absolute")
)

func NewExecCmd() *cobra.Command {
	execCmd := &cobra.Command{
		Use:     "exec [flags] -- <command> [arguments]",
		Aliases: []string{"x"},
		Short:   "Run a command with the tools that furyctl uses for the cluster",
		Long: "Run a command with the tools that furyctl downloads for the cluster in PATH, for example kubectl, " +
			"helm, kustomize and ansible. These are the versions of the SIGHUP Distribution version in the " +
			"configuration file, with the same patches and the same distribution flags as the other commands.\n" +
			"Write the command after \"--\". The pinned tools come before the other entries of PATH, so a script " +
			"or a shell also uses them. HELM_PLUGINS points to the helm plugins of furyctl.\n" +
			"The command runs in the current folder. Some tools read files there: for example, ansible reads " +
			"ansible.cfg and hosts.yaml in the phase folders under .furyctl. To run them in a phase folder, give " +
			"the path of the configuration file with -c. With --workdir, the command runs in that folder.\n" +
			"With --print-env, furyctl runs no command. It prints the export lines of the same environment for a " +
			"POSIX shell, for example bash or zsh. Give them to eval to use the pinned tools in the current shell " +
			"until it exits. Your shell configuration runs before them, so it cannot put other versions first.\n" +
			"If a tool is missing, run \"furyctl download dependencies\" first.",
		Example: `  # Run the kubectl version of the cluster
  furyctl exec -- kubectl get nodes

  # Run the helm version of the cluster, with the short alias "x"
  furyctl x -- helm list -A

  # Use the tools of another configuration file
  furyctl x -c mycluster.yaml -- kubectl get pods -A

  # Run the ansible and the collections that furyctl uses, with the inventory of the kubernetes phase
  cd ~/.furyctl/mycluster/kubernetes
  furyctl x -c ~/clusters/mycluster/furyctl.yaml -- ansible all -m ping

  # Run a pipeline with the pinned tools
  furyctl x -- sh -c 'kustomize build . | kubectl diff -f -'

  # Open a shell with the pinned tools in PATH. An interactive shell reads its configuration files,
  # which can put other versions first in PATH: use --print-env for an interactive shell
  furyctl x -- $SHELL

  # Use the pinned tools in the current shell, until it exits
  eval "$(furyctl x --print-env)"
`,
		PreRun: func(cmd *cobra.Command, _ []string) {
			if err := viper.BindPFlags(cmd.Flags()); err != nil {
				execFail(fmt.Errorf("error while binding flags: %w", err))
			}

			if err := flags.LoadAndMergeCommandFlags("exec"); err != nil {
				execFail(fmt.Errorf("failed to load flags from configuration: %w", err))
			}

			// The terminal log of furyctl is stdout, so an info or warning line, for example of the
			// air-gapped bundle, goes into the output of the command. --debug keeps all the lines.
			if !viper.GetBool("debug") {
				logrus.SetLevel(logrus.ErrorLevel)
			}
		},
		Run: func(cmd *cobra.Command, args []string) {
			// On success, syscall.Exec does not return: the command replaces furyctl.
			if err := runExec(cmd, args); err != nil {
				execFail(err)
			}
		},
	}

	execCmd.Flags().StringP("config", "c", "furyctl.yaml", "Path to the configuration file")
	execCmd.Flags().StringP("bin-path", "b", "", "Path to the folder where all the dependencies' binaries are installed")
	execCmd.Flags().String("distro-location", "", "Location where to download schemas, defaults and the "+
		"distribution manifests from. It can either be a local path (eg: /path/to/distribution) or a remote URL "+
		"(eg: git::git@github.com:sighupio/distribution?depth=1&ref=BRANCH_NAME). Any format supported by "+
		"hashicorp/go-getter can be used")
	execCmd.Flags().String("distro-patches", "", "Location where the distribution's user-made patches can be "+
		"downloaded from. This can be either a local path (eg: /path/to/distro-patches) or a remote URL "+
		"(eg: git::git@github.com:your-org/distro-patches?depth=1&ref=BRANCH_NAME). Any format supported by "+
		"hashicorp/go-getter can be used. Patches within this location must be in a folder named after the "+
		"distribution version (eg: v1.29.0) and must have the same structure as the distribution's repository")
	execCmd.Flags().Bool("print-env", false, "Print the export lines of the environment for eval in a POSIX shell, "+
		"and run no command")
	airgap.RegisterFlags(execCmd)

	return execCmd
}

// execFail writes err to stderr, in the format of the furyctl terminal log, and exits. The furyctl logs and
// main.go write errors to stdout, where they would go into the pipe of the command, for example
// `furyctl x -- kubectl get pods -o json | jq`.
func execFail(err error) {
	noTTY := viper.GetBool("no-tty")

	stderr := &logrus.Logger{
		Out:       os.Stderr,
		Formatter: &logrus.TextFormatter{DisableTimestamp: true, ForceColors: !noTTY, DisableColors: noTTY},
		Level:     logrus.ErrorLevel,
	}

	stderr.Error(err)

	osx.RemoveTempDirs()

	os.Exit(1) //nolint:revive // exec stops here, main.go would write the error to stdout.
}

func runExec(cmd *cobra.Command, args []string) error {
	printEnv := viper.GetBool("print-env")

	if printEnv && len(args) > 0 {
		return errExecPrintEnv
	}

	if !printEnv && (cmd.ArgsLenAtDash() != 0 || len(args) == 0) {
		return errExecUsage
	}

	if err := airgap.MaybePrepare(); err != nil {
		return fmt.Errorf("error preparing air-gapped bundle: %w", err)
	}

	dirs, env, err := pinnedToolDirs()
	if err != nil {
		return err
	}

	if printEnv {
		for _, k := range slices.Sorted(maps.Keys(env)) {
			fmt.Printf("export %s=%s\n", k, shellQuote(env[k]))
		}

		fmt.Printf("export PATH=%s:\"$PATH\"\n", shellQuote(strings.Join(dirs, string(os.PathListSeparator))))

		return nil
	}

	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return fmt.Errorf("error setting %s: %w", k, err)
		}
	}

	if err := os.Setenv("PATH", strings.Join(append(dirs, os.Getenv("PATH")), string(os.PathListSeparator))); err != nil {
		return fmt.Errorf("error setting PATH: %w", err)
	}

	bin, err := exec.LookPath(args[0])
	if err != nil {
		return fmt.Errorf("error finding command: %w", err)
	}

	// The command replaces furyctl, so the deferred cleanup of main.go does not run.
	osx.RemoveTempDirs()

	// No log line with the command: its arguments can contain secrets, and the log files would become a
	// second shell history.
	return syscall.Exec(bin, args, os.Environ()) //nolint:wrapcheck // Runs what the user asked.
}

// pinnedToolDirs returns the folders of the pinned tools of the cluster, and the environment variables that
// furyctl sets for them. It downloads the distribution as the other commands do, from the cache if possible.
func pinnedToolDirs() ([]string, map[string]string, error) {
	outDir := viper.GetString("outdir")

	// A relative outdir, run from a phase folder such as .furyctl/<cluster>/kubernetes, points into the data
	// of furyctl. Then the tools are missing, and the "download dependencies" hint is wrong. An outdir in
	// .furyctl that has tools is a choice of the user, as apply accepts it.
	if _, err := os.Stat(filepath.Join(outDir, ".furyctl", "bin")); err != nil &&
		slices.Contains(strings.Split(filepath.ToSlash(outDir), "/"), ".furyctl") {
		return nil, nil, fmt.Errorf("the output folder %s %w", outDir, errExecOutdirInData)
	}

	binPath := viper.GetString("bin-path")
	if binPath == "" {
		binPath = filepath.Join(outDir, ".furyctl", "bin")
	}

	binPath, err := filepath.Abs(binPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error getting the absolute path of the bin folder: %w", err)
	}

	gitProtocol, err := git.ParseProtocol(viper.GetString("git-protocol"))
	if err != nil {
		return nil, nil, fmt.Errorf("error parsing --git-protocol: %w", err)
	}

	distroLocation := viper.GetString("distro-location")

	distroPatches := viper.GetString("distro-patches")
	if distroPatches != "" {
		if distroPatches, err = filepath.Abs(distroPatches); err != nil {
			return nil, nil, fmt.Errorf("error getting the absolute path of the distribution patches: %w", err)
		}
	}

	client := netx.NewGoGetterClient()

	distrodl := dist.NewDownloader(client, gitProtocol, distroPatches)
	if distroLocation == "" {
		distrodl = dist.NewCachingDownloader(client, outDir, gitProtocol, distroPatches)
	}

	dres, err := distrodl.Download(distroLocation, viper.GetString("config"))
	if err != nil {
		return nil, nil, fmt.Errorf("error downloading the distribution: %w", err)
	}

	tools := dependencies.ToolsForKind(dres.DistroManifest, dres.MinimalConf.Kind)
	pluginsDir := mise.HelmPluginsDir(binPath)
	names := slices.Sorted(maps.Keys(tools))
	dirs := make([]string, 0, len(names))
	env := map[string]string{}

	var missing []string

	for _, name := range names {
		dir := dependencies.ToolDir(binPath, name, tools[name])
		if _, err := os.Stat(dir); err != nil {
			missing = append(missing, name+" "+tools[name])

			continue
		}

		dirs = append(dirs, dir)
		maps.Copy(env, mise.Env(name, pluginsDir))
	}

	if len(missing) > 0 {
		hint := errExecMissing
		if viper.GetString("airgap-bundle") != "" {
			hint = errExecMissingBundle
		}

		return nil, nil, fmt.Errorf("%w. These tools are missing in %s: %s",
			hint, binPath, strings.Join(missing, ", "))
	}

	return dirs, env, nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
