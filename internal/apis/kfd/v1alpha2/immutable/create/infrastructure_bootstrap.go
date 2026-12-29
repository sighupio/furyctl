// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	texttemplate "text/template"

	"github.com/hashicorp/go-getter"
	"github.com/samber/lo"
	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	"github.com/sighupio/furyctl/internal/tool/butane"
	iox "github.com/sighupio/furyctl/internal/x/io"
	statusx "github.com/sighupio/furyctl/internal/x/status"
	templatex "github.com/sighupio/furyctl/pkg/template"
	netx "github.com/sighupio/furyctl/pkg/x/net"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

var (
	ErrNoKubernetesVersions      = errors.New("no kubernetes versions defined in immutable installer spec")
	ErrKubernetesVersionNotFound = errors.New("kubernetes version not found in immutable installer spec")
	ErrSandboxTagOrRegistryEmpty = errors.New("sandboxTag and imageRegistry are required in immutable installer spec")
	ErrFlatcarArtifactsNotFound  = errors.New("flatcar artifacts not found for architecture")
	ErrImmutableConfigMalformed  = errors.New("immutable furyctl config is malformed")
	ErrChecksumMismatch          = errors.New("checksum mismatch")
	ErrLocalFileOutsideConfigDir = errors.New(
		"the path of a local file must be relative to the folder of the configuration file and stay inside it",
	)
)

type immutableManifest struct {
	Kubernetes map[string]assets `yaml:"kubernetes"`
}

// assets represents a Kubernetes version entry in immutable.yaml.
type assets struct {
	ImageRegistry         string          `yaml:"imageRegistry"`         // Registry for cluster images (kubeadm).
	SandboxTag            string          `yaml:"sandboxTag"`            // Pause image tag; no registry.
	CorednsImagePrefix    string          `yaml:"corednsImagePrefix"`    // Coredns image path prefix.
	HaproxyImage          string          `yaml:"haproxyImage"`          // Haproxy LB container image.
	HaproxyTag            string          `yaml:"haproxyTag"`            // Haproxy LB container tag.
	KubeletCsrApproverTag string          `yaml:"kubeletCsrApproverTag"` // The kubelet-csr-approver image tag.
	Sysext                []sysextPackage `yaml:"sysext"`                // Array of sysext packages.
	Flatcar               flatcarRelease  `yaml:"flatcar"`
}

// sysextPackage represents a systemd-sysext package configuration.
// Filename convention: {name}-{version}-{arch}.raw.
type sysextPackage struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	//nolint:tagliatelle // YAML structure matches file.
	VersionMajorMinor string                    `yaml:"version_major_minor"`
	Arch              map[string]sysextArchInfo `yaml:"arch"` // Map of arch -> url + sha256.
}

// sysextArchInfo contains architecture-specific information.
type sysextArchInfo struct {
	URL string `yaml:"url"`
	// SHA256 is optional. If it is not empty, the downloaded .raw file must have this SHA-256 checksum.
	SHA256 string `yaml:"sha256"`
}

// verifySHA256 reads the file and compares its SHA-256 checksum with want.
// If the checksums are different, it deletes the file. The go-getter client does not download a file
// again if a file of the same size is on disk. The delete makes the next apply download the file again.
func verifySHA256(path, want string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("error opening %s for checksum verification: %w", path, err)
	}
	defer file.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return fmt.Errorf("error reading %s for checksum verification: %w", path, err)
	}

	got := hex.EncodeToString(hasher.Sum(nil))
	if strings.EqualFold(got, want) {
		return nil
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("%w: %s: want %s, got %s, cannot delete the file: %w", ErrChecksumMismatch, path, want, got, err)
	}

	return fmt.Errorf("%w: %s: want %s, got %s, furyctl deleted the file", ErrChecksumMismatch, path, want, got)
}

// flatcarRelease represents a Flatcar Container Linux version.
type flatcarRelease struct {
	Version string                 `yaml:"version"`
	Channel string                 `yaml:"channel"`
	Arch    map[string]flatcarArch `yaml:"arch"` // Map of arch -> boot artifacts.
}

// flatcarArch contains architecture-specific boot artifacts.
type flatcarArch struct {
	Kernel flatcarArtifact `yaml:"kernel"`
	Initrd flatcarArtifact `yaml:"initrd"`
	Image  flatcarArtifact `yaml:"image"`
	// Signature is the image .sig that flatcar-install checks. Installers before it have no entry.
	Signature flatcarArtifact `yaml:"signature"`
	// Update is the update payload that the os-upgrade role stages with flatcar-update.
	Update flatcarArtifact `yaml:"update"`
}

// flatcarArtifact represents a single Flatcar artifact (kernel, initrd, image, update payload).
type flatcarArtifact struct {
	Filename string `yaml:"filename"`
	URL      string `yaml:"url"`
	// SHA256 is optional. If it is not empty, the downloaded file must have this SHA-256 checksum.
	SHA256 string `yaml:"sha256"`
}

