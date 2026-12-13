// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package renew

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// The configuration file uses a value that only the patched schema allows.
func TestNewRenewer_DistroPatches(t *testing.T) {
	const (
		schemaPath    = "schemas/public/onpremises-kfd-v1alpha2.json"
		schema        = `{"properties": {"spec": {"properties": {"type": {"enum": ["calico"]}}}}}`
		patchedSchema = `{"properties": {"spec": {"properties": {"type": {"enum": ["calico", "none"]}}}}}`
		furyctlYaml   = `apiVersion: kfd.sighup.io/v1alpha2
kind: OnPremises
metadata:
  name: test
spec:
  distributionVersion: v1.25.1
  type: none
`
	)

	kfd, err := os.ReadFile("../../internal/state/test_data/kfd.yaml")
	require.NoError(t, err)

	dir := t.TempDir()
	t.Chdir(dir)

	writeFile(t, "furyctl.yaml", furyctlYaml)
	writeFile(t, "distro/kfd.yaml", string(kfd))
	writeFile(t, filepath.Join("distro", schemaPath), schema)
	writeFile(t, filepath.Join("patches/v1.25.1", schemaPath), patchedSchema)

	tests := []struct {
		desc    string
		patches string
		wantErr string
	}{
		{desc: "no patches", patches: "", wantErr: "error while validating against schema"},
		{desc: "relative path", patches: "./patches"},
		{desc: "absolute path", patches: filepath.Join(dir, "patches")},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)

			viper.Set("config", "furyctl.yaml")
			viper.Set("outdir", dir)
			viper.Set("git-protocol", "https")
			viper.Set("distro-location", filepath.Join(dir, "distro"))
			viper.Set("distro-patches", tc.patches)
			viper.Set("skip-deps-download", true)
			viper.Set("skip-deps-validation", true)

			_, err := newRenewer()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)

				return
			}

			require.NoError(t, err)
		})
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))
	require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
}
