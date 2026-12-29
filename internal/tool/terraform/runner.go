// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package terraform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/google/uuid"
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/sirupsen/logrus"

	execx "github.com/sighupio/furyctl/internal/x/exec"
	iox "github.com/sighupio/furyctl/internal/x/io"
)

type OutputJSON map[string]*tfjson.StateOutput

type Paths struct {
	Logs      string
	Outputs   string
	Plan      string
	Terraform string
	WorkDir   string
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
	return r.paths.Terraform
}

func (r *Runner) Init() error {
	// Always -no-color: the live region truncates lines by bytes and would cut color codes.
	args := []string{"init", "-upgrade", "-no-color"}

	region := execx.NewOutputRegion()
	defer region.Clear()

	cmd, id := r.newCmd(args, region, region.Stream())
	defer r.deleteCmd(id)

	if err := cmd.Run(); err != nil {
		return err //nolint:wrapcheck // The error names the command.
	}

	return nil
}

func (r *Runner) Plan(timestamp int64, params ...string) ([]byte, error) {
	args := []string{"plan"}
	out := []byte{}

	if len(params) > 0 {
		args = append(args, params...)
	}

	args = append(args, "-no-color", "-out", "plan/terraform.plan")

	region := execx.NewOutputRegion()
	defer region.Clear()

	cmd, id := r.newCmd(args, region, region.Stream())
	defer r.deleteCmd(id)

	if err := cmd.Run(); err != nil {
		return out, err //nolint:wrapcheck // The error names the command.
	}

	err := os.WriteFile(path.Join(r.paths.Plan,
		fmt.Sprintf("plan-%d.log", timestamp)),
		cmd.Log.Out.Bytes(),
		iox.FullRWPermAccess)
	if err != nil {
		return out, fmt.Errorf("error writing terraform plan log: %w", err)
	}

	out = cmd.Log.Out.Bytes()

	return out, nil
}

func (r *Runner) Apply(timestamp int64) error {
	region := execx.NewOutputRegion()
	defer region.Clear()

	// -json prints one object per line: show only its human-readable message.
	cmd, applyID := r.newCmd(
		[]string{"apply", "-no-color", "-json", "plan/terraform.plan"},
		&jsonMessageWriter{w: region},
		&jsonMessageWriter{w: region.Stream()},
	)
	// The output is JSON too: the error and the output file show its messages.
	cmd.OnError = func(e *execx.CmdError) {
		e.Text = jsonText(e.Text)
		e.Block = execx.Tail(e.Text, execx.OutputLines)
	}
	defer r.deleteCmd(applyID)

	if err := cmd.Run(); err != nil {
		return err //nolint:wrapcheck // The error names the command.
	}

	if err := os.WriteFile(
		path.Join(r.paths.Logs, fmt.Sprintf("%d.log", timestamp)),
		cmd.Log.Out.Bytes(),
		iox.FullRWPermAccess,
	); err != nil {
		return fmt.Errorf("error writing terraform apply log: %w", err)
	}

	return nil
}

func (r *Runner) Output() (OutputJSON, error) {
	var oj OutputJSON

	cmd, outputID := r.newCmd([]string{"output", "-json"}, nil, nil)
	defer r.deleteCmd(outputID)

	if err := cmd.Run(); err != nil {
		return oj, fmt.Errorf("cannot access terraform apply output: %w", err)
	}

	if err := os.WriteFile(
		path.Join(r.paths.Outputs, "output.json"),
		cmd.Log.Out.Bytes(),
		iox.FullRWPermAccess,
	); err != nil {
		return oj, fmt.Errorf("error writing terraform apply outputs: %w", err)
	}

	if err := json.Unmarshal(cmd.Log.Out.Bytes(), &oj); err != nil {
		return oj, fmt.Errorf("error unmarshalling terraform apply outputs: %w", err)
	}

	return oj, nil
}

func (r *Runner) State(params ...string) (string, error) {
	cmd, outputID := r.newCmd(append([]string{"state"}, params...), nil, nil)

	defer r.deleteCmd(outputID)

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("cannot access terraform state: %w", err)
	}

	return cmd.Log.Out.String(), nil
}

// StatePull returns the raw state, as `state pull` prints it. The state can hold secrets, so the
// command runs as sensitive and its output reaches neither the log nor the terminal. Only the error
// output, which has no state in it, goes into the returned error.
func (r *Runner) StatePull() (string, error) {
	cmd := execx.NewCmd(r.paths.Terraform, execx.CmdOptions{
		Args:      []string{"state", "pull"},
		Executor:  r.executor,
		WorkDir:   r.paths.WorkDir,
		Sensitive: true,
	})

	id := uuid.NewString()
	r.cmds[id] = cmd

	defer r.deleteCmd(id)

	out, outOK := cmd.Stdout.(*bytes.Buffer)
	errOut, errOK := cmd.Stderr.(*bytes.Buffer)

	if !outOK || !errOK {
		return "", execx.ErrCastingToBuffer
	}

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("cannot access terraform state: %w: %s", err, strings.TrimSpace(errOut.String()))
	}

	return out.String(), nil
}

// HasState reports whether the state holds the resource at address. The check is a probe: when it
// fails, it saves no output file.
func (r *Runner) HasState(address string) bool {
	cmd, id := r.newCmd([]string{"state", "show", address}, nil, nil)
	defer r.deleteCmd(id)

	cmd.Probe = true

	if err := cmd.Run(); err != nil {
		logrus.Debugf("terraform state has no %s: %v", address, err)

		return false
	}

	return true
}

func (r *Runner) Destroy() error {
	args := []string{"destroy", "-auto-approve", "-no-color"}

	region := execx.NewOutputRegion()
	defer region.Clear()

	cmd, id := r.newCmd(args, region, region.Stream())
	defer r.deleteCmd(id)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("error running terraform destroy: %w", err)
	}

	return nil
}

func (r *Runner) Version() (string, error) {
	args := []string{"version"}

	cmd, id := r.newCmd(args, nil, nil)
	defer r.deleteCmd(id)

	log, err := execx.CombinedOutput(cmd)
	if err != nil {
		return "", fmt.Errorf("error running terraform version: %w", err)
	}

	return log, nil
}

func (r *Runner) Stop() error {
	for _, cmd := range r.cmds {
		if err := cmd.Stop(); err != nil {
			return fmt.Errorf("error stopping terraform runner: %w", err)
		}
	}

	return nil
}

// newCmd builds a terraform command. Non-nil out and errOut also get stdout and stderr.
func (r *Runner) newCmd(args []string, out, errOut io.Writer) (*execx.Cmd, string) {
	cmd := execx.NewCmd(r.paths.Terraform, execx.CmdOptions{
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
