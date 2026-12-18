// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dependencies

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/distribution"
	"github.com/sighupio/furyctl/internal/git"
	"github.com/sighupio/furyctl/internal/semver"
	"github.com/sighupio/furyctl/internal/tool/mise"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	iox "github.com/sighupio/furyctl/internal/x/io"
	osx "github.com/sighupio/furyctl/internal/x/os"
	dist "github.com/sighupio/furyctl/pkg/distribution"
	netx "github.com/sighupio/furyctl/pkg/x/net"
)

const (
	downloadsTimeout = 5 * time.Minute

	// The ansibleWrapper script runs an entry point of the pinned ansible as the ansible runner does: through the venv
	// python (the entry point's own first line holds the absolute path of the build host), with only the
	// pinned collections. Paths are relative to the script, so a moved air-gapped bundle works.
	ansibleWrapper = `#!/bin/sh
d=$(dirname "$0")/..
ANSIBLE_COLLECTIONS_PATH="$d/collections" exec "$d/venv/bin/python" "$d/venv/bin/%s" "$@"
`
)

var (
	ErrDownloadingModule  = errors.New("error downloading module")
	ErrDownloadTimeout    = errors.New("timeout while downloading")
	ErrModuleHasNoVersion = errors.New("module has no version")
	ErrModuleHasNoName    = errors.New("module has no name")
	ErrModuleNotFound     = errors.New("module not found")
)

type Downloader struct {
	client      netx.Client
	basePath    string
	binPath     string
	gitProtocol git.Protocol
}

func NewCachingDownloader(client netx.Client, outDir, basePath, binPath string, gitProtocol git.Protocol) *Downloader {
	return NewDownloader(netx.WithLocalCache(
		client,
		filepath.Join(outDir, ".furyctl", "cache")),
		basePath,
		binPath,
		gitProtocol,
	)
}

func NewDownloader(client netx.Client, basePath, binPath string, gitProtocol git.Protocol) *Downloader {
	return &Downloader{
		client:      client,
		basePath:    basePath,
		binPath:     binPath,
		gitProtocol: gitProtocol,
	}
}

func (dd *Downloader) DownloadAll(kfd config.KFD, kind string) ([]error, []string) {
	var errs []error
	var uts []string

	vendorFolder := filepath.Join(dd.basePath, "vendor")

	logrus.Debug("Cleaning vendor folder ", vendorFolder)

	if err := iox.CheckDirIsEmpty(vendorFolder); err != nil {
		if err := os.RemoveAll(vendorFolder); err != nil {
			logrus.Debugf("Error while cleaning vendor folder: %v", err)

			return []error{fmt.Errorf("error removing folder: %w", err)}, nil
		}
	}

	gitPrefix, err := git.RepoPrefixByProtocol(dd.gitProtocol)
	if err != nil {
		return []error{err}, nil
	}

	utsCh := make(chan string)
	errCh := make(chan error)
	doneCh := make(chan bool)

	go func() {
		if err := dd.DownloadModules(kfd, gitPrefix, kind); err != nil {
			errCh <- err
		}

		doneCh <- true
	}()

	go func() {
		if err := dd.DownloadInstallers(kfd.Kubernetes, gitPrefix, kind); err != nil {
			errCh <- err
		}

		doneCh <- true
	}()

	go func() {
		uts, err := dd.DownloadTools(kfd, kind)
		if err != nil {
			errCh <- err

			return
		}

		for _, ut := range uts {
			utsCh <- ut
		}

		doneCh <- true
	}()

	done := 0

	const todo = 3

	for {
		select {
		case err := <-errCh:
			errs = append(errs, err)

		case ut := <-utsCh:
			uts = append(uts, ut)

		case <-doneCh:
			done++

			if done == todo {
				if len(errs) > 0 {
					if errClear := dd.client.Clear(); errClear != nil {
						logrus.Error(errClear)
					}
				}

				return errs, uts
			}

		case <-time.After(downloadsTimeout):
			errs = append(errs, fmt.Errorf("%w dependencies", ErrDownloadTimeout))

			if errClear := dd.client.Clear(); errClear != nil {
				logrus.Error(errClear)
			}

			return errs, uts
		}
	}
}

