// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package netx_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	netx "github.com/sighupio/furyctl/pkg/x/net"
)

func TestRedact(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want string
	}{
		{"password", "git::https://user:s3cret@github.com/a/b?ref=x", "git::https://redacted@github.com/a/b?ref=x"},
		{"token as the user", "git::https://t0ken@github.com/a/b", "git::https://redacted@github.com/a/b"},
		{"query", "https://h/a.tgz?access_token=s3cret&ref=v1.2.3&depth=1", "https://h/a.tgz?ref=v1.2.3"},
		{"query without ref", "https://h/a.tgz?access_token=s3cret", "https://h/a.tgz"},
		{"error text", "Get 'https://u:s3cret@h/a?sig=s3cret': EOF", "Get 'https://redacted@h/a': EOF"},
		{"two URLs", "https://a:b@h/x https://c:d@h/y", "https://redacted@h/x https://redacted@h/y"},
		{"scp form", "git::git@github.com:sighupio/x?ref=v1.2.3", "git::git@github.com:sighupio/x?ref=v1.2.3"},
		{"oci tag", "oci://registry.sighup.io/sd/x:v1.2.3", "oci://registry.sighup.io/sd/x:v1.2.3"},
		{"oci digest", "oci://registry.sighup.io/sd/x@sha256:abc", "oci://registry.sighup.io/sd/x@sha256:abc"},
		{"local folder", "/home/me/module-logging", "/home/me/module-logging"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, netx.Redact(tc.text))
		})
	}
}

// Not parallel: the test reads the output of the global logger.
func TestGoGetterClientLogsNoCredentials(t *testing.T) { //nolint:paralleltest // See above.
	var log bytes.Buffer

	out, level := logrus.StandardLogger().Out, logrus.GetLevel()

	logrus.SetOutput(&log)
	logrus.SetLevel(logrus.DebugLevel)
	t.Cleanup(func() {
		logrus.SetOutput(out)
		logrus.SetLevel(level)
	})

	// Nothing listens on port 1.
	for _, src := range []string{
		"git::https://user:s3cret@127.0.0.1:1/x?ref=main",
		"git::https://s3cret@127.0.0.1:1/x?ref=main",
		"https://user:s3cret@127.0.0.1:1/x.tgz?access_token=s3cret",
	} {
		require.Error(t, netx.NewGoGetterClient().Download(src, filepath.Join(t.TempDir(), "dst")))
	}

	assert.Contains(t, log.String(), "127.0.0.1:1/x")
	assert.NotContains(t, log.String(), "s3cret")
}
