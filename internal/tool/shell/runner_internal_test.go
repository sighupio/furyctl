// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package shell

import (
	"testing"

	"github.com/stretchr/testify/assert"

	execx "github.com/sighupio/furyctl/internal/x/exec"
)

func TestExplainRefusedUpdate(t *testing.T) {
	t.Parallel()

	refused := []string{
		"kapp: Error: update daemonset/x (apps/v1) namespace: plug:",
		"  Updating resource daemonset/x (apps/v1) namespace: plug:",
		"    API server says:",
		"        Invalid value: {}: field is immutable (reason: Invalid)",
	}

	for name, tc := range map[string]struct {
		text []string
		want string
	}{
		"refused update": {refused, refusedUpdateNote},
		"refused, then a different error": {
			append(append([]string{}, refused...), "kapp: Error: Timed out waiting after 2h0m0s"), "",
		},
		"refused create after a replacement": {
			[]string{
				"kapp: Error: update daemonset/x (apps/v1) namespace: plug:",
				"  Creating resource daemonset/x (apps/v1) namespace: plug:",
				"    API server says: Invalid value: 99999 (reason: Invalid)",
			}, "",
		},
		"no kapp error": {[]string{"kustomize: error"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := &execx.CmdError{Text: tc.text}
			explainRefusedUpdate(e)
			assert.Equal(t, tc.want, e.Note)
		})
	}
}