// assetDownloader wraps the HTTP client with asset-specific download logic.
type assetDownloader struct {
	client         netx.Client
	goGetterClient *netx.GoGetterClient // Direct reference to go-getter for file-specific downloads.
	assetsPath     string
	// Read the files from the SD registry instead of their URLs (see ociAssetsDir).
	oci bool
}

// rawNodesByHostname indexes the nodes from an already-parsed furyctl.yaml (as an
// opaque map) by hostname.
//
// The butane node templates consume many free-form node sub-trees that furyctl
// deliberately does not model in its curated config struct: network.ethernets,
// storage.{files,links,directories,additionalDisks}, systemd.units and
// passwd.{users,groups}. Marshaling the typed public.SpecInfrastructureNode back
// to YAML would silently drop every unmodeled field (and error outright on the
// unguarded .node.network.ethernets), so the butane phase feeds the template the
// raw node instead and lets the distribution JSON schema stay the single source
// of truth for the node shape.
//
// It is a free function (not a method) so it can be unit-tested without a full
// Infrastructure value or a file on disk.
func rawNodesByHostname(conf map[any]any) (map[string]any, error) {
	spec, ok := conf["spec"].(map[any]any)
	if !ok {
		return nil, fmt.Errorf("%w: missing spec", ErrImmutableConfigMalformed)
	}

	infra, ok := spec["infrastructure"].(map[any]any)
	if !ok {
		return nil, fmt.Errorf("%w: missing spec.infrastructure", ErrImmutableConfigMalformed)
	}

	nodes, ok := infra["nodes"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: spec.infrastructure.nodes is not a list", ErrImmutableConfigMalformed)
	}

	byHostname := make(map[string]any, len(nodes))

	for _, raw := range nodes {
		node, ok := raw.(map[any]any)
		if !ok {
			return nil, fmt.Errorf("%w: a node entry is not a map", ErrImmutableConfigMalformed)
		}

		hostname, ok := node["hostname"].(string)
		if !ok || hostname == "" {
			return nil, fmt.Errorf("%w: a node is missing its hostname", ErrImmutableConfigMalformed)
		}

		byHostname[hostname] = node
	}

	return byHostname, nil
}

// normalizeLocalFiles prepares the "local" paths in the storage of a node for Butane.
// The template mapper makes the values that start with "./" or "../" absolute, and Butane joins each path
// to its files directory. Without this step, "./x" becomes <dir>/<dir>/x and "../x" gives a misleading error.
func normalizeLocalFiles(storage any) error {
	switch value := storage.(type) {
	case []any:
		for _, item := range value {
			if err := normalizeLocalFiles(item); err != nil {
				return err
			}
		}

	case map[any]any:
		if local, ok := value["local"].(string); ok {
			if !filepath.IsLocal(local) {
				return fmt.Errorf("%w: %q", ErrLocalFileOutsideConfigDir, local)
			}

			// Not filepath.Clean: it breaks the dynamic values, for example {env://NAME}.
			value["local"] = strings.TrimPrefix(local, "./")
		}

		for _, item := range value {
			if err := normalizeLocalFiles(item); err != nil {
				return err
			}
		}

	default:
	}

	return nil
}

// loadRawNodes reads the furyctl.yaml from disk and indexes its nodes by hostname.
// It is decoded with yaml.v2 to match the marshaling used when the template config
// is later written out (see OperationPhase.CopyFromTemplate -> yamlx.MarshalV2).
func (i *Infrastructure) loadRawNodes() (map[string]any, error) {
	conf, err := yamlx.FromFileV2[map[any]any](i.paths.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("error reading furyctl config %s: %w", i.paths.ConfigPath, err)
	}

	return rawNodesByHostname(conf)
}

// Read the SSH public key file path specified in the configuration and return its content as a string.
func (i *Infrastructure) getSSHPublicKeyContent() (string, error) {
	var (
		sshPublicKeyPath string
		err              error
	)

	if i.furyctlConf.Spec.Infrastructure.Ssh.PublicKeyPath != nil {
		sshPublicKeyPath = *i.furyctlConf.Spec.Infrastructure.Ssh.PublicKeyPath
	} else {
		sshPublicKeyPath = *i.furyctlConf.Spec.Infrastructure.Ssh.PrivateKeyPath + ".pub"
	}

	sshPublicKeyPath = strings.Replace(sshPublicKeyPath, "~", os.Getenv("HOME"), 1)

	sshPublicKeyPath, err = filepath.Abs(sshPublicKeyPath)
	if err != nil {
		return "", fmt.Errorf("error getting absolute path for SSH public key file: %w", err)
	}

	sshPublicKey, err := os.ReadFile(sshPublicKeyPath)
	if err != nil {
		return "", fmt.Errorf("error reading SSH public key file: %w", err)
	}

	sshPublicKeyContent := strings.TrimSpace(string(sshPublicKey))

	return sshPublicKeyContent, nil
}

