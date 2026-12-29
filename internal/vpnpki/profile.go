// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpnpki

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/template"

	iox "github.com/sighupio/furyctl/internal/x/io"
)

const (
	// DefaultPort is the OpenVPN port when none is configured.
	DefaultPort = 1194

	// The profile template is furyagent 0.4.0's, unchanged, because profiles must
	// stay byte for byte the same as the ones users already have. Do not "fix" cipher
	// or compression here, the server configuration relies on them.
	//
	//nolint:lll // the profile cannot be split over several lines.
	profileTemplate = `
client
dev tun
proto udp
remote-random
remote-cert-tls server
tls-version-min 1.2
tls-cipher TLS-ECDHE-RSA-WITH-AES-128-GCM-SHA256:TLS-ECDHE-ECDSA-WITH-AES-128-GCM-SHA256:TLS-ECDHE-RSA-WITH-AES-256-GCM-SHA384:TLS-DHE-RSA-WITH-AES-256-CBC-SHA256
cipher AES-256-CBC
auth SHA512
resolv-retry infinite
auth-retry none
nobind
key-direction 1
persist-key
persist-tun
compress lzo
verb 3
tls-client

{{ range $server := .Server }}remote {{ $server.Hostname }} {{ $server.Port }}
{{ end }}

<ca>
{{ .CACert }}</ca>

<cert>
{{ .ClientCert }}</cert>

<key>
{{ .ClientKey }}</key>

<tls-auth>
{{ .TLSAuthKey }}</tls-auth>
`
)

// ErrNoServers is returned when a profile is requested without any server.
var ErrNoServers = errors.New("at least one VPN server is required")

// Server is an OpenVPN server endpoint.
type Server struct {
	Host string
	Port int
}

// The field names below are the ones furyagent's template uses.
type profileServer struct {
	Hostname string
	Port     int
}

type profileData struct {
	CACert     string
	ClientCert string
	ClientKey  string
	TLSAuthKey string
	Server     []profileServer
}

// RenderProfile returns the .ovpn client profile for b, connecting to servers.
func RenderProfile(servers []Server, b *ClientBundle) ([]byte, error) {
	if len(servers) == 0 {
		return nil, ErrNoServers
	}

	data := profileData{
		CACert:     string(b.CACert),
		ClientCert: string(b.Cert),
		ClientKey:  string(b.Key),
		TLSAuthKey: string(b.TAKey),
	}

	for _, s := range servers {
		port := s.Port
		if port == 0 {
			port = DefaultPort
		}

		data.Server = append(data.Server, profileServer{Hostname: s.Host, Port: port})
	}

	tmpl, err := template.New("profile").Parse(profileTemplate)
	if err != nil {
		return nil, fmt.Errorf("error while parsing the VPN profile template: %w", err)
	}

	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return nil, fmt.Errorf("error while rendering the VPN profile: %w", err)
	}

	return out.Bytes(), nil
}

// WriteProfile writes a client profile, which holds the client private key, to path with mode 0600.
// It writes a temporary file in the same directory and renames it over path, so an existing file is
// replaced together with its mode and a profile is never left half written.
func WriteProfile(path string, profile []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("error while creating a temporary file for %s: %w", path, err)
	}

	// After the rename the temporary file no longer exists and the removal does nothing.
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(profile); err != nil {
		_ = tmp.Close() // The write error is the one to report.

		return fmt.Errorf("error while writing %s: %w", tmp.Name(), err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("error while writing %s: %w", tmp.Name(), err)
	}

	// CreateTemp already uses 0600, but the mode is set explicitly as it is the point of the function.
	if err := os.Chmod(tmp.Name(), iox.FullRWPermAccess); err != nil {
		return fmt.Errorf("error while setting the permissions of %s: %w", tmp.Name(), err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("error while writing %s: %w", path, err)
	}

	return nil
}
