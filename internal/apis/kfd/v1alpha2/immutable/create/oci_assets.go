// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	"github.com/sighupio/furyctl/internal/cluster"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	gogetterx "github.com/sighupio/furyctl/internal/x/go-getter"
	dist "github.com/sighupio/furyctl/pkg/distribution"
	netx "github.com/sighupio/furyctl/pkg/x/net"
)

var ErrNoSHA256Pin = errors.New("immutable.yaml has no sha256 for the file, so furyctl cannot find it in the registry")

// ociAssetsDir gives the folder of the sysext and Flatcar files on the furyctl machine when they come from the SD
// registry: when the source is oci (--sources=oci, or auto from SD v1.35.2) and the installer is a release. The
// roles then copy the files to the nodes. Otherwise it is empty, and the nodes download the url fields of
// immutable.yaml.
func ociAssetsDir(phasePath, installerVersion string) string {
	if _, ok := dist.OCIRef(dist.Sources, "installers/immutable", installerVersion); !ok {
		return ""
	}

	dir := filepath.Join(phasePath, "..", cluster.OperationPhaseInfrastructure, "server", "assets")
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	return dir
}

// nodesPullUpgradeAssets tells whether the upgrade roles pull the sysext and Flatcar files on each node with
// containerd. With spec.infrastructure.upgradeFiles.source furyctl, furyctl downloads them and the roles copy them to
// the nodes: this is for a registry mirror that cannot hold the SD artifacts.
func nodesPullUpgradeAssets(upgradeFiles *public.SpecInfrastructureUpgradeFiles) bool {
	return upgradeFiles == nil || upgradeFiles.Source == nil || *upgradeFiles.Source != "furyctl"
}

// addUpgradeAssetsVars tells the upgrade roles where to get the files: assets_registry when the nodes pull them,
// assets_dir when furyctl downloads them. With the git sources it adds nothing, and the nodes download the url fields.
func addUpgradeAssetsVars(
	vars map[any]any,
	phasePath, installerVersion string,
	upgradeFiles *public.SpecInfrastructureUpgradeFiles,
) {
	dir := ociAssetsDir(phasePath, installerVersion)

	switch {
	case dir == "":
		if upgradeFiles != nil {
			logrus.Warn("spec.infrastructure.upgradeFiles has no effect: the Immutable installer does not come from " +
				"the SD registry, so the nodes download the url fields of immutable.yaml")
		}
	case nodesPullUpgradeAssets(upgradeFiles):
		vars["assets_registry"] = gogetterx.OCIRegistry
	default:
		vars["assets_dir"] = dir
	}
}

// ociArch gives the OCI architecture of an immutable.yaml architecture.
func ociArch(arch string) string {
	if arch == "x86-64" {
		return "amd64"
	}

	return arch
}

func sysextFile(assetsDir string, pkg sysextPackage, arch string) string {
	return filepath.Join(assetsDir, "extensions", fmt.Sprintf("%s-%s-%s.raw", pkg.Name, pkg.Version, arch))
}

// pullSysext downloads sd/sysext/<name>:<version>.
func pullSysext(pkg sysextPackage, arch, dst string) error {
	ref := fmt.Sprintf("%s/sd/sysext/%s:%s", gogetterx.OCIRegistry, pkg.Name, pkg.Version)

	return pullPinned(ref, arch, pkg.Arch[arch].SHA256, dst)
}

// pullFlatcar downloads one file of sd/flatcar/<repo>:<version>, where repo is boot or update.
func pullFlatcar(repo, version, arch string, a flatcarArtifact, dst string) error {
	ref := fmt.Sprintf("%s/sd/flatcar/%s:%s", gogetterx.OCIRegistry, repo, version)

	return pullPinned(ref, arch, a.SHA256, dst)
}

// pullSignature downloads the image .sig of sd/flatcar/boot:<version>, by its pin or else by its file name.
func pullSignature(version, arch string, a flatcarArtifact, dst string) error {
	return pull(fmt.Sprintf("%s/sd/flatcar/boot:%s", gogetterx.OCIRegistry, version), arch, a.SHA256, dst)
}

func pullPinned(ref, arch, sha256Hex, dst string) error {
	if sha256Hex == "" {
		return fmt.Errorf("%w: %s (%s)", ErrNoSHA256Pin, ref, arch)
	}

	return pull(ref, arch, sha256Hex, dst)
}

func pull(ref, arch, sha256Hex, dst string) error {
	logrus.Debugf("Downloading %s for %s to %s", ref, arch, dst)

	// In Track, Ctrl-C cancels the download and PullFile removes its temporary file before furyctl exits.
	if err := execx.Track(func(ctx context.Context) error {
		return gogetterx.PullFile(ctx, ref, ociArch(arch), sha256Hex, dst, false, netx.NewProgressTracker())
	}); err != nil {
		return fmt.Errorf("cannot download the %s file of %s: %w", arch, ref, dist.OCIError(err))
	}

	return nil
}

// downloadUpgradeAssets downloads the files that the upgrade roles copy to the nodes, when furyctl gets them from the
// SD registry: the sysexts and the Flatcar update payload of each architecture of the nodes. A file that is already
// there with its sha256 is not downloaded again, so the second phase of an upgrade downloads nothing.
func downloadUpgradeAssets(phasePath string, kfd config.KFD, infra public.SpecInfrastructure) error {
	assetsDir := ociAssetsDir(phasePath, kfd.Kubernetes.Immutable.Installer)
	if assetsDir == "" || nodesPullUpgradeAssets(infra.UpgradeFiles) {
		return nil
	}

	a, err := selectImmutableAssets(phasePath, kfd.Kubernetes.Immutable.Version)
	if err != nil {
		return fmt.Errorf("error getting immutable assets: %w", err)
	}

	for _, arch := range usedArchitectures(infra.Nodes) {
		logrus.Infof("Downloading the sysext and Flatcar %s update files for %s...", a.Flatcar.Version, arch)

		for _, pkg := range a.Sysext {
			if _, ok := pkg.Arch[arch]; !ok {
				continue
			}

			if err := pullSysext(pkg, arch, sysextFile(assetsDir, pkg, arch)); err != nil {
				return err
			}
		}

		update := a.Flatcar.Arch[arch].Update
		if update.Filename == "" {
			continue
		}

		dst := filepath.Join(assetsDir, "flatcar", arch, a.Flatcar.Version, update.Filename)
		if err := pullFlatcar("update", a.Flatcar.Version, arch, update, dst); err != nil {
			return err
		}
	}

	return nil
}
