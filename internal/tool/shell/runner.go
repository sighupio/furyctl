// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package shell

import (
	"fmt"
	"io"

	"github.com/google/uuid"

	execx "github.com/sighupio/furyctl/internal/x/exec"
)

type Paths struct {
	Shell   string
	WorkDir string
}

type Runner struct {
	executor execx.Executor
	paths    Paths
	cmds     map[string]*execx.Cmd
}

func NewRunner(executor execx.Executor, paths Paths) *Runner {
	return &Runner{
		executor: executor,
		paths:    paths,
		cmds:     make(map[string]*execx.Cmd),
	}
}

func (r *Runner) CmdPath() string {
	return r.paths.Shell
}

func (*Runner) Version() (string, error) {
	return "", nil
}

func (r *Runner) Run(args ...string) (string, error) {
	// Scripts run long tools (ansible, kapp): show their last lines while they run.
	region := execx.NewOutputRegion()
	defer region.Clear()

	cmd, id := r.newCmd(args, region, region.Stream())
	defer r.deleteCmd(id)

	out, err := execx.CombinedOutput(cmd)
	if err != nil {
		return "", err //nolint:wrapcheck // The error names the command.
	}

	return out, nil
}

// Stdout runs a script whose stdout is data. Run also returns stderr, where a tool can write a warning.
func (r *Runner) Stdout(args ...string) (string, error) {
	cmd, id := r.newCmd(args, nil, nil)
	defer r.deleteCmd(id)

	if err := cmd.Run(); err != nil {
		return "", err //nolint:wrapcheck // The error names the command.
	}

	return cmd.Log.Out.String(), nil
}

func (r *Runner) Stop() error {
	for _, cmd := range r.cmds {
		if err := cmd.Stop(); err != nil {
			return fmt.Errorf("error stopping shell runner: %w", err)
		}
	}

	return nil
}

func (r *Runner) newCmd(args []string, out, errOut io.Writer) (*execx.Cmd, string) {
	cmd := execx.NewCmd(r.paths.Shell, execx.CmdOptions{
		Args:     args,
		Executor: r.executor,
		Out:      out,
		Err:      errOut,
		WorkDir:  r.paths.WorkDir,
	})

	id := uuid.NewString()
	r.cmds[id] = cmd

	return cmd, id
}

func (r *Runner) deleteCmd(id string) {
	delete(r.cmds, id)
}