// versionSource gives the source of a module or an installer whose kfd.yaml version is not a ref: a local folder
// (it starts with /, ./ or ../, relative to the working directory) or a go-getter URL (it has :: or ://).
func versionSource(version string) (string, bool) {
	if strings.Contains(version, "::") || strings.Contains(version, "://") {
		return version, true
	}

	if !strings.HasPrefix(version, "/") && !strings.HasPrefix(version, "./") && !strings.HasPrefix(version, "../") {
		return "", false
	}

	if abs, err := filepath.Abs(version); err == nil {
		return abs, true
	}

	return version, true
}

// clientFor copies a local folder without the dot folders at its top, for example .git, like --distro-location.
func clientFor(c netx.Client, src string) netx.Client {
	if s, ok := c.(netx.TopDotSkipper); ok && filepath.IsAbs(src) {
		return s.WithoutTopDotFiles()
	}

	return c
}

// moduleDirectSource gives the source of a module that needs no GitHub probe: the local folder or the URL of its
// version, or else the registry. The function adds the source rule to a download error.
func moduleDirectSource(name, version string) (string, func(error) error, bool) {
	if src, ok := versionSource(version); ok {
		return src, func(err error) error { return err }, true
	}

	src, ok := moduleOCIRef(dist.Sources, name, version)

	return src, dist.OCIError, ok
}

// removeGitDir removes the .git folder that comes from a cache entry of an older furyctl. The client removes it from
// a new download.
func removeGitDir(dst string) error {
	if err := os.RemoveAll(filepath.Join(dst, ".git")); err != nil {
		return fmt.Errorf("error removing .git subfolder: %w", err)
	}

	return nil
}

// moduleDownloadError removes the module folder, so that --skip-deps-download cannot use an older or a partial copy.
func moduleDownloadError(name, dst string, err error) error {
	if rmErr := os.RemoveAll(dst); rmErr != nil {
		logrus.Warningf("Error while cleaning up folder after failing download: %v", rmErr)
	}

	return fmt.Errorf("%w '%s': %w", ErrDownloadingModule, name, err)
}

// moduleOCIRef gives the OCI source of a module. The registry path uses the kfd.yaml key, except opa, which is
// published as policy.
func moduleOCIRef(sources, name, version string) (string, bool) {
	if name == "opa" {
		name = "policy"
	}

	return dist.OCIRef(sources, "modules/"+name, version)
}

