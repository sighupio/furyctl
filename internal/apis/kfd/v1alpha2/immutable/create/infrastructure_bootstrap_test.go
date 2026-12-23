// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package create

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v2"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	"github.com/sighupio/furyctl/internal/cluster"
)

// TestRawNodesByHostnamePassesThroughEveryField is the data-passthrough contract
// for the butane phase: the raw node handed to the templates must carry every
// sub-tree the templates read, including the free-form ones furyctl does not model
// on its typed config struct (network.ethernets, storage.{files,links,directories,
// additionalDisks}, systemd.units, passwd). If a future refactor reintroduces a
// lossy typed round-trip, these assertions fail.
func TestRawNodesByHostnamePassesThroughEveryField(t *testing.T) {
	t.Parallel()

	const sample = `
spec:
  infrastructure:
    nodes:
      - hostname: node01.example.com
        macAddress: 52:54:00:10:00:01
        arch: x86-64
        kernelParameters:
          - quiet
        storage:
          installDisk: /dev/sda
          additionalDisks:
            - device: /dev/sdb
          files:
            - path: /etc/example
          links:
            - path: /etc/link
          directories:
            - path: /etc/dir
        network:
          ethernets:
            eth0:
              addresses:
                - 192.168.1.10/24
        systemd:
          units:
            - name: example.service
        passwd:
          users:
            - name: core
`

	var conf map[any]any
	err := yaml.Unmarshal([]byte(sample), &conf)
	require.NoError(t, err, "unmarshal sample")

	nodes, err := rawNodesByHostname(conf)
	require.NoError(t, err, "rawNodesByHostname")

	raw, ok := nodes["node01.example.com"].(map[any]any)
	require.True(t, ok, "node not indexed by hostname, got %#v", nodes)

	for _, key := range []string{"kernelParameters", "network", "systemd", "passwd", "storage"} {
		assert.Contains(t, raw, key, "node sub-tree %q was not passed through", key)
	}

	network, ok := raw["network"].(map[any]any)
	require.True(t, ok, "network is not a map, got %T", raw["network"])

	assert.Contains(t, network, "ethernets", "network.ethernets was not passed through")

	storage, ok := raw["storage"].(map[any]any)
	require.True(t, ok, "storage is not a map, got %T", raw["storage"])

	for _, key := range []string{"installDisk", "additionalDisks", "files", "links", "directories"} {
		assert.Contains(t, storage, key, "storage.%s was not passed through", key)
	}
}

func TestRawNodesByHostnameErrors(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"missing spec":           `kind: Immutable`,
		"missing infrastructure": "spec: {}",
		"nodes not a list":       "spec:\n  infrastructure:\n    nodes: nope",
		"node without hostname":  "spec:\n  infrastructure:\n    nodes:\n      - macAddress: x",
	}

	for name, sample := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var conf map[any]any
			err := yaml.Unmarshal([]byte(sample), &conf)
			require.NoError(t, err, "unmarshal sample")

			_, err = rawNodesByHostname(conf)
			assert.ErrorIs(t, err, ErrImmutableConfigMalformed)
		})
	}
}

// TestExtractUsedArchitectures covers the list that drives the Flatcar artifact
// download: each architecture appears once, and the order follows the nodes as the
// configuration declares them. The order matters because the previous
// implementation returned the iteration order of a map, so two runs on the same
// configuration could disagree.
func TestExtractUsedArchitectures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		desc  string
		archs []public.Arch
		want  []string
	}{
		{
			desc:  "no nodes",
			archs: nil,
			want:  []string{},
		},
		{
			desc:  "one architecture repeated",
			archs: []public.Arch{"x86-64", "x86-64", "x86-64"},
			want:  []string{"x86-64"},
		},
		{
			desc:  "two architectures keep the declaration order",
			archs: []public.Arch{"arm64", "x86-64", "arm64", "x86-64"},
			want:  []string{"arm64", "x86-64"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			nodes := lo.Map(tc.archs, func(arch public.Arch, i int) public.SpecInfrastructureNode {
				return public.SpecInfrastructureNode{
					Hostname: fmt.Sprintf("node%02d.example.com", i),
					Arch:     arch,
				}
			})

			infra := &Infrastructure{
				furyctlConf: public.ImmutableKfdV1Alpha2{
					Spec: public.Spec{
						Infrastructure: public.SpecInfrastructure{Nodes: nodes},
					},
				},
			}

			assert.Equal(t, tc.want, infra.extractUsedArchitectures())
		})
	}
}

// TestDownloadAssetsSkippedWhenNoNodeBoots checks the gate only: with no immutable.yaml in the
// phase folder, a download that starts fails before it reaches the network.
func TestDownloadAssetsSkippedWhenNoNodeBoots(t *testing.T) {
	t.Parallel()

	newInfra := func(skipBootWait bool) *Infrastructure {
		return &Infrastructure{
			OperationPhase: &cluster.OperationPhase{Path: t.TempDir()},
			skipBootWait:   skipBootWait,
		}
	}

	require.NoError(t, newInfra(true).downloadAssets([]string{"x86-64"}))
	require.ErrorContains(t, newInfra(false).downloadAssets([]string{"x86-64"}), "error getting immutable assets")
}

