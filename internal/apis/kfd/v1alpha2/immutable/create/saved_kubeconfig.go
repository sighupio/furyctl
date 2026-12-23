// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

const apiProbeTimeout = 10 * time.Second

var (
	errSavedKubeconfig = errors.New("the file is not a valid kubeconfig")
	errOtherCluster    = errors.New("the file is for a different cluster")
)

type savedKubeconfig struct {
	Clusters []savedCluster `yaml:"clusters"`
}

type savedCluster struct {
	Cluster savedServer `yaml:"cluster"`
}

type savedServer struct {
	Server string `yaml:"server"`
	CA     string `yaml:"certificate-authority-data"` //nolint:tagliatelle // The kubeconfig format sets this name.
}

// probeSavedKubeconfig returns no error when file is for the cluster at address and its API answers.
// The work folder has the name of the cluster only, so file can be from a different cluster with the
// same name.
func probeSavedKubeconfig(file, address string) error {
	kubeconfig, err := yamlx.FromFileV3[savedKubeconfig](file)
	if err != nil {
		return fmt.Errorf("error reading the file: %w", err)
	}

	if len(kubeconfig.Clusters) == 0 {
		return errSavedKubeconfig
	}

	saved := kubeconfig.Clusters[0].Cluster

	if !strings.EqualFold(saved.Server, "https://"+address) {
		return fmt.Errorf("%w: its server is %s, and spec.kubernetes.controlPlane.address is %s",
			errOtherCluster, saved.Server, address)
	}

	ca, err := base64.StdEncoding.DecodeString(saved.CA)
	if err != nil {
		return fmt.Errorf("%w: %w", errSavedKubeconfig, err)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errSavedKubeconfig
	}

	return probeAPI(saved.Server, roots)
}

// probeAPI accepts each HTTP status, also 401 and 503: only the cluster of roots can complete the TLS
// handshake, so a reply shows that it exists. The probe sends no credentials, because the saved client
// certificate can be expired.
func probeAPI(server string, roots *x509.CertPool) error {
	ctx, cancel := context.WithTimeout(context.Background(), apiProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/version", nil)
	if err != nil {
		return fmt.Errorf("error creating the request to the Kubernetes API: %w", err)
	}

	client := &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
	}}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the Kubernetes API does not answer: %w", err)
	}

	_ = resp.Body.Close()

	return nil
}
