// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package semver_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sighupio/furyctl/internal/semver"
)

func TestGetVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		version string
		wantErr bool
	}{
		{
			name:    "valid version",
			version: "v1.2.3",
			wantErr: false,
		},
		{
			name:    "valid next version",
			version: "v1.2.3-next",
			wantErr: false,
		},
		{
			name:    "valid alpha version",
			version: "v1.2.3-alpha",
			wantErr: false,
		},
		{
			name:    "valid beta version",
			version: "v1.2.3-beta.2",
			wantErr: false,
		},
		{
			name:    "valid rc version",
			version: "v1.2.3-rc.3",
			wantErr: false,
		},
		{
			name:    "valid v-less version",
			version: "1.2.3",
			wantErr: false,
		},
		{
			name:    "valid numeric version",
			version: "11",
			wantErr: false,
		},
		{
			name:    "invalid string version",
			version: "asd",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := semver.NewVersion(tt.version)
			if tt.wantErr {
				assert.Error(t, err, "NewVersion() expected error")
			} else {
				assert.NoError(t, err, "NewVersion() unexpected error")
			}
		})
	}
}

func TestGetConstraint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		constraint string
		wantErr    bool
	}{
		{
			name:       "valid constraint",
			constraint: "v1.2.3",
			wantErr:    false,
		},
		{
			name:       "valid v-less constraint",
			constraint: "1.2.3",
			wantErr:    false,
		},
		{
			name:       "valid constraint with greater than",
			constraint: ">1.2.3",
			wantErr:    false,
		},
		{
			name:       "valid constraint with greater or equal than",
			constraint: ">=1.2.3",
			wantErr:    false,
		},
		{
			name:       "valid constraint with pessimistic",
			constraint: "~>1.2.3",
			wantErr:    false,
		},
		{
			name:       "valid constraint with wildcard",
			constraint: "*",
			wantErr:    false,
		},
		{
			name:       "invalid constraint",
			constraint: ">1.",
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := semver.NewConstraint(tt.constraint)
			if tt.wantErr {
				assert.Error(t, err, "NewConstraint() expected error")
			} else {
				assert.NoError(t, err, "NewConstraint() unexpected error")
			}
		})
	}
}

func TestIsFullVersion(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"v1.36.1":            true,
		"1.36.1":             true,
		"v1.36.5-rev.1-rc.1": true,
		"v1.36.1+build.1":    true,
		"":                   false,
		"main":               false,
		"v1.36":              false,
		"123":                false,
		"2-rewrite":          false,
		"v2-rewrite":         false,
		"1234-fix-etcd":      false,
		"7733d66f":           false,
		"v1.36.1/fix":        false,
		"release-v1.36.1":    false,
	}

	for version, want := range tests {
		t.Run(version, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, want, semver.IsFullVersion(version))
		})
	}
}