func (dd *Downloader) DownloadModules(kfd config.KFD, gitPrefix, kind string) error {
	modulePrefixes := []string{"kubernetes-fury", "fury-kubernetes", "module"}
	modules := kfd.Modules

	mods := reflect.ValueOf(modules)

	doneCh := make(chan bool)
	errCh := make(chan error)

	for field, value := range mods.Fields() {
		go func() {
			defer func() {
				doneCh <- true
			}()

			name := strings.ToLower(field.Name)
			version, ok := reflect.TypeAssert[string](value)

			if !ok {
				errCh <- fmt.Errorf("%s: %w", name, ErrModuleHasNoVersion)

				return
			}

			if name == "" {
				errCh <- ErrModuleHasNoName

				return
			}

			if name == "tracing" && !distribution.HasFeature(kfd, distribution.FeatureTracingModule) {
				return
			}

			if name == "utilities" && !distribution.HasFeature(kfd, distribution.FeatureUtilitiesModule) {
				return
			}

			if !distribution.ModuleNeededForKind(name, kind) {
				return
			}

			dst := filepath.Join(dd.basePath, "vendor", "modules", name)

			if src, wrap, ok := moduleDirectSource(name, version); ok {
				logrus.Infof("Downloading module %s from %s", name, netx.Redact(src))

				if err := clientFor(dd.client, src).Download(src, dst); err != nil {
					errCh <- moduleDownloadError(name, dst, wrap(err))
				} else if err := removeGitDir(dst); err != nil {
					errCh <- err
				}

				return
			}

			errs := []error{}
			retries := map[string]int{}

			for _, prefix := range modulePrefixes {
				src := fmt.Sprintf("git::%s/%s-%s?ref=%s&depth=1", gitPrefix, prefix, name, version)

				moduleURL := createURL(prefix, name, version)

				req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, moduleURL, nil)
				if err != nil {
					errCh <- fmt.Errorf("%w '%s' (url: %s): %w", ErrDownloadingModule, name, netx.Redact(moduleURL), err)

					return
				}

				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					if resp != nil && resp.Body != nil {
						if berr := resp.Body.Close(); berr != nil {
							errCh <- fmt.Errorf("%w '%s' (url: %s): %w, %w", ErrDownloadingModule, name, netx.Redact(moduleURL), err, berr)

							return
						}
					}

					errCh <- fmt.Errorf("%w '%s' (url: %s): %w", ErrDownloadingModule, name, netx.Redact(moduleURL), err)

					return
				}

				retries[name]++

				// Threshold to retry with all the supported repository prefixes according to the fallback mechanism.
				threshold := len(modulePrefixes)

				if resp.StatusCode != http.StatusOK {
					if retries[name] >= threshold {
						errs = append(
							errs,
							fmt.Errorf(
								"%w '%s (url: %s)': please check if module exists or credentials are correctly configured",
								ErrModuleNotFound,
								name,
								netx.Redact(moduleURL),
							),
						)
					}

					continue
				}

				if err := dd.client.Download(src, dst); err != nil {
					errs = append(errs, fmt.Errorf("%w '%s': %v", dist.ErrDownloadingFolder, netx.Redact(src), err))
					if _, err := os.Stat(dst); err == nil {
						if err := os.RemoveAll(dst); err != nil {
							logrus.Warningf("Error while cleaning up folder after failing download: %v", err)
						}
					}

					continue
				}

				errs = []error{}

				break
			}

			if len(errs) > 0 {
				errCh <- fmt.Errorf("%w '%s': %v", ErrDownloadingModule, name, errs)

				return
			}

			if err := removeGitDir(dst); err != nil {
				errCh <- err
			}
		}()
	}

	done := 0

	for {
		select {
		case <-doneCh:
			done++

			if done == mods.NumField() {
				return nil
			}

		case err := <-errCh:
			return err

		case <-time.After(downloadsTimeout):
			return fmt.Errorf("%w modules", ErrDownloadTimeout)
		}
	}
}

func (dd *Downloader) DownloadInstallers(installers config.KFDKubernetes, gitPrefix, kind string) error {
	insts := reflect.ValueOf(installers)

	for field, value := range insts.Fields() {
		name := strings.ToLower(field.Name)

		// Only download the installer for the current cluster kind.
		if !distribution.InstallerNeededForKind(name, kind) {
			continue
		}

		dst := filepath.Join(dd.basePath, "vendor", "installers", name)

		v, ok := reflect.TypeAssert[config.KFDProvider](value)
		if !ok {
			return fmt.Errorf("%s: %w", name, ErrModuleHasNoVersion)
		}

		version := v.Installer
		src := fmt.Sprintf("git::%s/installer-%s?ref=%s&depth=1", gitPrefix, name, version)

		// Rename the repository.
		if name == "onpremises" {
			src = fmt.Sprintf("git::%s/fury-kubernetes-on-premises?ref=%s&depth=1", gitPrefix, version)
		}

		client := dd.client

		if vsrc, ok := versionSource(version); ok {
			logrus.Infof("Downloading installer %s from %s", name, netx.Redact(vsrc))

			src, client = vsrc, clientFor(dd.client, vsrc)
		}

		ociSrc, isOCI := dist.OCIRef(dist.Sources, "installers/"+name, version)
		if isOCI {
			logrus.Infof("Downloading installer %s %s from %s", name, version, ociSrc)

			src = ociSrc
		}

		if err := client.Download(src, dst); err != nil {
			if isOCI {
				// Do not leave an older or a partial installer for --skip-deps-download.
				if rmErr := os.RemoveAll(dst); rmErr != nil {
					logrus.Warningf("Error while cleaning up folder after failing download: %v", rmErr)
				}

				return fmt.Errorf("%w '%s': %w", dist.ErrDownloadingFolder, name, dist.OCIError(err))
			}

			return fmt.Errorf("%w '%s': %v", dist.ErrDownloadingFolder, netx.Redact(src), err)
		}

		if err := removeGitDir(dst); err != nil {
			return err
		}
	}

	return nil
}

