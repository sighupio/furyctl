// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package create //nolint:testpackage // exercises unexported version-resolution helpers.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
)

const testManifest = `---
kubernetes:
  1.34.8:
    imageRegistry: registry.sighup.io/fury/on-premises
    sandboxTag: "3.10.1"
    corednsImagePrefix: /coredns
    haproxyImage: registry.sighup.io/fury/on-premises/haproxy
    haproxyTag: "3.0.6"
    sysext:
      - name: containerd
        version: 2.3.1
        arch:
          x86-64:
            url: https://example/containerd-2.3.1-x86-64.raw
      - name: kubernetes
        version: v1.34.8
        arch:
          x86-64:
            url: https://example/kubernetes-v1.34.8-x86-64.raw
    flatcar:
      version: 4593.2.1
      channel: stable
      arch:
        x86-64:
          kernel:
            filename: k
            url: https://example/k
          update:
            filename: flatcar_production_update.gz
            url: https://example/amd64-usr/4593.2.1/flatcar_production_update.gz
            sha256: abc123
        arm64:
          kernel:
            filename: k
            url: https://example/k
`

// writeManifest lays out a phase dir with a sibling vendor/installers/immutable/immutable.yaml.
func writeManifest(t *testing.T) string {
	t.Helper()

	base := t.TempDir()
	phaseDir := filepath.Join(base, "kubernetes")
	manifestDir := filepath.Join(base, "vendor", "installers", "immutable")

	err := os.MkdirAll(phaseDir, 0o755)
	require.NoError(t, err)

	err = os.MkdirAll(manifestDir, 0o755)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(manifestDir, "immutable.yaml"), []byte(testManifest), 0o600)
	require.NoError(t, err)

	return phaseDir
}

func TestSelectImmutableAssets(t *testing.T) {
	t.Parallel()

	phaseDir := writeManifest(t)

	// The version is used as-is (it comes from kfd.immutable.version, which carries no leading "v").
	got, err := selectImmutableAssets(phaseDir, "1.34.8")
	require.NoError(t, err)

	assert.Equal(t, "3.10.1", got.SandboxTag)
	assert.Equal(t, "registry.sighup.io/fury/on-premises", got.ImageRegistry)
	assert.Equal(t, "/coredns", got.CorednsImagePrefix)

	// A version absent from the manifest is an error.
	_, err = selectImmutableAssets(phaseDir, "9.99.99")
	assert.Error(t, err, "expected error for missing version, got nil")
}

// TestVersionVarsFromAssets checks the infra roles' required vars (sandbox tag, haproxy image/tag) are emitted.
func TestVersionVarsFromAssets(t *testing.T) {
	t.Parallel()

	phaseDir := writeManifest(t)

	a, err := selectImmutableAssets(phaseDir, "1.34.8")
	require.NoError(t, err)

	vars := versionVarsFromAssets("1.34.8", "/usr/bin/kubectl", a)

	want := map[string]string{
		"containerd_sandbox_tag":  "3.10.1",
		"haproxy_container_image": "registry.sighup.io/fury/on-premises/haproxy",
		"haproxy_container_tag":   "3.0.6",
	}

	for key, exp := range want {
		got, ok := vars[key]
		assert.True(t, ok, "versionVarsFromAssets missing %q", key)

		if !ok {
			continue
		}

		assert.Equal(t, exp, got, "versionVarsFromAssets[%q]", key)
	}
}

// TestVersionVarsForPhaseKubectlBin: kubectl_bin is set when a bin path is given (hosts.yaml reads it
// under missingkey=error) and omitted when empty.
func TestVersionVarsForPhaseKubectlBin(t *testing.T) {
	t.Parallel()

	phaseDir := writeManifest(t)

	withBin, err := VersionVarsForPhase(phaseDir, "1.34.8", "/opt/bin/kubectl")
	require.NoError(t, err)
	assert.Equal(t, "/opt/bin/kubectl", withBin["kubectl_bin"], "kubectl_bin must be set when a bin path is given")

	noBin, err := VersionVarsForPhase(phaseDir, "1.34.8", "")
	require.NoError(t, err)

	_, ok := noBin["kubectl_bin"]
	assert.False(t, ok, "kubectl_bin must be omitted when the bin path is empty")
}

// TestVersionVarsOSUpdatePayloadPins: only an arch with an update entry gets a payload.
func TestVersionVarsOSUpdatePayloadPins(t *testing.T) {
	t.Parallel()

	phaseDir := writeManifest(t)

	vars, err := VersionVarsForPhase(phaseDir, "1.34.8", "")
	require.NoError(t, err)

	assert.Equal(t, map[string]any{
		"x86-64": map[string]string{
			"url":    "https://example/amd64-usr/4593.2.1/flatcar_production_update.gz",
			"sha256": "abc123",
		},
	}, vars["os_update_payload_pins"])
}

func TestNodesPullUpgradeAssets(t *testing.T) {
	t.Parallel()

	registry, furyctl := "registry", "furyctl"

	tests := []struct {
		name         string
		upgradeFiles *public.SpecInfrastructureUpgradeFiles
		want         bool
	}{
		{"no key", nil, true},
		{"no source", &public.SpecInfrastructureUpgradeFiles{}, true},
		{"registry", &public.SpecInfrastructureUpgradeFiles{Source: &registry}, true},
		{"furyctl", &public.SpecInfrastructureUpgradeFiles{Source: &furyctl}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, nodesPullUpgradeAssets(tc.upgradeFiles))
		})
	}
}