// versionVarsFromAssets turns the selected immutable.yaml block into the "versions" template data.
// Callers reach it through VersionVarsForPhase, which handles selection/validation.
func versionVarsFromAssets(version, kubectlBin string, a assets) map[any]any {
	// Carry the explicit per-arch .raw URL + sha256 from immutable.yaml (not just the version) so the sysext role
	// downloads exactly what the manifest pins, instead of reconstructing the URL from a release-base
	// convention — the same URL the butane/Ignition install path already uses (kills the two-dialects smell).
	sysextTargets := lo.SliceToMap(a.Sysext, func(pkg sysextPackage) (string, any) {
		arch := lo.MapValues(pkg.Arch, func(info sysextArchInfo, _ string) any {
			return map[string]string{"url": info.URL, "sha256": info.SHA256}
		})

		return pkg.Name, map[string]any{
			"version": pkg.Version,
			"arch":    arch,
		}
	})

	// The pinned update payload of each arch; the os-upgrade role downloads it and checks the sha256 before the drain.
	osUpdatePayloadPins := map[string]any{}

	for arch, info := range a.Flatcar.Arch {
		if info.Update.URL != "" {
			osUpdatePayloadPins[arch] = map[string]string{"url": info.Update.URL, "sha256": info.Update.SHA256}
		}
	}

	vars := map[any]any{
		"kubernetes_version":        version,
		"containerd_sandbox_tag":    a.SandboxTag,
		"coredns_image_prefix":      a.CorednsImagePrefix,
		"kubernetes_image_registry": a.ImageRegistry,
		"haproxy_container_image":   a.HaproxyImage,
		"haproxy_container_tag":     a.HaproxyTag,
		"kubelet_csr_approver_tag":  a.KubeletCsrApproverTag,
		"sysext_targets":            sysextTargets,
		"os_update_target_version":  a.Flatcar.Version,
		"os_update_payload_pins":    osUpdatePayloadPins,
	}

	// The node-maintenance role drains/uncordons via kubectl on the controller under sudo, whose secure_path
	// drops a bare "kubectl" from a tool manager like mise; give it the absolute path to the
	// furyctl-vendored kubectl so the drain resolves regardless of the operator's PATH.
	if kubectlBin != "" {
		vars["kubectl_bin"] = kubectlBin
	}

	return vars
}

// Render templates for the root of the server.
func (i *Infrastructure) renderRootTemplates() error {
	// Create data that will be passed to the template.
	cfg := templatex.Config{
		Data: map[string]map[any]any{
			"data": {
				"ipxeServerURL":                 i.furyctlConf.Spec.Infrastructure.IpxeServer.Url,
				"ipxeServerPreInstallCommands":  i.furyctlConf.Spec.Infrastructure.IpxeServer.PreInstallCommands,
				"ipxeServerPostInstallCommands": i.furyctlConf.Spec.Infrastructure.IpxeServer.PostInstallCommands,
			},
		},
	}

	if err := i.CopyFromTemplate(
		cfg,
		"immutable-infrastructure",
		filepath.Join(i.paths.DistroPath, "templates", "infrastructure", "immutable", "server"),
		filepath.Join(i.Path, "server"),
		i.paths.ConfigPath,
	); err != nil {
		return fmt.Errorf("error copying from templates: %w", err)
	}

	logrus.Debug("boot.ipxe templates rendered from distribution")

	return nil
}

