// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package flags_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"

	"github.com/sighupio/furyctl/internal/flags"
)

// The arguments after "--" belong to the command of furyctl exec, so a -c there is not the furyctl configuration.
func TestLoadAndMergeGlobalFlagsFromArgs_StopsAtDash(t *testing.T) {
	// Not parallel: the test changes os.Args, the current folder and viper.
	t.Chdir(t.TempDir())
	t.Cleanup(viper.Reset)

	args := os.Args
	t.Cleanup(func() { os.Args = args })

	// A configuration that furyctl rejects: the variable is empty.
	cfg := filepath.Join(t.TempDir(), "other.yaml")
	if err := os.WriteFile(cfg, []byte("flags:\n  global:\n    log: \"{env://FURYCTL_TEST_UNSET_VAR}/x.log\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	os.Args = []string{"furyctl", "exec", "-c", cfg, "--", "true"}
	assert.Error(t, flags.LoadAndMergeGlobalFlagsFromArgs())

	os.Args = []string{"furyctl", "exec", "--", "kubectl", "-c", cfg}
	assert.NoError(t, flags.LoadAndMergeGlobalFlagsFromArgs())
}
