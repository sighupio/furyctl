// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package mise_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sighupio/furyctl/internal/tool/mise"
)

func TestEnv(t *testing.T) {
	t.Parallel()

	const plugins = "/bin/helm/plugins"

	noNotice := "1"

	tests := []struct {
		tool, plugins string
		want          map[string]string
	}{
		{"helm", plugins, map[string]string{"HELM_PLUGINS": plugins}},
		{"helm", "", map[string]string{}},
		{"helmfile", plugins, map[string]string{"HELM_PLUGINS": plugins, "HELMFILE_UPGRADE_NOTICE_DISABLED": noNotice}},
		{"helmfile", "", map[string]string{"HELMFILE_UPGRADE_NOTICE_DISABLED": noNotice}},
		{"kubectl", plugins, map[string]string{}},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, mise.Env(tt.tool, tt.plugins), "%s %q", tt.tool, tt.plugins)
	}
}