// DownloadTools installs the tools needed by the cluster kind using the bundled mise, then
// materializes them into the legacy <binPath>/<tool>/<version>/<bin> layout (via relative symlinks)
// so the rest of furyctl (phase paths, runners, templates, validator) keeps working unchanged.
// Returns the host tools (uts) that mise does not manage and the operator must provide (e.g. awscli).
func (dd *Downloader) DownloadTools(kfd config.KFD, kind string) ([]string, error) {
	managed, uts := miseToolsForKind(kfd, kind)
	if len(managed) == 0 {
		return uts, nil
	}

	// Some commands do not make --bin-path absolute, and mise runs in its own workdir.
	binPath, err := filepath.Abs(dd.binPath)
	if err != nil {
		return uts, fmt.Errorf("error getting absolute bin path: %w", err)
	}

	misePath, err := mise.EnsureBinary(dd.client, binPath)
	if err != nil {
		return uts, fmt.Errorf("error ensuring mise binary: %w", err)
	}

	// The mise dir lives under binPath (next to the mise binary), NOT under vendor: vendor is wiped
	// on every DownloadAll, so keeping the installed tools here lets them cache across runs (and keeps
	// them around for air-gapped reuse).
	miseDir := filepath.Join(binPath, "mise")
	configFile := filepath.Join(miseDir, "mise.toml")

	if err := os.MkdirAll(miseDir, iox.FullPermAccess); err != nil {
		return uts, fmt.Errorf("error creating mise dir: %w", err)
	}

	ansible := distribution.EffectiveAnsible(kfd.Tools, kind)
	if err := mise.WriteConfig(configFile, managed, ansible.Uv, ansible.Python); err != nil {
		return uts, fmt.Errorf("error generating mise config: %w", err)
	}

	workDir, err := os.MkdirTemp("", "furyctl-mise-")
	if err != nil {
		return uts, fmt.Errorf("error creating mise workdir: %w", err)
	}

	// A signal during the installation skips a defer.
	osx.RegisterTempDir(workDir)

	runner := mise.NewRunner(execx.NewStdExecutor(), mise.Paths{
		Mise:       misePath,
		DataDir:    filepath.Join(miseDir, "data"),
		CacheDir:   filepath.Join(miseDir, "cache"),
		ConfigFile: configFile,
		WorkDir:    workDir,
	})

	// Stream mise's install progress into an ephemeral terminal region (TTY only); on debug or
	// --no-tty the region stays disabled and mise output is captured to the log file as usual.
	progress := execx.NewOutputRegion()

	if err := runner.Install(progress, progress.Stream()); err != nil {
		progress.Clear()

		return uts, fmt.Errorf("error installing tools via mise: %w", err)
	}

	progress.Clear()

	logrus.Infof("Tools ready (%d installed via mise)", len(managed))

	for name, version := range managed {
		// Ansible needs special handling: resolve the real pipx venv entrypoints + python and install
		// the galaxy collections (a single Bin symlink is not enough).
		if name == "ansible" {
			if err := materializeAnsible(runner, binPath, version, ansible.Collections); err != nil {
				return uts, err
			}

			continue
		}

		t := mise.ManagedTools[name]

		realPath, err := runner.Which(t.Bin)
		if err != nil {
			return uts, fmt.Errorf("error resolving tool '%s' via mise: %w", name, err)
		}

		if err := materializeTool(binPath, name, version, t.Bin, realPath); err != nil {
			return uts, err
		}
	}

	return uts, nil
}

