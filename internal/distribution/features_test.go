// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package distribution_test

import (
	"path/filepath"
	"testing"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/distribution"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

func TestHasFeature(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		desc    string
		kfd     config.KFD
		feature distribution.Feature
		want    bool
	}{
		{
			desc: "v1.25 - has cluster upgrade",
			kfd: config.KFD{
				Version: "v1.25.0",
			},
			feature: distribution.FeatureClusterUpgrade,
			want:    false,
		},
		{
			desc: "v1.26 - has cluster upgrade",
			kfd: config.KFD{
				Version: "v1.26.4",
			},
			feature: distribution.FeatureClusterUpgrade,
			want:    true,
		},
		{
			desc: "v1.28 - has kapp support",
			kfd: config.KFD{
				Version: "v1.28.0",
				Tools: config.KFDTools{
					Common: config.KFDToolsCommon{
						Kapp: config.KFDTool{
							Version: "1.2.3",
						},
					},
				},
			},
			feature: distribution.FeatureKappSupport,
			want:    true,
		},
		{
			desc: "v1.29 - has kapp support - empty kapp",
			kfd: config.KFD{
				Version: "v1.29.0",
			},
			feature: distribution.FeatureKappSupport,
			want:    false,
		},
		{
			desc:    "v1.35.1 - no OCI artifacts",
			kfd:     config.KFD{Version: "v1.35.1"},
			feature: distribution.FeatureOCIArtifacts,
			want:    false,
		},
		{
			desc:    "v1.35.2 - has OCI artifacts",
			kfd:     config.KFD{Version: "v1.35.2"},
			feature: distribution.FeatureOCIArtifacts,
			want:    true,
		},
		{
			desc:    "v1.36.1-rc.0 - has OCI artifacts",
			kfd:     config.KFD{Version: "v1.36.1-rc.0"},
			feature: distribution.FeatureOCIArtifacts,
			want:    true,
		},
		{
			desc:    "branch - no OCI artifacts",
			kfd:     config.KFD{Version: "feat/release-v1.36.2"},
			feature: distribution.FeatureOCIArtifacts,
			want:    false,
		},
	}
	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			t.Parallel()

			got := distribution.HasFeature(tC.kfd, tC.feature)

			if got != tC.want {
				t.Errorf("got %t, want %t", got, tC.want)
			}
		})
	}
}

func TestFeatureNativeVPN(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		file string
		want bool
	}{
		// Furyagent under tools.eks keeps today's flow.
		{file: "v1.36.1.yaml", want: false},
		// Furyagent under tools.common, the older layout, keeps today's flow.
		{file: "v1.31.0.yaml", want: false},
		// Without furyagent the flow is the native one.
		{file: "native-vpn.yaml", want: true},
	}

	for _, tC := range testCases {
		t.Run(tC.file, func(t *testing.T) {
			t.Parallel()

			kfd, err := yamlx.FromFileV3[config.KFD](filepath.Join("testdata", "kfd", tC.file))
			if err != nil {
				t.Fatal(err)
			}

			if err := config.NewValidator().Struct(kfd); err != nil {
				t.Fatalf("kfd.yaml must stay valid: %v", err)
			}

			if got := distribution.HasFeature(kfd, distribution.FeatureNativeVPN); got != tC.want {
				t.Errorf("got %t, want %t", got, tC.want)
			}
		})
	}
}
