// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package distribution

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/configs"
	"github.com/sighupio/furyctl/internal/apis/config"
	idist "github.com/sighupio/furyctl/internal/distribution"
	"github.com/sighupio/furyctl/internal/git"
	"github.com/sighupio/furyctl/internal/semver"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	gogetterx "github.com/sighupio/furyctl/internal/x/go-getter"
	iox "github.com/sighupio/furyctl/internal/x/io"
	osx "github.com/sighupio/furyctl/internal/x/os"
	netx "github.com/sighupio/furyctl/pkg/x/net"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

const (
	DefaultBaseURL = "git::%s/fury-distribution?ref=%s&depth=1"

	// SourcesAuto is the default value of --sources: ResolveSources picks oci or git from the SD version.
	SourcesAuto = "auto"
	// SourcesGit is the value of --sources that reads the SD artifacts from git.
	SourcesGit = "git"
	// SourcesOCI is the value of --sources that reads the SD artifacts from gogetterx.OCIRegistry.
	SourcesOCI = "oci"
)

// ResolveSources gives the source for sources auto: oci when the SD version has idist.FeatureOCIArtifacts, else git.
// --distro-location does not change it: the versions of its kfd.yaml select the source of each module.
func ResolveSources(sources, distributionVersion string) string {
	if sources != SourcesAuto {
		return sources
	}

	if releaseRegexp.MatchString(distributionVersion) &&
		idist.HasFeature(config.KFD{Version: distributionVersion}, idist.FeatureOCIArtifacts) {
		return SourcesOCI
	}

	return SourcesGit
}

// OCIRef gives oci://registry.sighup.io/sd/<repo>:<version> when sources is oci and version is semver.
// Any other version, for example a branch, keeps git.
func OCIRef(sources, repo, version string) (string, bool) {
	if sources != SourcesOCI || !releaseRegexp.MatchString(version) {
		return "", false
	}

	return fmt.Sprintf("oci://%s/sd/%s:%s", gogetterx.OCIRegistry, repo, version), true
}

// OCIError adds the source rule and the solution to the error of an OCI download.
func OCIError(err error) error {
	return fmt.Errorf("%w. With sources oci, or auto (the default) from SD v1.35.2, furyctl reads the SD artifacts "+
		"from %s/sd and does not use git. "+
		"To use git, set sources to git with --sources, flags.global.sources in furyctl.yaml or FURYCTL_SOURCES",
		err, gogetterx.OCIRegistry)
}

var (
	// Sources is the value of --sources. The root command sets it one time at start, as execx.LogDir, and
	// DoDownload changes auto to the resolved source before anything reads it.
	Sources = SourcesAuto //nolint:gochecknoglobals // See above.

	// A full semver tag. The NewVersion function also accepts a branch or a commit that starts with a number.
	releaseRegexp = regexp.MustCompile("^" + semver.Regex + "$")

	ErrCannotDownloadDistribution = errors.New("cannot download distribution")
	ErrChangingFilePermissions    = errors.New("error changing file permissions")
	ErrCreatingTempDir            = errors.New("error creating temp dir")
	ErrDownloadingFolder          = errors.New("error downloading folder")
	ErrMergeCompleteConfig        = errors.New("error merging complete config")
	ErrMergeDistroConfig          = errors.New("error merging distribution config")
	ErrRenamingFile               = errors.New("error renaming file")
	ErrResolvingAbsPath           = errors.New("error resolving absolute path")
	ErrValidateConfig             = errors.New("error validating config")
	ErrWriteFile                  = errors.New("error writing file")
	ErrYamlMarshalFile            = errors.New("error marshaling yaml file")
	ErrYamlUnmarshalFile          = errors.New("error unmarshaling yaml file")
	ErrUnsupportedVersion         = errors.New("unsupported SD version")
)

type Downloader struct {
	client                  netx.Client
	validate                *validator.Validate
	gitProtocol             git.Protocol
	customDistroPatchesPath string
}

func NewCachingDownloader(
	client netx.Client,
	outDir string,
	gitProtocol git.Protocol,
	customDistroPatchesPath string,
) *Downloader {
	return NewDownloader(
		netx.WithLocalCache(client, filepath.Join(outDir, ".furyctl", "cache")),
		gitProtocol,
		customDistroPatchesPath,
	)
}

func NewDownloader(client netx.Client, gitProtocol git.Protocol, customDistroPatchesPath string) *Downloader {
	return &Downloader{
		client:                  client,
		validate:                config.NewValidator(),
		gitProtocol:             gitProtocol,
		customDistroPatchesPath: customDistroPatchesPath,
	}
}

type DownloadResult struct {
	RepoPath       string
	MinimalConf    config.Furyctl
	DistroManifest config.KFD
}