// Generate Butane files from distribution's templates and then convert them to ignition files.
func (i *Infrastructure) renderButaneTemplates() error {
	// 1. Load the full immutable manifest to pass all sysext info to templates.
	immutableAssets, err := selectImmutableAssets(i.Path, i.kfdManifest.Kubernetes.Immutable.Version)
	if err != nil {
		return fmt.Errorf("error getting immutable assets: %w", err)
	}

	// Convert sysext packages to template-friendly format.
	sysextData := lo.SliceToMap(immutableAssets.Sysext, func(pkg sysextPackage) (any, any) {
		// Add arch-specific info.
		arch := lo.MapEntries(pkg.Arch, func(arch string, archInfo sysextArchInfo) (any, any) {
			return arch, map[any]any{"url": archInfo.URL}
		})

		return pkg.Name, map[any]any{
			"name":    pkg.Name,
			"version": pkg.Version,
			"arch":    arch,
		}
	})

	// Convert Flatcar boot artifacts to template-friendly format.
	flatcarData := map[any]any{
		"version": immutableAssets.Flatcar.Version,
		"channel": immutableAssets.Flatcar.Channel,
		"arch":    make(map[any]any),
	}

	for arch, archInfo := range immutableAssets.Flatcar.Arch {
		artifactsData := map[any]any{
			"kernel": map[any]any{
				"filename": archInfo.Kernel.Filename,
				"url":      archInfo.Kernel.URL,
			},
			"initrd": map[any]any{
				"filename": archInfo.Initrd.Filename,
				"url":      archInfo.Initrd.URL,
			},
			"image": map[any]any{
				"filename": archInfo.Image.Filename,
				"url":      archInfo.Image.URL,
			},
		}

		if flatcarArchMap, ok := flatcarData["arch"].(map[any]any); ok {
			flatcarArchMap[arch] = artifactsData
		}
	}

	// Determine source path of templates in distribution folder.
	sourcePath := filepath.Join(
		i.paths.DistroPath,
		"templates",
		"infrastructure",
		"immutable",
		"butane",
	)

	// Use CopyFromTemplate to render templates.
	targetPath := filepath.Join(i.Path, "butane", "node-config")

	// The butane templates read free-form node sub-trees furyctl does not model
	// (network, storage extras, systemd units, passwd, ...), so feed them the raw
	// node from the furyctl.yaml rather than the lossy typed struct.
	rawNodes, err := i.loadRawNodes()
	if err != nil {
		return fmt.Errorf("error loading node configuration: %w", err)
	}

	for _, node := range i.furyctlConf.Spec.Infrastructure.Nodes {
		// Roles are guaranteed assigned by the ExtraSchemaValidator at validate time.
		nodeRole := i.furyctlConf.NodeRole(node.Hostname)

		normalizedMAC := strings.ToUpper(strings.ReplaceAll(string(node.MacAddress), ":", "-"))

		rawNode, ok := rawNodes[node.Hostname]
		if !ok {
			return fmt.Errorf("%w: no configuration found for node %q", ErrImmutableConfigMalformed, node.Hostname)
		}

		if nodeMap, ok := rawNode.(map[any]any); ok {
			if err := normalizeLocalFiles(nodeMap["storage"]); err != nil {
				return fmt.Errorf("error in the storage configuration of node %s: %w", node.Hostname, err)
			}
		}

		sshPublicKeyContent, err := i.getSSHPublicKeyContent()
		if err != nil {
			return fmt.Errorf("error getting SSH public key content: %w", err)
		}

		// Create target directory for this node's config ignition.
		err = os.MkdirAll(
			filepath.Join(sourcePath, "node-config", normalizedMAC),
			iox.FullPermAccess,
		)
		if err != nil {
			return fmt.Errorf("error creating target directory: %w", err)
		}

		// Copy helper file to the target folder so it is available for all node templates.
		err = iox.CopyFile(
			filepath.Join(sourcePath, "_helpers.tpl"),
			filepath.Join(sourcePath, "node-config", normalizedMAC, "_helpers.tpl"),
		)
		if err != nil {
			return fmt.Errorf("error copying template helper for node %s: %w", node.Hostname, err)
		}

		// Copy the role's butane template to the target path with the node-specific data.
		err = iox.CopyFile(
			filepath.Join(sourcePath, nodeRole+".bu.tpl"),
			filepath.Join(sourcePath, "node-config", normalizedMAC, node.Hostname+".bu.tpl"),
		)
		if err != nil {
			return fmt.Errorf("error copying butane template for node %s: %w", node.Hostname, err)
		}

		// Create data that will be passed to the template.
		cfg := templatex.Config{
			Data: map[string]map[any]any{
				"data": {
					"SSHUser":        i.furyctlConf.Spec.Infrastructure.Ssh.Username,
					"SSHPublicKey":   sshPublicKeyContent,
					"node":           rawNode,
					"role":           nodeRole,
					"flatcarVersion": immutableAssets.Flatcar.Version,
					"ipxeServerURL":  i.furyctlConf.Spec.Infrastructure.IpxeServer.Url,
					"sysext":         sysextData,
					"flatcar":        flatcarData,
					"proxy":          i.furyctlConf.Spec.Infrastructure.Proxy,
				},
			},
		}

		if err := i.CopyFromTemplate(
			cfg,
			"immutable-infrastructure",
			filepath.Join(sourcePath, "node-config", normalizedMAC),
			targetPath,
			i.paths.ConfigPath,
		); err != nil {
			return fmt.Errorf("error copying from templates: %w", err)
		}
	}

	// Generate install-flatcar templates that embed install ignition.
	if err := i.generateInstallFlatcarIgnitionFiles(); err != nil {
		return fmt.Errorf("error generating install-flatcar ignition files: %w", err)
	}

	return nil
}

