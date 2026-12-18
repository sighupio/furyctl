// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mise

import "path/filepath"

// HelmPluginsDir returns the folder where furyctl installs the helm plugins.
func HelmPluginsDir(binPath string) string {
	return filepath.Join(binPath, "helm", "plugins")
}

// Env returns the environment variables, other than PATH, that furyctl gives the tool when it runs it.
// The tool runners and furyctl exec both use it, so the tool gets the same environment in both.
// The pluginsDir argument is the helm plugins folder, empty for none.
func Env(tool, pluginsDir string) map[string]string {
	env := map[string]string{}

	if pluginsDir != "" && (tool == "helm" || tool == "helmfile") {
		env["HELM_PLUGINS"] = pluginsDir
	}

	// Else helmfile asks GitHub for a newer release on each run: slow, and it breaks air-gapped runs.
	if tool == "helmfile" {
		env["HELMFILE_UPGRADE_NOTICE_DISABLED"] = "1"
	}

	return env
}
