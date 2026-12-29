// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package main

import (
	"testing"
	"time"
)

func TestAwaitNewRelease(t *testing.T) {
	t.Parallel()

	done := make(chan string, 1)
	done <- "v1.0.0"

	if got := awaitNewRelease(done, time.Second); got != "v1.0.0" {
		t.Errorf("want v1.0.0, got %q", got)
	}

	if got := awaitNewRelease(make(chan string), time.Millisecond); got != "" {
		t.Errorf("want empty string after the timeout, got %q", got)
	}
}
