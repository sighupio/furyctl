// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package cmd

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestShellQuote(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"", "/a b/bin", "it's", "$(echo x) $HOME `id`", `"x"\`} {
		out, err := exec.Command("sh", "-c", "printf %s "+shellQuote(s)).Output()
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}

		if string(out) != s {
			t.Errorf("%q: got %q", s, out)
		}
	}
}

func TestRunEnvChecks(t *testing.T) {
	// Not parallel: runEnv reads viper.
	t.Cleanup(viper.Reset)

	viper.Reset()
	viper.Set("config", filepath.Join(t.TempDir(), "none.yaml"))

	if err := runEnv([]string{"kubectl"}); !errors.Is(err, errEnvArgs) {
		t.Errorf("arguments: got %v, want %v", err, errEnvArgs)
	}

	viper.Set("outdir", ".furyctl")

	if err := runEnv(nil); !errors.Is(err, errExecOutdirInData) {
		t.Errorf("outdir: got %v, want %v", err, errExecOutdirInData)
	}
}
