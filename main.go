// Copyright © 2017-present SIGHUP SRL support@sighup.io
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"os"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/cmd"
	"github.com/sighupio/furyctl/internal/app"
	"github.com/sighupio/furyctl/internal/flags"
	"github.com/sighupio/furyctl/internal/semver"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	osx "github.com/sighupio/furyctl/internal/x/os"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

// newReleaseWait limits how long furyctl waits for the release check after the command ends.
const newReleaseWait = time.Second

var (
	version   = "unknown"
	gitCommit = "unknown"
	buildTime = "unknown"
	goVersion = "unknown"
	osArch    = "unknown"
)

func main() {
	os.Exit(exec())
}

func exec() int {
	log := &logrus.Logger{
		Out: os.Stdout,
		Formatter: &logrus.TextFormatter{
			ForceColors:      true,
			DisableTimestamp: true,
		},
		Level: logrus.DebugLevel,
	}

	app.Versions = app.VersionsCtn{
		Version:   version,
		GitCommit: gitCommit,
		BuildTime: buildTime,
		GoVersion: goVersion,
		OSArch:    osArch,
	}

	root := cmd.NewRootCmd()

	// No check for exec and env: exec replaces furyctl, and env does not show the notice, so it must not wait for it.
	if c, _, err := root.Find(os.Args[1:]); err != nil || (c.Name() != flags.CommandExec && c.Name() != flags.CommandEnv) {
		newRel := make(chan string, 1)

		go func() {
			defer close(newRel)

			if v, err := app.CheckNewRelease(version); err == nil {
				newRel <- v
			}
		}()

		// The notice comes after the command, because a line printed in between breaks the in-place
		// redraws of the live log region and the node status table.
		defer printNewRelease(newRel, newReleaseWait)
	}

	execx.HandleSignals()

	defer osx.RemoveTempDirs()

	if _, err := root.ExecuteC(); err != nil {
		statusx.Error(err.Error())

		// The global logger writes to the terminal and to the log file. Before the root pre-run
		// configures it, for example on an unknown flag, there is no log file.
		if execx.LogFile != nil {
			logrus.Error(err)
		} else {
			log.Error(err)
		}

		return 1
	}

	return 0
}

func printNewRelease(newRel <-chan string, wait time.Duration) {
	if v := awaitNewRelease(newRel, wait); v != "" {
		// Stderr keeps the notice out of output that other programs read, for example `get cluster-info --format json`.
		// The global level stays in force: completion commands set it to fatal to keep their output clean.
		log := &logrus.Logger{
			Out: os.Stderr,
			Formatter: &logrus.TextFormatter{
				DisableTimestamp: true,
				ForceColors:      !execx.NoTTY,
				DisableColors:    execx.NoTTY,
			},
			Level: logrus.GetLevel(),
		}

		log.Warnf(
			"furyctl %s is available, this is %s. Consider updating: new SD versions need a new release of furyctl.",
			semver.EnsurePrefix(v),
			semver.EnsurePrefix(version),
		)
	}
}

// awaitNewRelease returns an empty string if the check does not end within wait.
func awaitNewRelease(newRel <-chan string, wait time.Duration) string {
	select {
	case v := <-newRel:
		return v

	case <-time.After(wait):
		return ""
	}
}
