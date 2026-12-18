// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package vpn holds the common flags of the VPN commands (create/delete vpn-client, get vpn-clients,
// renew vpn-server-certificate) and the setup that leads them to the cluster's VPN PKI.
package vpn

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/sighupio/furyctl/internal/airgap"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/config"
	"github.com/sighupio/furyctl/internal/flags"
	"github.com/sighupio/furyctl/internal/git"
	"github.com/sighupio/furyctl/internal/vpnpki"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	statusx "github.com/sighupio/furyctl/internal/x/status"
	"github.com/sighupio/furyctl/pkg/dependencies"
	dist "github.com/sighupio/furyctl/pkg/distribution"
	netx "github.com/sighupio/furyctl/pkg/x/net"
)

var (
	ErrParsingFlag                = errors.New("error while parsing flag")
	ErrDownloadDependenciesFailed = errors.New("dependencies download failed")
	ErrInvalidArguments           = errors.New("invalid arguments")
)

// PreRun binds the flags and merges the ones in furyctl.yaml for the command group (create, get...).
func PreRun(group string) func(cmd *cobra.Command, _ []string) {
	return func(cmd *cobra.Command, _ []string) {
		if err := viper.BindPFlags(cmd.Flags()); err != nil {
			logrus.Fatalf("error while binding flags: %v", err)
		}

		if err := flags.LoadAndMergeCommandFlags(group); err != nil {
			logrus.Fatalf("failed to load flags from configuration: %v", err)
		}
	}
}

// AddCommonFlags adds the flags every VPN command has, the same as the other cluster commands.
func AddCommonFlags(cmd *cobra.Command) {
	cmd.Flags().StringP(
		"bin-path",
		"b",
		"",
		"Path to the folder where all the dependencies' binaries are downloaded",
	)

	cmd.Flags().StringP(
		"config",
		"c",
		"furyctl.yaml",
		"Path to the configuration file",
	)

	cmd.Flags().StringP(
		"distro-location",
		"",
		"",
		"Location where to download schemas, defaults and the distribution manifests from. "+
			"It can either be a local path (eg: /path/to/distribution) or "+
			"a remote URL (eg: git::git@github.com:sighupio/distribution?depth=1&ref=BRANCH_NAME). "+
			"Any format supported by hashicorp/go-getter can be used",
	)

	cmd.Flags().Bool(
		"skip-deps-download",
		false,
		"Skip downloading the distribution modules, installers and binaries",
	)

	airgap.RegisterFlags(cmd)

	cmd.Flags().Bool(
		"skip-deps-validation",
		false,
		"Skip validating dependencies",
	)
}

// Manager loads the cluster configuration and its distribution, then returns the cluster's VPN PKI
// manager and VPN servers through the cluster.VPNManager of the kind. The verb (create, delete,
// renew) titles the status reports of the command, and an empty verb sends none, as the other get
// commands do.
func Manager(verb string) (*vpnpki.Manager, []vpnpki.Server, error) {
	// Air-gapped: extract --airgap-bundle (if set) and rewire to run offline before reading flags.
	if err := airgap.MaybePrepare(); err != nil {
		return nil, nil, fmt.Errorf("error preparing air-gapped bundle: %w", err)
	}

	binPath := viper.GetString("bin-path")
	debug := viper.GetBool("debug")
	distroLocation := viper.GetString("distro-location")
	furyctlPath := viper.GetString("config")
	gitProtocol := viper.GetString("git-protocol")
	outDir := viper.GetString("outdir")
	skipDepsDownload := viper.GetBool("skip-deps-download")
	skipDepsValidation := viper.GetBool("skip-deps-validation")

	furyctlPath, err := filepath.Abs(furyctlPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error while getting config directory: %w", err)
	}

	if binPath == "" {
		binPath = path.Join(outDir, ".furyctl", "bin")
	} else {
		binPath, err = filepath.Abs(binPath)
		if err != nil {
			return nil, nil, fmt.Errorf("error while getting absolute path for bin folder: %w", err)
		}
	}

	typedGitProtocol, err := git.ParseProtocol(gitProtocol)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrParsingFlag, err)
	}

	execx.Debug = debug

	executor := execx.NewStdExecutor()
	depsvl := dependencies.NewValidator(executor, binPath, furyctlPath)
	client := netx.NewGoGetterClient()

	var distrodl *dist.Downloader

	if distroLocation == "" {
		distrodl = dist.NewCachingDownloader(client, outDir, typedGitProtocol, "")
	} else {
		distrodl = dist.NewDownloader(client, typedGitProtocol, "")
	}

	if verb != "" {
		statusx.Start(verb, execx.NoTTY)
	}

	if err := depsvl.ValidateBaseReqs(); err != nil {
		return nil, nil, fmt.Errorf("error while validating requirements: %w", err)
	}

	statusx.Working("Downloading the distribution", -1)
	logrus.Info("Downloading distribution...")

	res, err := distrodl.Download(distroLocation, furyctlPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error while downloading distribution: %w", err)
	}

	if verb != "" {
		statusx.SetTitle(verb + " " + res.MinimalConf.Metadata.Name)
	}

	logrus.Info("Validating configuration file...")

	if err := config.Validate(furyctlPath, res.RepoPath); err != nil {
		return nil, nil, fmt.Errorf("error while validating configuration file: %w", err)
	}

	basePath := path.Join(outDir, ".furyctl", res.MinimalConf.Metadata.Name)

	if !skipDepsDownload {
		statusx.Working("Downloading the dependencies", -1)
		logrus.Info("Downloading dependencies...")

		depsdl := dependencies.NewCachingDownloader(client, outDir, basePath, binPath, typedGitProtocol)
		if _, err := depsdl.DownloadTools(res.DistroManifest, res.MinimalConf.Kind); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrDownloadDependenciesFailed, err)
		}
	} else {
		logrus.Info("Dependencies download skipped")
	}

	if !skipDepsValidation {
		logrus.Info("Validating dependencies...")

		if err := depsvl.Validate(res); err != nil {
			return nil, nil, fmt.Errorf("error while validating dependencies: %w", err)
		}
	} else {
		logrus.Info("Dependencies validation skipped")
	}

	statusx.Working("Reading the VPN configuration of the cluster", -1)
	logrus.Info("Reading the VPN configuration of the cluster...")

	vpnManager, err := cluster.NewVPNManager(
		res.MinimalConf,
		res.DistroManifest,
		res.RepoPath,
		furyctlPath,
		basePath,
		binPath,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("error while creating the VPN manager: %w", err)
	}

	// The distribution download above takes no context, so Open starts a new one as the other
	// commands do.
	manager, servers, err := vpnManager.Open(context.Background())
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // the errors are already explained.
	}

	return manager, servers, nil
}