// Generates butane files from distribution templates.
// The install-flatcar templates embed the node-config ignition (compressed and base64 encoded) and handle
// the initial PXE boot -> disk installation workflow.
// The node-config has the final node configuration.
func (i *Infrastructure) generateInstallFlatcarIgnitionFiles() error {
	nodeConfigButanesDir := filepath.Join(i.Path, "butane", "node-config")
	installButanesDir := filepath.Join(i.Path, "butane", "install")

	// Get path to the install-flatcar butane file template in the distribution.
	installFlatcarButaneTemplatePath := filepath.Join(
		i.paths.DistroPath,
		"templates",
		"infrastructure",
		"immutable",
		"butane",
		"install-flatcar.bu.tpl",
	)

	// Create butane runner.
	runner := butane.NewRunner()
	runner.SetPretty(true)
	runner.SetFilesDir(filepath.Dir(i.paths.ConfigPath))

	for _, node := range i.furyctlConf.Spec.Infrastructure.Nodes {
		logrus.Debugf("Generating install-flatcar butane for %s", node.Hostname)

		nodeConfigPath := filepath.Join(nodeConfigButanesDir, node.Hostname+".bu")

		// Read node-config butane file.
		ncfgButaneContent, err := os.ReadFile(nodeConfigPath)
		if err != nil {
			return fmt.Errorf("error reading node-config butane %s: %w", nodeConfigPath, err)
		}

		// Convert node-config butane to ignition JSON.
		ignitionJSON, report, err := runner.ConvertWithReport(ncfgButaneContent)
		if err != nil {
			return fmt.Errorf("error converting %s to ignition: %w", nodeConfigPath, err)
		}

		// Log warnings if present.
		if len(report.Entries) > 0 {
			logrus.Warnf("Butane conversion warnings for %s: %s", node.Hostname, report.String())
		}

		// Compress with gzip.
		var gzipBuf bytes.Buffer
		gzipWriter := gzip.NewWriter(&gzipBuf)

		if _, err := gzipWriter.Write(ignitionJSON); err != nil {
			return fmt.Errorf("error gzip compressing ignition for %s: %w", node.Hostname, err)
		}

		if err := gzipWriter.Close(); err != nil {
			return fmt.Errorf("error closing gzip writer for %s: %w", node.Hostname, err)
		}

		// Encode node-config ignition to base64.
		base64Encoded := base64.StdEncoding.EncodeToString(gzipBuf.Bytes())

		// Render install-flatcar butane template.
		tmpl, err := texttemplate.New(
			filepath.Base(installFlatcarButaneTemplatePath)).
			ParseFiles(installFlatcarButaneTemplatePath)
		if err != nil {
			return fmt.Errorf("error parsing install-flatcar butane template %s: %w", installFlatcarButaneTemplatePath, err)
		}

		sshPublicKeyContent, err := i.getSSHPublicKeyContent()
		if err != nil {
			return fmt.Errorf("error getting SSH public key content: %w", err)
		}

		httpProxy := make(map[string]any)

		if i.furyctlConf.Spec.Infrastructure.Proxy != nil {
			httpProxy["http"] = i.furyctlConf.Spec.Infrastructure.Proxy.Http
			httpProxy["https"] = i.furyctlConf.Spec.Infrastructure.Proxy.Https
			httpProxy["no_proxy"] = i.furyctlConf.Spec.Infrastructure.Proxy.NoProxy
		}

		templateData := map[string]any{
			"base64EncodedIgnition":         base64Encoded,
			"ipxeServerURL":                 i.furyctlConf.Spec.Infrastructure.IpxeServer.Url,
			"ipxeServerPreInstallCommands":  i.furyctlConf.Spec.Infrastructure.IpxeServer.PreInstallCommands,
			"ipxeServerPostInstallCommands": i.furyctlConf.Spec.Infrastructure.IpxeServer.PostInstallCommands,
			"sshUsername":                   i.furyctlConf.Spec.Infrastructure.Ssh.Username,
			"sshPublicKey":                  sshPublicKeyContent,
			"installDisk":                   node.Storage.InstallDisk,
			"hostname":                      node.Hostname,
			"proxy":                         httpProxy,
			"arch":                          node.Arch,
		}

		var renderedContent bytes.Buffer

		if err := tmpl.Execute(&renderedContent, templateData); err != nil {
			return fmt.Errorf("error rendering install-flatcar template for %s: %w", node.Hostname, err)
		}

		// Write install-flatcar butane file for this node.
		flatcarInstallIgnitionPath := filepath.Join(installButanesDir, node.Hostname+".bu")

		if err := os.MkdirAll(installButanesDir, iox.FullPermAccess); err != nil {
			return fmt.Errorf("error creating destination folder %s: %w", installButanesDir, err)
		}

		if err := os.WriteFile(flatcarInstallIgnitionPath, renderedContent.Bytes(), iox.FullRWPermAccess); err != nil {
			return fmt.Errorf("error writing install-flatcar file %s: %w", flatcarInstallIgnitionPath, err)
		}

		logrus.Debugf("Generated install-flatcar butane file for %s at: %s", node.Hostname, flatcarInstallIgnitionPath)
	}

	logrus.Info("Flatcar installation butane files generated successfully")

	return nil
}

