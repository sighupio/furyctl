// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package create //nolint:testpackage // exercises the unexported selection of the upgrade files.

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	dist "github.com/sighupio/furyctl/pkg/distribution"
)

// TestAddUpgradeAssetsVars checks the variables that the upgrade roles get. It changes the global dist.Sources, so it
// does not run in parallel.
func TestAddUpgradeAssetsVars(t *testing.T) {
	sources := dist.Sources

	t.Cleanup(func() { dist.Sources = sources })

	const release = "v1.36.5-rev.1"

	clusterDir := t.TempDir()
	assetsDir := filepath.Join(clusterDir, "infrastructure", "server", "assets")
	registry, furyctl := "registry", "furyctl"

	pull := map[any]any{"assets_registry": "registry.sighup.io"}
	copyFiles := map[any]any{"assets_dir": assetsDir}
	urls := map[any]any{}

	tests := []struct {
		name         string
		sources      string
		installer    string
		upgradeFiles *public.SpecInfrastructureUpgradeFiles
		wantDir      string
		wantVars     map[any]any
	}{
		{"oci, no key", dist.SourcesOCI, release, nil, assetsDir, pull},
		{"oci, no source", dist.SourcesOCI, release, &public.SpecInfrastructureUpgradeFiles{}, assetsDir, pull},
		{"oci, registry", dist.SourcesOCI, release, &public.SpecInfrastructureUpgradeFiles{Source: &registry}, assetsDir, pull},
		{"oci, furyctl", dist.SourcesOCI, release, &public.SpecInfrastructureUpgradeFiles{Source: &furyctl}, assetsDir, copyFiles},
		{"oci, installer from a branch", dist.SourcesOCI, "feat/x", &public.SpecInfrastructureUpgradeFiles{Source: &furyctl}, "", urls},
		{"git, no key", dist.SourcesGit, release, nil, "", urls},
		{"git, furyctl has no effect", dist.SourcesGit, release, &public.SpecInfrastructureUpgradeFiles{Source: &furyctl}, "", urls},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dist.Sources = tc.sources

			// The kubernetes phase must use the folder of the infrastructure phase.
			for _, phase := range []string{"infrastructure", "kubernetes"} {
				phasePath := filepath.Join(clusterDir, phase)
				vars := map[any]any{}

				addUpgradeAssetsVars(vars, phasePath, tc.installer, tc.upgradeFiles)

				assert.Equal(t, tc.wantDir, ociAssetsDir(phasePath, tc.installer), phase)
				assert.Equal(t, tc.wantVars, vars, phase)
			}
		})
	}
}
