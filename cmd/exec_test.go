// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package cmd

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// TestRunExecChecks covers the checks that run before the download of the distribution.
func TestRunExecChecks(t *testing.T) {
	// Not parallel: runExec reads viper.
	tests := []struct {
		args   []string
		outdir string
		want   error
	}{
		{args: []string{"kubectl", "get", "pods"}, want: errExecUsage},
		{args: []string{"--"}, want: errExecUsage},
		{args: []string{"kubectl", "--", "get"}, want: errExecUsage},
		{args: []string{"--", "true"}, outdir: "c/.furyctl/x/kubernetes", want: errExecOutdirInData},
	}

	for _, tt := range tests {
		viper.Reset()
		viper.Set("outdir", tt.outdir)
		// A missing file: if a check stops working, the download fails at once, with no network access.
		viper.Set("config", filepath.Join(t.TempDir(), "none.yaml"))

		cmd := NewExecCmd()
		if err := cmd.ParseFlags(tt.args); err != nil {
			t.Fatalf("%v: %v", tt.args, err)
		}

		if err := viper.BindPFlags(cmd.Flags()); err != nil {
			t.Fatal(err)
		}

		if err := runExec(cmd, cmd.Flags().Args()); !errors.Is(err, tt.want) {
			t.Errorf("%v: got %v, want %v", tt.args, err, tt.want)
		}
	}

	viper.Reset()
}