// Convert Butane YAML to Ignition JSON for a node. The local files are relative to filesDir.
func convertButaneToIgnition(butanePath, ignitionPath, filesDir string) error {
	// 1. Read Butane file.
	butaneContent, err := os.ReadFile(butanePath)
	if err != nil {
		return fmt.Errorf("error reading butane file %s: %w", butanePath, err)
	}

	// 2. Create Butane runner.
	runner := butane.NewRunner()
	runner.SetPretty(true)
	runner.SetFilesDir(filesDir)

	// 3. Convert Butane YAML to Ignition JSON.
	ignitionJSON, report, err := runner.ConvertWithReport(butaneContent)
	if err != nil {
		return fmt.Errorf("error converting butane to ignition: %w", err)
	}

	// 4. Log warnings if present.
	if len(report.Entries) > 0 {
		logrus.Warnf("Butane conversion warnings: %s", report.String())
	}

	// 5. Write Ignition JSON.
	if err := os.WriteFile(ignitionPath, ignitionJSON, iox.FullRWPermAccess); err != nil {
		return fmt.Errorf("error writing ignition file %s: %w", ignitionPath, err)
	}

	return nil
}

// Convert butane files to ignition files.
func (i *Infrastructure) generateNodeIgnition(node public.SpecInfrastructureNode) error {
	// Normalize MAC address: replace colons with hyphens for URL-safe paths.
	normalizedMAC := strings.ToUpper(strings.ReplaceAll(string(node.MacAddress), ":", "-"))
	macDir := filepath.Join(i.Path, "server", "ignition", normalizedMAC)

	if err := os.MkdirAll(macDir, iox.FullPermAccess); err != nil {
		return fmt.Errorf("error creating directory for MAC %s: %w", normalizedMAC, err)
	}

	// 1. Read Butane template from templates/ directory.
	installFlatcarButanePath := filepath.Join(i.Path, "butane", "install", node.Hostname+".bu")
	nodeConfigurationButanePath := filepath.Join(i.Path, "butane", "node-config", node.Hostname+".bu")

	installFlatcarIgnitionPath := filepath.Join(macDir, "install-flatcar.json")
	nodeConfigurationIgnitionPath := filepath.Join(macDir, "node-configuration.json")

	filesDir := filepath.Dir(i.paths.ConfigPath)

	// 2. Convert Butane to Ignition for both install and node configuration.
	if err := convertButaneToIgnition(installFlatcarButanePath, installFlatcarIgnitionPath, filesDir); err != nil {
		return fmt.Errorf("error generating install flatcar ignition for node %s: %w", node.Hostname, err)
	}

	if err := convertButaneToIgnition(nodeConfigurationButanePath, nodeConfigurationIgnitionPath, filesDir); err != nil {
		return fmt.Errorf("error generating node configuration ignition for node %s: %w", node.Hostname, err)
	}

	logrus.Debugf("Generated ignition files for node %s", node.Hostname)

	return nil
}

// usedArchitectures gives the architectures of the nodes, once each, in the order the nodes declare them.
func usedArchitectures(nodes []public.SpecInfrastructureNode) []string {
	architectures := lo.Uniq(lo.Map(nodes, func(node public.SpecInfrastructureNode, _ int) string {
		return string(node.Arch)
	}))

	logrus.Debugf("Detected architectures in cluster: %v", architectures)

	return architectures
}

// Download Flatcar boot artifacts and sysext packages for the architectures used in the cluster.
// Only a booting node reads them, through serveAssets, so the download follows the same skipBootWait gate.
func (i *Infrastructure) downloadAssets(architectures []string) error {
	if i.skipBootWait {
		logrus.Debug("No node boots, skipping the download of the Flatcar boot artifacts and sysext packages")

		return nil
	}

	logrus.Info("Downloading Flatcar boot artifacts and sysext packages...")

	assets, err := selectImmutableAssets(i.Path, i.kfdManifest.Kubernetes.Immutable.Version)
	if err != nil {
		return fmt.Errorf("error getting immutable assets: %w", err)
	}

	// Create HTTP client with caching.
	httpClient := netx.NewGoGetterClient()
	cachedClient := netx.WithLocalCache(
		httpClient,
		filepath.Join(i.paths.BinPath, "..", ".cache"),
	)

	downloader := &assetDownloader{
		client:         cachedClient,
		goGetterClient: httpClient, // Keep reference to unwrapped client for file-specific downloads.
		assetsPath:     filepath.Join(i.Path, "server", "assets"),
		oci:            ociAssetsDir(i.Path, i.kfdManifest.Kubernetes.Immutable.Installer) != "",
	}

	// Download Flatcar artifacts by architecture.
	if err := i.downloadFlatcarArtifacts(downloader, assets.Flatcar, architectures); err != nil {
		return fmt.Errorf("error downloading Flatcar artifacts: %w", err)
	}

	// Download sysext packages by architecture.
	if err := i.downloadSysextPackages(downloader, assets.Sysext, architectures); err != nil {
		return fmt.Errorf("error downloading sysext packages: %w", err)
	}

	logrus.Info("Assets download completed successfully")

	return nil
}