func (d *Downloader) Download(
	distroLocation string,
	furyctlConfPath string,
) (DownloadResult, error) {
	minimalConf, err := yamlx.FromFileV3[config.Furyctl](furyctlConfPath)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("%w: %w", ErrYamlUnmarshalFile, err)
	}

	compatChecker, err := idist.NewCompatibilityChecker(minimalConf.Spec.DistributionVersion, minimalConf.Kind)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("%w: %w", ErrCannotDownloadDistribution, err)
	}

	if !compatChecker.IsCompatible() {
		logrus.Warnf("The specified SD version %s is not supported by this version of furyctl, "+
			"please upgrade furyctl to the latest version or use a supported SD version. "+
			"Run `furyctl get supported-versions` for a compatibility matrix.",
			minimalConf.Spec.DistributionVersion)
	}

	result, err := d.DoDownload(distroLocation, minimalConf)
	if err != nil {
		// A failed OCI download writes nothing to the cache, so the cache stays.
		if errors.Is(err, gogetterx.ErrOCI) {
			return result, err
		}

		if errClear := d.client.Clear(); errClear != nil {
			logrus.Error(errClear)

			return DownloadResult{}, fmt.Errorf("%w: %w", ErrCannotDownloadDistribution, err)
		}

		return result, err
	}

	return result, nil
}

func (d *Downloader) DoDownload(
	distroLocation string,
	minimalConf config.Furyctl,
) (DownloadResult, error) {
	url := distroLocation

	if resolved := ResolveSources(Sources, minimalConf.Spec.DistributionVersion); resolved != Sources {
		logrus.Debugf("Sources %s resolved to %s for SD %s", Sources, resolved, minimalConf.Spec.DistributionVersion)

		Sources = resolved
	}

	protocol, err := git.RepoPrefixByProtocol(d.gitProtocol)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("%w: %w", ErrCannotDownloadDistribution, err)
	}

	if distroLocation == "" {
		url = fmt.Sprintf(DefaultBaseURL, protocol, minimalConf.Spec.DistributionVersion)

		if ref, ok := OCIRef(Sources, "distribution", minimalConf.Spec.DistributionVersion); ok {
			logrus.Infof("Downloading distribution %s from %s", minimalConf.Spec.DistributionVersion, ref)

			url = ref
		}
	}

	if strings.HasPrefix(url, ".") {
		var err error
		if url, err = filepath.Abs(url); err != nil {
			return DownloadResult{}, fmt.Errorf("%w: %v", ErrResolvingAbsPath, err)
		}
	}

	baseDst, err := os.MkdirTemp("", "furyctl-")
	if err != nil {
		return DownloadResult{}, fmt.Errorf("%w: %v", ErrCreatingTempDir, err)
	}

	// The callers read the templates from RepoPath until furyctl exits. The registration comes
	// before the download, so that a failed or stopped download is also removed.
	osx.RegisterTempDir(baseDst)

	src := url
	dst := filepath.Join(baseDst, "data")
	logrus.Debugf("Downloading distribution from %s to %s", src, dst)

	// The distribution has no dot file at its top that furyctl reads. A local checkout can have big
	// dot folders there, for example .git, and a copy of them file by file is slow.
	client := d.client
	if c, ok := client.(netx.TopDotSkipper); ok {
		client = c.WithoutTopDotFiles()
	}

	if err := client.Download(src, dst); err != nil {
		if distroLocation == "" && strings.HasPrefix(src, "oci://") {
			return DownloadResult{}, OCIError(err)
		}

		if errors.Is(err, netx.ErrDownloadOptionsExhausted) {
			if distroLocation == "" {
				msg := "try another version from the official repository"
				if !strings.HasPrefix(minimalConf.Spec.DistributionVersion, "v") {
					msg = fmt.Sprintf(
						"versions usually have the `v` prefix as in `v%s`, you may want to try adding the prefix or %s",
						minimalConf.Spec.DistributionVersion,
						msg,
					)
				}

				return DownloadResult{}, fmt.Errorf("%w: seems like the specified version "+
					"%s does not exist, %v",
					ErrUnsupportedVersion,
					minimalConf.Spec.DistributionVersion,
					msg,
				)
			}

			return DownloadResult{}, fmt.Errorf("%w: seems like the specified location %s"+
				" does not exist, try another version from the official repository",
				ErrUnsupportedVersion,
				url,
			)
		}

		return DownloadResult{}, fmt.Errorf("%w '%s': %v", ErrDownloadingFolder, src, err)
	}

	kfdPath := filepath.Join(dst, "kfd.yaml")

	_, err = os.Stat(kfdPath)
	if os.IsNotExist(err) {
		if distroLocation == "" {
			return DownloadResult{}, fmt.Errorf("%w: %s is not supported by furyctl, "+
				"try another version or use flag --distro-location to specify a custom location",
				ErrUnsupportedVersion,
				minimalConf.Spec.DistributionVersion,
			)
		}

		return DownloadResult{}, fmt.Errorf("%w: seems like %s is not supported by furyctl, "+
			"try another version from the official repository",
			ErrUnsupportedVersion,
			distroLocation,
		)
	}

	kfdManifest, err := yamlx.FromFileV3[config.KFD](kfdPath)
	if err != nil {
		return DownloadResult{}, err
	}

	if err := d.validate.Struct(kfdManifest); err != nil {
		return DownloadResult{}, fmt.Errorf("invalid kfd config: %w", err)
	}

	if err := d.applyCompatibilityPatches(kfdManifest, dst); err != nil {
		return DownloadResult{}, fmt.Errorf("error applying compat patches: %w", err)
	}

	if d.customDistroPatchesPath != "" {
		if err := d.applyCustomCompatibilityPatches(kfdManifest, dst); err != nil {
			return DownloadResult{}, fmt.Errorf("error applying custom compat patches: %w", err)
		}
	}

	postPatchkfdManifest, err := yamlx.FromFileV3[config.KFD](kfdPath)
	if err != nil {
		return DownloadResult{}, err
	}

	return DownloadResult{
		RepoPath:       dst,
		MinimalConf:    minimalConf,
		DistroManifest: postPatchkfdManifest,
	}, nil
}

