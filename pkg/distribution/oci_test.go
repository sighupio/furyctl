// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package distribution_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	dist "github.com/sighupio/furyctl/pkg/distribution"
)

func TestOCIRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, sources, version, want string
		wantOK                       bool
	}{
		{"git sources", dist.SourcesGit, "v1.36.1", "", false},
		{"semver", dist.SourcesOCI, "v1.36.1", "oci://registry.sighup.io/sd/distribution:v1.36.1", true},
		{"rc tag", dist.SourcesOCI, "v1.35.3-rc.0", "oci://registry.sighup.io/sd/distribution:v1.35.3-rc.0", true},
		{"revision", dist.SourcesOCI, "v1.36.5-rev.1-rc.1", "oci://registry.sighup.io/sd/distribution:v1.36.5-rev.1-rc.1", true},
		{"branch keeps git", dist.SourcesOCI, "feat/release-v1.35.3", "", false},
		{"branch that starts with a number", dist.SourcesOCI, "1234-fix-etcd", "", false},
		{"branch that starts with v and a number", dist.SourcesOCI, "v2-rewrite", "", false},
		{"commit", dist.SourcesOCI, "7733d66f1c0a4d1f0a1b2c3d4e5f60718293a4b5", "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := dist.OCIRef(tc.sources, "distribution", tc.version)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestResolveSources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, sources, version, want string
	}{
		{"auto from the gate", dist.SourcesAuto, "v1.35.2", dist.SourcesOCI},
		{"auto below the gate", dist.SourcesAuto, "v1.35.1", dist.SourcesGit},
		{"auto with a branch", dist.SourcesAuto, "feat/release-v1.36.2", dist.SourcesGit},
		{"auto with a branch that starts with a number", dist.SourcesAuto, "2-rewrite", dist.SourcesGit},
		{"git forces git", dist.SourcesGit, "v1.36.1", dist.SourcesGit},
		{"oci forces oci", dist.SourcesOCI, "v1.34.4", dist.SourcesOCI},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, dist.ResolveSources(tc.sources, tc.version))
		})
	}
}

func TestOCIErrorKeepsCauseAndGivesSolution(t *testing.T) {
	t.Parallel()

	cause := errors.New("not found")
	err := dist.OCIError(cause)

	assert.ErrorIs(t, err, cause)
	assert.Contains(t, err.Error(), "set sources to git")
}
