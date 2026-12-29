// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package netx

import "regexp"

var (
	urlUserRegexp  = regexp.MustCompile(`://[^/\s'"]*@`)
	urlQueryRegexp = regexp.MustCompile(`\?[^\s'"]+`)
)

// Redact removes from the URLs in text the parts that can hold a credential: the user, and all the query parameters
// except ref. The RedactURL function of go-getter keeps a token that is the user, and the parameters that it does not
// know.
func Redact(text string) string {
	text = urlUserRegexp.ReplaceAllString(text, "://redacted@")

	return urlQueryRegexp.ReplaceAllStringFunc(text, func(query string) string {
		if ref := refRegexp.FindStringSubmatch(query); ref != nil {
			return "?ref=" + ref[1]
		}

		return ""
	})
}