// materializeAnsible resolves the mise/pipx ansible venv, materializes its real entrypoints + venv python
// into the legacy <binPath>/ansible/<version>/ layout, and installs the galaxy collections pinned by the
// distribution into a sibling collections dir.
func materializeAnsible(runner *mise.Runner, binPath, version string, collections []config.KFDAnsibleCollection) error {
	// `mise which` returns the outer pipx symlink; resolve it to the real venv entrypoint so the
	// materialized links point at the venv (whose layout survives air-gapped relocation after a small
	// fixup), not at an absolute pipx wrapper.
	which, err := runner.Which("ansible-playbook")
	if err != nil {
		return fmt.Errorf("error resolving ansible-playbook via mise: %w", err)
	}

	realAnsiblePlaybook, err := filepath.EvalSymlinks(which)
	if err != nil {
		return fmt.Errorf("error resolving ansible venv from %s: %w", which, err)
	}

	venvBin := filepath.Dir(realAnsiblePlaybook)
	venvRoot := filepath.Dir(venvBin)

	// Materialize a single relative symlink <binPath>/ansible/<version>/venv -> the pipx venv root, and
	// invoke the entrypoints through it (venv/bin/...). A flattened per-binary symlink would break venv
	// detection: CPython collapses it to the base interpreter and never loads the venv site-packages
	// (so `import ansible` fails). Going through the venv root preserves pyvenv.cfg discovery.
	if err := materializeTool(binPath, "ansible", version, "venv", venvRoot); err != nil {
		return err
	}

	if err := writeAnsibleWrappers(filepath.Join(binPath, "ansible", version), venvBin); err != nil {
		return err
	}

	return installAnsibleCollections(
		filepath.Join(venvBin, "python"),
		filepath.Join(venvBin, "ansible-galaxy"),
		filepath.Join(binPath, "ansible", version, "collections"),
		collections,
	)
}

// installAnsibleCollections installs the pinned galaxy collections into collectionsDir (created by -p)
// using the venv python + ansible-galaxy (invoked as `python ansible-galaxy ...` to bypass the venv
// shebang). Collections are passed as name:version args, so no requirements.yml is needed.
func installAnsibleCollections(python, galaxy, collectionsDir string, collections []config.KFDAnsibleCollection) error {
	if len(collections) == 0 {
		return nil
	}

	args := []string{galaxy, "collection", "install", "-p", collectionsDir}
	for _, c := range collections {
		args = append(args, c.Name+":"+c.Version)
	}

	logrus.Info("Installing ansible collections...")

	cmd := execx.NewCmd(python, execx.CmdOptions{
		Args: args,
		// Pin ANSIBLE_COLLECTIONS_PATH to the target dir so the install is hermetic: otherwise
		// ansible-galaxy considers collections already present in the host's ~/.ansible "already
		// installed" and skips them ("Nothing to do"), leaving collectionsDir incomplete. At runtime
		// the runner sets ANSIBLE_COLLECTIONS_PATH to this dir (overriding ~/.ansible), so a skipped
		// collection would be missing and its modules (e.g. community.general.ini_file) fail to resolve.
		Env:      []string{"ANSIBLE_COLLECTIONS_PATH=" + collectionsDir},
		Executor: execx.NewStdExecutor(),
	})

	if _, err := execx.CombinedOutput(cmd); err != nil {
		return fmt.Errorf("error installing ansible collections: %w", err)
	}

	return nil
}

