// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package shell

import (
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"

	execx "github.com/sighupio/furyctl/internal/x/exec"
)

const refusedUpdateNote = `
The API server refused to update a resource, and the resource was not replaced.
Make sure that your configuration and your patches are correct.
If they are correct, run furyctl apply again with --force replace-resources to replace the resource.

CAUTION: this deletes and creates again every resource that the API server refuses to update.
If one is a PVC, a CRD or a Namespace, its data or its custom resources are lost.`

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
	cmd.OnError = explainRefusedUpdate

	id := uuid.NewString()
	r.cmds[id] = cmd

	return cmd, id
}

func (r *Runner) deleteCmd(id string) {
	delete(r.cmds, id)
}

// explainRefusedUpdate adds how to continue when the script stopped because the API server refused an
// update of kapp. When kapp replaces the resource, the error says "Creating resource".
func explainRefusedUpdate(e *execx.CmdError) {
	out := strings.Join(e.Text, "\n")

	// The scripts can run kapp again after an error: only the last error counts.
	i := strings.LastIndex(out, "kapp: Error:")
	if i < 0 {
		return
	}

	if strings.Contains(out[i:], "Updating resource") && strings.Contains(out[i:], "(reason: Invalid)") {
		e.Note = refusedUpdateNote
	}
}
