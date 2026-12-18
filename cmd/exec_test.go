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
		{args: []string{"--print-env", "--", "kubectl"}, want: errExecPrintEnv},
		{args: []string{"--", "true"}, outdir: "c/.furyctl/x/kubernetes", want: errExecOutdirInData},
		{args: []string{"--print-env"}, outdir: ".furyctl", want: errExecOutdirInData},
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
