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
	"sync"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/cmd"
	"github.com/sighupio/furyctl/internal/app"
	"github.com/sighupio/furyctl/internal/flags"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	osx "github.com/sighupio/furyctl/internal/x/os"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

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
	wg := &sync.WaitGroup{}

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

	// The release message would go into the output of the command of exec, or into the eval of env.
	if c, _, err := root.Find(os.Args[1:]); err != nil || (c.Name() != flags.CommandExec && c.Name() != flags.CommandEnv) {
		wg.Go(func() { checkNewRelease(version) })
	}

	defer wg.Wait()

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

func checkNewRelease(v string) {
	newRel, err := app.CheckNewRelease(v)
	if err != nil {
		logrus.Trace(err)

		return
	}

	if newRel != "" {
		logrus.Infof("There is a newer release available: %s", newRel)

		return
	}
}
