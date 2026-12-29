// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package get_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/cmd/get"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

func vpnReport() get.VPNClientsReport {
	day := func(d int) time.Time { return time.Date(2027, 1, d, 0, 0, 0, 0, time.UTC) }

	return get.VPNClientsReport{
		ServerCertificateNotAfter: day(20),
		Clients: []vpnpki.ClientStatus{
			{Name: "alice", NotAfter: day(10)},
			{Name: "bob", NotAfter: day(11), Revoked: true, RevokedAt: day(5)},
			{Name: "carol", NotAfter: day(1), Expired: true},
		},
	}
}

func TestWriteVPNClientsTable(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	require.NoError(t, get.WriteVPNClients(&out, "table", vpnReport()))

	want := "VPN server certificate expires on 2027-01-20\n\n" +
		"NAME   STATUS   EXPIRES     REVOKED\n" +
		"alice  active   2027-01-10  -\n" +
		"bob    revoked  2027-01-11  2027-01-05\n" +
		"carol  expired  2027-01-01  -\n"
	assert.Equal(t, want, out.String())
}

func TestWriteVPNClientsJSON(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	require.NoError(t, get.WriteVPNClients(&out, "json", vpnReport()))

	var got map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	assert.Equal(t, "2027-01-20T00:00:00Z", got["serverCertificateNotAfter"])
	require.Len(t, got["clients"], 3)
	assert.NotContains(t, out.String(), "PRIVATE KEY")
}

//nolint:paralleltest // it changes the global log level.
func TestQuietLogForJSON(t *testing.T) {
	level := logrus.GetLevel()
	t.Cleanup(func() { logrus.SetLevel(level) })

	tests := []struct {
		format string
		want   logrus.Level
	}{
		{format: "json", want: logrus.ErrorLevel},
		{format: "table", want: logrus.InfoLevel},
	}

	for _, tt := range tests {
		logrus.SetLevel(logrus.InfoLevel)
		get.QuietLogForJSON(tt.format)
		assert.Equal(t, tt.want, logrus.GetLevel(), "format %s", tt.format)
	}
}