func (d *Downloader) applyCustomCompatibilityPatches(kfdManifest config.KFD, dst string) error {
	tmpDir, err := os.MkdirTemp("", "furyctl-custom-distro-patches-")
	if err != nil {
		return fmt.Errorf("error creating temp dir: %w", err)
	}

	defer os.RemoveAll(tmpDir)

	// After a signal, the download does not return, so the defer does not run.
	osx.RegisterTempDir(tmpDir)

	if err := d.client.ClearItem(d.customDistroPatchesPath); err != nil {
		return fmt.Errorf("%w '%s': %w", ErrCannotDownloadDistribution, d.customDistroPatchesPath, err)
	}

	if err := d.client.Download(d.customDistroPatchesPath, tmpDir); err != nil {
		return fmt.Errorf("%w '%s': %w", ErrDownloadingFolder, d.customDistroPatchesPath, err)
	}

	patchesPath := path.Join(tmpDir, strings.ToLower(kfdManifest.Version))

	info, err := os.Stat(patchesPath)
	if err != nil {
		if os.IsNotExist(err) {
			logrus.Warnf("Cannot find a custom distribution patches directory for version %s in %s, skipping...",
				kfdManifest.Version,
				d.customDistroPatchesPath,
			)

			return nil
		}

		return fmt.Errorf("error getting custom distribution patches directory info: %w", err)
	}

	if !info.IsDir() {
		return fmt.Errorf("custom distribution patches location is not a directory: %w", err)
	}

	fsPatches, err := fs.Sub(os.DirFS(patchesPath), ".")
	if err != nil {
		return fmt.Errorf("error reading custom distribution patches directory: %w", err)
	}

	if err := copyPatches(fsPatches, dst); err != nil {
		return fmt.Errorf("error copying custom distribution patches directory files: %w", err)
	}

	return nil
}

func (*Downloader) applyCompatibilityPatches(kfdManifest config.KFD, dst string) error {
	patchesPath := path.Join("patches", strings.ToLower(kfdManifest.Version))

	subFS, err := fs.Sub(configs.Tpl, patchesPath)
	if err != nil {
		return fmt.Errorf("error getting subfs: %w", err)
	}

	finfo, err := fs.Stat(subFS, ".")
	if err != nil {
		if pathErr, ok := errors.AsType[*fs.PathError](err); ok && pathErr != nil {
			return nil //nolint:nilerr // A missing patch directory means there are no compatibility patches to apply.
		}

		return fmt.Errorf("error getting subfs stat: %w", err)
	}

	if finfo.IsDir() {
		if err := copyPatches(subFS, dst); err != nil {
			return fmt.Errorf("error copying template files: %w", err)
		}
	}

	logrus.Infof("Compatibility patches applied for %s", kfdManifest.Version)

	return nil
}

// copyPatches copies the patches to dst, the temporary folder of the distribution.
func copyPatches(src fs.FS, dst string) error {
	return execx.Track(func(ctx context.Context) error { //nolint:wrapcheck // The callers wrap it.
		return iox.CopyRecursiveContext(ctx, src, dst)
	})
}