// TestLocalFilesInNodeIgnition renders the node through the templates, because the template mapper
// changes the relative paths before Butane reads them.
func TestLocalFilesInNodeIgnition(t *testing.T) {
	t.Parallel()

	const node = "node01.example.com"

	generate := func(t *testing.T, contents string) (string, string, error) {
		t.Helper()

		root := t.TempDir()
		configDir := filepath.Join(root, "config")
		distroDir := filepath.Join(root, "distro")
		workDir := filepath.Join(root, "work")
		butaneDir := filepath.Join(distroDir, "templates", "infrastructure", "immutable", "butane")

		for path, content := range map[string]string{
			filepath.Join(root, "outside.conf"):             "outside",
			filepath.Join(configDir, "id.pub"):              "ssh-ed25519 AAAA",
			filepath.Join(configDir, "name"):                "local.conf",
			filepath.Join(configDir, "files", "local.conf"): "from-local-file",
			filepath.Join(configDir, "furyctl.yaml"): `
spec:
  infrastructure:
    nodes:
      - hostname: ` + node + `
        storage:
          files:
            - path: /etc/example.conf
              ` + contents,
			filepath.Join(butaneDir, "_helpers.tpl"): "",
			filepath.Join(butaneDir, "worker.bu.tpl"): `variant: flatcar
version: 1.1.0
storage:
  files:
{{ .data.node.storage.files | toYaml | indent 4 }}
`,
			filepath.Join(butaneDir, "install-flatcar.bu.tpl"): "variant: flatcar\nversion: 1.1.0\n",
			filepath.Join(workDir, "vendor", "installers", "immutable", "immutable.yaml"): `
kubernetes:
  1.0.0:
    imageRegistry: registry.example.com
    sandboxTag: "1"
`,
		} {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		}

		publicNode := public.SpecInfrastructureNode{Hostname: node, MacAddress: "52:54:00:10:00:01"}

		infra := &Infrastructure{
			OperationPhase: &cluster.OperationPhase{Path: filepath.Join(workDir, "infrastructure")},
			paths: cluster.CreatorPaths{
				ConfigPath: filepath.Join(configDir, "furyctl.yaml"),
				DistroPath: distroDir,
			},
			furyctlConf: public.ImmutableKfdV1Alpha2{
				Spec: public.Spec{
					Infrastructure: public.SpecInfrastructure{
						IpxeServer: &public.SpecInfrastructureIpxeServer{Url: "http://localhost:8080"},
						Nodes:      []public.SpecInfrastructureNode{publicNode},
						Ssh:        public.SpecInfrastructureSSH{PublicKeyPath: new(filepath.Join(configDir, "id.pub"))},
					},
					Kubernetes: public.SpecKubernetes{
						NodeGroups: []public.SpecKubernetesNodeGroup{{Nodes: []public.Member{{Hostname: node}}}},
					},
				},
			},
		}
		infra.kfdManifest.Kubernetes.Immutable.Version = "1.0.0"

		if err := infra.renderButaneTemplates(); err != nil {
			return "", configDir, err
		}

		if err := infra.generateNodeIgnition(publicNode); err != nil {
			return "", configDir, err
		}

		ignition, err := os.ReadFile(
			filepath.Join(infra.Path, "server", "ignition", "52-54-00-10-00-01", "node-configuration.json"),
		)

		return string(ignition), configDir, err
	}

	for desc, contents := range map[string]string{
		"contents":          "contents: {local: files/local.conf}",
		"contents with ./":  "contents: {local: ./files/local.conf}",
		"append":            "append: [{local: files/local.conf}]",
		"append with ./":    "append: [{local: ./files/local.conf}]",
		"dynamic file name": `contents: {local: "files/{file://./name}"}`,
	} {
		t.Run(desc, func(t *testing.T) {
			t.Parallel()

			ignition, _, err := generate(t, contents)
			require.NoError(t, err)
			assert.Contains(t, ignition, "data:,from-local-file")
		})
	}

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()

		_, configDir, err := generate(t, "contents: {local: ./missing.conf}")
		require.ErrorContains(t, err, "open "+filepath.Join(configDir, "missing.conf")+": no such file or directory")
	})

	for desc, path := range map[string]string{
		"parent folder": "../outside.conf",
		"absolute path": "/etc/hosts",
	} {
		t.Run(desc, func(t *testing.T) {
			t.Parallel()

			_, _, err := generate(t, "contents: {local: "+path+"}")
			require.ErrorIs(t, err, ErrLocalFileOutsideConfigDir)
			require.ErrorContains(t, err, path)
			require.ErrorContains(t, err, node)
		})
	}
}
