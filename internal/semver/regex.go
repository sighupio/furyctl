// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package semver

import "regexp"

const Regex string = `v?(?P<major>0|[1-9]\d*)\.(?P<minor>0|[1-9]\d*)\.(?P<patch>0|[1-9]\d*)(?:-(?P<prerelease>(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+(?P<buildmetadata>[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?` //nolint:lll // cannot split regex in multiple lines.

var fullVersionRegexp = regexp.MustCompile("^" + Regex + "$")

// IsFullVersion reports whether v is a complete version (X.Y.Z, with or without v and a suffix), as a release tag is.
// NewVersion also accepts a branch or a commit that starts with a number, for example 2-rewrite.
func IsFullVersion(v string) bool {
	return fullVersionRegexp.MatchString(v)
}