// miseToolsForKind partitions the tools needed by the kind into mise-managed (name -> version) and
// host tools (uts). Mirrors the per-kind/feature skip logic; when a tool is pinned in both common
// and eks, the eks (provider) value wins (union model / provider-overrides-common).
func miseToolsForKind(kfd config.KFD, kind string) (map[string]string, []string) {
	managed := map[string]string{}
	var uts []string

	tls := reflect.ValueOf(kfd.Tools)

	for sectionField, sectionValue := range tls.Fields() {
		section := strings.ToLower(sectionField.Name)
		if !distribution.ToolSectionNeededForKind(section, kind) {
			continue
		}

		for field, value := range sectionValue.Fields() {
			name := strings.ToLower(field.Name)

			toolCfg, ok := reflect.TypeAssert[config.KFDTool](value)
			if !ok || toolCfg.Version == "" {
				continue
			}

			if (name == "helm" || name == "helmfile") && !distribution.HasFeature(kfd, distribution.FeaturePlugins) {
				continue
			}

			if name == "yq" && !distribution.HasFeature(kfd, distribution.FeatureYqSupport) {
				continue
			}

			if name == "kapp" && !distribution.HasFeature(kfd, distribution.FeatureKappSupport) {
				continue
			}

			if mise.IsManaged(name) {
				managed[name] = toolCfg.Version
			} else {
				uts = append(uts, name)
			}
		}
	}

	// Ansible is a KFDToolAnsible (not KFDTool, so the reflect loop above skips it), pinned per provider
	// (tools.onpremises / tools.immutable). EffectiveAnsible returns it only for those kinds; otherwise
	// (or when the distribution does not pin it) ansible stays a host dependency (backward compatible).
	if av := distribution.EffectiveAnsible(kfd.Tools, kind).Version; av != "" {
		managed["ansible"] = av
	}

	return managed, uts
}

// ToolsForKind returns the pinned tools that furyctl installs for the kind, as name -> version.
func ToolsForKind(kfd config.KFD, kind string) map[string]string {
	managed, _ := miseToolsForKind(kfd, kind)

	return managed
}

// ToolDir returns the folder of a pinned tool under binPath. For ansible, it is the folder of the wrapper scripts.
func ToolDir(binPath, name, version string) string {
	if name == "ansible" {
		return filepath.Join(binPath, name, version, "bin")
	}

	return filepath.Join(binPath, name, version)
}

// writeAnsibleWrappers writes <dir>/bin/<entry point> for each ansible entry point in venvBin, for
// furyctl exec. The ansible-core package has about ten entry points, for example ansible,
// ansible-playbook, ansible-galaxy and ansible-vault, and each one needs its own wrapper.
func writeAnsibleWrappers(dir, venvBin string) error {
	entries, err := filepath.Glob(filepath.Join(venvBin, "ansible*"))
	if err != nil {
		return fmt.Errorf("error listing ansible entry points: %w", err)
	}

	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, iox.FullPermAccess); err != nil {
		return fmt.Errorf("error creating ansible wrapper dir: %w", err)
	}

	for _, e := range entries {
		name := filepath.Base(e)

		script := fmt.Appendf(nil, ansibleWrapper, name)
		if err := os.WriteFile(filepath.Join(binDir, name), script, iox.FullPermAccess); err != nil {
			return fmt.Errorf("error writing ansible wrapper %s: %w", name, err)
		}
	}

	return nil
}

// materializeTool creates <binPath>/<name>/<version>/<bin> as a relative symlink to the mise-installed
// binary. Relative so the whole vendor dir can be moved (air-gapped) without breaking the link.
func materializeTool(binPath, name, version, bin, realPath string) error {
	dir := filepath.Join(binPath, name, version)
	if err := os.MkdirAll(dir, iox.FullPermAccess); err != nil {
		return fmt.Errorf("error creating tool dir %s: %w", dir, err)
	}

	link := filepath.Join(dir, bin)

	_ = os.Remove(link)

	// The kernel resolves "../" from the physical folder of the link. Compute the relative path
	// between physical paths, or a symlink in binPath (for example /tmp on macOS) breaks the link.
	target := realPath
	if rel, err := filepath.Rel(physicalPath(dir), physicalPath(realPath)); err == nil {
		target = rel
	}

	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("error linking tool %s: %w", link, err)
	}

	return nil
}

// physicalPath returns p with all symlinks resolved, or p when it cannot resolve them.
func physicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}

	return p
}

func createURL(prefix, name, version string) string {
	kindPrefix := "releases/tag"

	if !semver.IsFullVersion(version) {
		kindPrefix = "tree"
	}

	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		return fmt.Sprintf("https://oauth2:%s@github.com/sighupio/%s-%s/%s/%s", token, prefix, name, kindPrefix, version)
	}

	return fmt.Sprintf("https://github.com/sighupio/%s-%s/%s/%s", prefix, name, kindPrefix, version)
}