// Generate node-specific boot iPXE file from templatex.
func (i *Infrastructure) generateNodeBootFile(node public.SpecInfrastructureNode) error {
	normalizedMAC := strings.ToUpper(strings.ReplaceAll(string(node.MacAddress), ":", "-"))
	bootDir := filepath.Join(i.Path, "server", "boot")

	if err := os.MkdirAll(bootDir, iox.FullPermAccess); err != nil {
		return fmt.Errorf("error creating boot directory: %w", err)
	}

	bootTemplatePath := filepath.Join(
		i.paths.DistroPath,
		"templates",
		"infrastructure",
		"immutable",
		"boot",
		"node.ipxe.tpl",
	)

	tmpl, err := texttemplate.New(filepath.Base(bootTemplatePath)).ParseFiles(bootTemplatePath)
	if err != nil {
		return fmt.Errorf("error parsing boot template %s: %w", bootTemplatePath, err)
	}

	assets, err := selectImmutableAssets(i.Path, i.kfdManifest.Kubernetes.Immutable.Version)
	if err != nil {
		return fmt.Errorf("error getting immutable assets: %w", err)
	}

	templateData := map[string]any{
		"arch":           string(node.Arch),
		"macNormalized":  normalizedMAC,
		"ipxeServerURL":  string(i.furyctlConf.Spec.Infrastructure.IpxeServer.Url),
		"flatcarVersion": assets.Flatcar.Version,
	}

	var renderedContent bytes.Buffer

	if err := tmpl.Execute(&renderedContent, templateData); err != nil {
		return fmt.Errorf("error rendering boot template for %s: %w", node.Hostname, err)
	}

	bootFilePath := filepath.Join(bootDir, normalizedMAC)

	if err := os.WriteFile(bootFilePath, renderedContent.Bytes(), iox.FullRWPermAccess); err != nil {
		return fmt.Errorf("error writing boot file for MAC %s: %w", normalizedMAC, err)
	}

	logrus.Debugf("Generated boot file for node %s at: %s", node.Hostname, bootFilePath)

	return nil
}

// Downloads kernel, initrd, and image for each architecture.
// With downloader.oci, the boot files come from sd/flatcar/boot.
func (*Infrastructure) downloadFlatcarArtifacts(
	downloader *assetDownloader,
	flatcar flatcarRelease,
	architectures []string,
) error {
	for _, arch := range architectures {
		archInfo, ok := flatcar.Arch[arch]
		if !ok {
			return fmt.Errorf("%w: %s", ErrFlatcarArtifactsNotFound, arch)
		}

		logrus.Infof("Downloading Flatcar %s artifacts for %s...", flatcar.Version, arch)
		statusx.Working(fmt.Sprintf("Downloading the Flatcar %s artifacts for %s", flatcar.Version, arch), -1)

		// Create subdirectory by architecture: server/assets/flatcar/{arch}/{version}/.
		flatcarDir := filepath.Join(downloader.assetsPath, "flatcar", arch, flatcar.Version)
		if err := os.MkdirAll(flatcarDir, iox.FullPermAccess); err != nil {
			return fmt.Errorf("error creating directory %s: %w", flatcarDir, err)
		}

		// The installer releases up to v1.36.5-rev.1 have no signature entry in immutable.yaml: later releases add
		// it with its sha256. Without it, the signature is the image file name and URL with .sig, as Flatcar
		// publishes it.
		sig := archInfo.Signature
		if sig.Filename == "" {
			sig = flatcarArtifact{Filename: archInfo.Image.Filename + ".sig", URL: archInfo.Image.URL + ".sig"}
		}

		for _, a := range []struct {
			name     string
			artifact flatcarArtifact
		}{
			{"kernel", archInfo.Kernel},
			{"initrd", archInfo.Initrd},
			{"image", archInfo.Image},
			{"image signature", sig},
		} {
			dst := filepath.Join(flatcarDir, a.artifact.Filename)

			// The signature needs no pin: flatcar-install checks it with the Flatcar key. Without a pin, it is
			// the layer with its file name.
			if downloader.oci && a.name == "image signature" {
				if err := pullSignature(flatcar.Version, arch, a.artifact, dst); err != nil {
					return err
				}

				continue
			}

			if downloader.oci && a.artifact.SHA256 != "" {
				if err := pullFlatcar("boot", flatcar.Version, arch, a.artifact, dst); err != nil {
					return err
				}

				continue
			}

			if err := downloadFlatcarArtifact(downloader, flatcarDir, arch, a.name, a.artifact); err != nil {
				return err
			}
		}

		logrus.Infof("Flatcar artifacts for %s downloaded successfully", arch)
	}

	return nil
}

