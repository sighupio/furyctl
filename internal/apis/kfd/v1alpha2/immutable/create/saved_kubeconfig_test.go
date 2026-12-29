// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package create //nolint:testpackage // exercises the unexported probe of the saved kubeconfig.

import (
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	"github.com/sighupio/furyctl/internal/cluster"
)

// The address of furyctl.yaml can be a dynamic value, and the file is in the kubernetes phase folder.
func TestCheckNoClusterDynamicAddress(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)

	t.Setenv("TEST_API_ADDRESS", strings.TrimPrefix(srv.URL, "https://"))

	p := &PreFlight{paths: cluster.CreatorPaths{WorkDir: t.TempDir()}}
	p.furyctlConf.Spec.Kubernetes = public.SpecKubernetes{
		ControlPlane: public.SpecKubernetesControlPlane{Address: "{env://TEST_API_ADDRESS}"},
	}

	warning, err := p.checkNoCluster()
	require.NoError(t, err)
	require.Empty(t, warning)

	writeKubeconfig(t, srv, filepath.Join(p.paths.WorkDir, "kubernetes", "admin.conf"))

	_, err = p.checkNoCluster()
	require.ErrorIs(t, err, errClusterUnreachable)
}

// writeKubeconfig writes the kubeconfig of srv, as the kubernetes phase does.
func writeKubeconfig(t *testing.T, srv *httptest.Server, file string) {
	t.Helper()

	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil,
		"clusters:\n- cluster:\n    certificate-authority-data: %s\n    server: %s\n  name: c\n",
		base64.StdEncoding.EncodeToString(ca), srv.URL), 0o600))
}

func TestProbeSavedKubeconfig(t *testing.T) {
	t.Parallel()

	api := func(status int) *httptest.Server {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)

		return srv
	}

	save := func(srv *httptest.Server) string {
		file := filepath.Join(t.TempDir(), "admin.conf")
		writeKubeconfig(t, srv, file)

		return file
	}

	address := func(srv *httptest.Server) string { return strings.TrimPrefix(srv.URL, "https://") }

	// A reply shows that the cluster exists, also when the API refuses the request.
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		srv := api(status)
		require.NoError(t, probeSavedKubeconfig(save(srv), address(srv)), "status %d", status)
	}

	// The API answers, but furyctl.yaml is for a new cluster with the same name.
	require.ErrorIs(t, probeSavedKubeconfig(save(api(http.StatusOK)), "api.new:6443"), errOtherCluster)

	// The cluster was deleted.
	deleted := api(http.StatusOK)
	file := save(deleted)
	deleted.Close()
	require.ErrorContains(t, probeSavedKubeconfig(file, address(deleted)), "does not answer")

	// No earlier apply.
	require.ErrorIs(t, probeSavedKubeconfig(filepath.Join(t.TempDir(), "admin.conf"), "api:6443"), os.ErrNotExist)

	// A file that is not a kubeconfig.
	empty := filepath.Join(t.TempDir(), "admin.conf")
	require.NoError(t, os.WriteFile(empty, []byte("clusters: []\n"), 0o600))
	require.ErrorIs(t, probeSavedKubeconfig(empty, "api:6443"), errSavedKubeconfig)
}
