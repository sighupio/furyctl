// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build integration

package netx_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gogetterx "github.com/sighupio/furyctl/internal/x/go-getter"
	netx "github.com/sighupio/furyctl/pkg/x/net"
)

// Reads the public registry.sighup.io/sd project with an anonymous pull.
func TestGoGetterClientDownloadsOCIArtifact(t *testing.T) {
	t.Parallel()

	client := netx.NewGoGetterClient()

	t.Run("module", func(t *testing.T) {
		t.Parallel()

		dst := filepath.Join(t.TempDir(), "auth")

		require.NoError(t, client.Download("oci://registry.sighup.io/sd/modules/auth:v0.9.0", dst))
		assert.FileExists(t, filepath.Join(dst, "README.md"))
		assert.DirExists(t, filepath.Join(dst, "katalog"))
	})

	t.Run("sysext is refused", func(t *testing.T) {
		t.Parallel()

		err := client.Download("oci://registry.sighup.io/sd/sysext/etcd:v3.6.16", filepath.Join(t.TempDir(), "etcd"))
		require.ErrorIs(t, err, gogetterx.ErrOCI)
		assert.Contains(t, err.Error(), "not a source artifact")
	})
}

// The etcd sysext of installer v1.36.5-rev.1, with its pin in immutable.yaml.
func TestPullFileFromRegistry(t *testing.T) {
	t.Parallel()

	for arch, pin := range map[string]string{
		"arm64": "af420ab5a3470b4022a7c5c72019f65190c2b818b80646099c43e2b6d998fb1a",
		"amd64": "e4b664b024e0a1ddef879189ff1862704c96a6c135afb560ae785f2904764085",
	} {
		dst := filepath.Join(t.TempDir(), "etcd-v3.6.16-"+arch+".raw")

		require.NoError(t, gogetterx.PullFile(context.Background(), "registry.sighup.io/sd/sysext/etcd:v3.6.16", arch,
			pin, dst, false, netx.NewProgressTracker()), arch)
		assert.FileExists(t, dst)
	}
}
