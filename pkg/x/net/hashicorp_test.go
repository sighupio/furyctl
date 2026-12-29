// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package netx_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	getter "github.com/hashicorp/go-getter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	netx "github.com/sighupio/furyctl/pkg/x/net"
)

func Test_GoGetterClient_Download(t *testing.T) {
	t.Parallel()

	tmpDir, err := os.MkdirTemp("", "furyctl-clientget-test-")
	require.NoError(t, err, "error creating temp dir")

	in := filepath.Join(tmpDir, "in")
	out := filepath.Join(tmpDir, "out")

	err = os.MkdirAll(in, 0o755)
	require.NoError(t, err, "error creating temp dir")

	src, err := os.Create(filepath.Join(in, "test.txt"))
	require.NoError(t, err, "error creating temp input file")

	defer func() {
		src.Close()

		_ = os.RemoveAll(tmpDir)
	}()

	err = netx.NewGoGetterClient().Download(in, out)
	require.NoError(t, err, "error getting directory")

	_, err = os.Stat(filepath.Join(out, "test.txt"))
	require.NoError(t, err, "error getting file")
}

// git writes the URL of a clone, with its credentials, to .git/config.
func TestDownloadKeepsNoGitDir(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.txt"), []byte("content"), 0o600))

	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "."},
		{"-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "test"},
		{"update-server-info"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}

	srv := httptest.NewServer(http.FileServer(http.Dir(repo)))
	t.Cleanup(srv.Close)

	gitURL := "git::" + strings.Replace(srv.URL, "://", "://user:s3cret@", 1) + "/.git?ref=main"

	for name, src := range map[string]string{"git URL": gitURL, "local folder": repo} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			client := netx.WithLocalCache(netx.NewGoGetterClient(), filepath.Join(root, "cache"))

			require.NoError(t, client.Download(src, filepath.Join(root, "dst")))
			assert.FileExists(t, filepath.Join(root, "dst", "file.txt"))

			require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
				assert.NotEqual(t, ".git", filepath.Base(path), path)

				return err
			}))
		})
	}

	t.Run("file", func(t *testing.T) {
		t.Parallel()

		dst := filepath.Join(t.TempDir(), "dst.txt")

		require.NoError(t, netx.NewGoGetterClient().DownloadWithMode(
			filepath.Join(repo, "file.txt"), dst, getter.ClientModeFile, nil,
		))
		assert.FileExists(t, dst)
	})

	// The source is the folder of the user.
	t.Cleanup(func() { assert.DirExists(t, filepath.Join(repo, ".git")) })
}

func TestUrlHasForcedProtocol(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
		want bool
	}{
		{
			name: "test with http",
			url:  "http::test.com",
			want: true,
		},
		{
			name: "test without protocol",
			url:  "test.com",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := netx.NewGoGetterClient().URLHasForcedProtocol(tt.url)
			assert.Equal(t, tt.want, got, "urlHasForcedProtocol()")
		})
	}
}