// downloadFlatcarArtifact downloads one Flatcar artifact into dir.
// If the artifact has a SHA-256 checksum, the function also checks the file with it.
func downloadFlatcarArtifact(downloader *assetDownloader, dir, arch, name string, artifact flatcarArtifact) error {
	destPath := filepath.Join(dir, artifact.Filename)

	if err := downloader.goGetterClient.DownloadWithMode(
		artifact.URL,
		destPath,
		getter.ClientModeFile,
		map[string]getter.Decompressor{},
	); err != nil {
		return fmt.Errorf("error downloading Flatcar %s for %s: %w", name, arch, err)
	}

	// If the artifact has no SHA-256 checksum, furyctl does not check the file, the same as for the sysext packages.
	if artifact.SHA256 == "" {
		logrus.Debugf("Flatcar %s (%s) has no SHA-256 checksum. furyctl does not check the file", name, arch)

		return nil
	}

	if err := verifySHA256(destPath, artifact.SHA256); err != nil {
		return fmt.Errorf("cannot check the Flatcar %s for %s: %w", name, arch, err)
	}

	logrus.Debugf("The SHA-256 checksum of %s is correct", artifact.Filename)

	return nil
}

// Download systemd-sysext packages for each architecture.
// With downloader.oci, the packages come from sd/sysext.
func (*Infrastructure) downloadSysextPackages(
	downloader *assetDownloader,
	sysextPackages []sysextPackage,
	architectures []string,
) error {
	for _, pkg := range sysextPackages {
		logrus.Infof("Downloading %s sysext package %s...", pkg.Name, pkg.Version)
		statusx.Working(fmt.Sprintf("Downloading the %s sysext package %s", pkg.Name, pkg.Version), -1)

		for _, arch := range architectures {
			archInfo, ok := pkg.Arch[arch]
			if !ok {
				logrus.Warnf("Sysext package %s not available for architecture %s, skipping", pkg.Name, arch)

				continue
			}

			destPath := sysextFile(downloader.assetsPath, pkg, arch)
			filename := filepath.Base(destPath)

			if downloader.oci {
				if err := pullSysext(pkg, arch, destPath); err != nil {
					return err
				}

				continue
			}

			if err := downloader.goGetterClient.DownloadWithMode(
				archInfo.URL,
				destPath,
				getter.ClientModeFile,
				map[string]getter.Decompressor{},
			); err != nil {
				return fmt.Errorf("error downloading %s for %s: %w", pkg.Name, arch, err)
			}

			// If the package has no SHA-256 checksum, furyctl does not check the file.
			if archInfo.SHA256 == "" {
				logrus.Debugf("Sysext package %s (%s) has no SHA-256 checksum. furyctl does not check the file", pkg.Name, arch)

				continue
			}

			if err := verifySHA256(destPath, archInfo.SHA256); err != nil {
				return fmt.Errorf("error verifying %s for %s: %w", pkg.Name, arch, err)
			}

			logrus.Debugf("The SHA-256 checksum of %s is correct", filename)
		}

		logrus.Infof("%s sysext package downloaded successfully", pkg.Name)
	}

	return nil
}

// BootstrapNodes bootstraps Flatcar nodes by:
// - Downloading the Flatcar image and prepare the assets for the installer defined in immutable.yaml,
// only when a node boots.
// - Starting a server to serve the assets to the installer.
func (i *Infrastructure) BootstrapNodes() error {
	logrus.Debug("Bootstrapping nodes...")

	if err := i.renderRootTemplates(); err != nil {
		return fmt.Errorf("error rendering root templates: %w", err)
	}

	// Render Butane templates from distribution.
	if err := i.renderButaneTemplates(); err != nil {
		return fmt.Errorf("error rendering butane templates: %w", err)
	}

	// Post-process: convert .bu to .ign for each node.
	for _, node := range i.furyctlConf.Spec.Infrastructure.Nodes {
		if err := i.generateNodeIgnition(node); err != nil {
			return fmt.Errorf("error generating configs for node %s: %w", node.Hostname, err)
		}

		if err := i.generateNodeBootFile(node); err != nil {
			return fmt.Errorf("error generating boot file for node %s: %w", node.Hostname, err)
		}
	}

	// Download assets (Flatcar boot artifacts and sysext packages) for the architectures used in the cluster.
	if err := i.downloadAssets(usedArchitectures(i.furyctlConf.Spec.Infrastructure.Nodes)); err != nil {
		return fmt.Errorf("error downloading assets: %w", err)
	}

	return nil
}
