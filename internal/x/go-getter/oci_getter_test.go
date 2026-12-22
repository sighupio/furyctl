// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package gogetterx

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gogetter "github.com/hashicorp/go-getter"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const distributionType = "application/vnd.sighup.distribution.v1"

// testRegistry serves manifests by tag and blobs by digest, and counts the blob requests.
type testRegistry struct {
	manifests map[string][]byte // "<repo>:<tag>" -> manifest.
	mediaType map[string]string // "<repo>:<tag>" -> manifest media type.
	blobs     map[digest.Digest][]byte
	blobGets  atomic.Int32
	status    int               // When set, every manifest request returns it.
	beforeGet func(body []byte) // When set, runs before each manifest or blob is sent.
}

func (r *testRegistry) send(w http.ResponseWriter, req *http.Request, body []byte) {
	if r.beforeGet != nil && req.Method == http.MethodGet {
		r.beforeGet(body)
	}

	_, _ = w.Write(body)
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/v2/")

	if repo, ref, ok := strings.Cut(path, "/manifests/"); ok {
		if r.status != 0 {
			w.WriteHeader(r.status)

			return
		}

		body, found := r.manifests[repo+":"+ref]
		if !found {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		w.Header().Set("Content-Type", r.mediaType[repo+":"+ref])
		w.Header().Set("Docker-Content-Digest", digest.FromBytes(body).String())
		r.send(w, req, body)

		return
	}

	if _, d, ok := strings.Cut(path, "/blobs/"); ok {
		r.blobGets.Add(1)

		body, found := r.blobs[digest.Digest(d)]
		if !found {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		r.send(w, req, body)

		return
	}

	w.WriteHeader(http.StatusOK) // The /v2/ ping.
}

func (r *testRegistry) add(repoTag, mediaType string, body []byte) {
	r.manifests[repoTag] = body
	r.mediaType[repoTag] = mediaType
}

// sourceTarGz is a git archive in small: a pax global header, a folder and two files.
func sourceTarGz(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	require.NoError(t, tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		Name:       "pax_global_header",
		PAXRecords: map[string]string{"comment": "c42a2b6c"},
		Format:     tar.FormatPAX,
	}))

	require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "templates/", Mode: 0o755}))

	for name, body := range map[string]string{"kfd.yaml": "version: v1.36.1\n", "templates/a.tpl": "a"} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

func manifest(t *testing.T, artifactType string, layers ...ocispec.Descriptor) []byte {
	t.Helper()

	m := ocispec.Manifest{
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       ocispec.DescriptorEmptyJSON,
		Layers:       layers,
	}
	m.SchemaVersion = 2

	b, err := json.Marshal(m)
	require.NoError(t, err)

	return b
}

func newTestRegistry(t *testing.T) (*testRegistry, string) {
	t.Helper()

	reg := &testRegistry{
		manifests: map[string][]byte{},
		mediaType: map[string]string{},
		blobs:     map[digest.Digest][]byte{},
	}

	layer := sourceTarGz(t)
	layerDesc := ocispec.Descriptor{
		MediaType: SourceLayerMediaType,
		Digest:    digest.FromBytes(layer),
		Size:      int64(len(layer)),
	}
	reg.blobs[layerDesc.Digest] = layer

	raw := []byte("raw")
	rawDesc := ocispec.Descriptor{
		MediaType: "application/vnd.sighup.sysext.v1.raw",
		Digest:    digest.FromBytes(raw),
		Size:      int64(len(raw)),
	}

	reg.add("sd/distribution:v1.36.1", ocispec.MediaTypeImageManifest, manifest(t, distributionType, layerDesc))
	reg.add("sd/sysext/etcd:v3.6.17", ocispec.MediaTypeImageManifest,
		manifest(t, "application/vnd.sighup.sysext.v1", rawDesc))
	reg.add("sd/bad-layer:v1", ocispec.MediaTypeImageManifest, manifest(t, distributionType, rawDesc))
	reg.add("sd/two-layers:v1", ocispec.MediaTypeImageManifest,
		manifest(t, distributionType, layerDesc, layerDesc))
	reg.add("sd/index:v1", ocispec.MediaTypeImageIndex,
		[]byte(`{"schemaVersion":2,"mediaType":"`+ocispec.MediaTypeImageIndex+`","manifests":[]}`))

	srv := httptest.NewServer(reg)
	t.Cleanup(srv.Close)

	return reg, strings.TrimPrefix(srv.URL, "http://")
}

func ociGet(t *testing.T, host, ref, cacheDir, dst string) error {
	t.Helper()

	g := &OCIGetter{CacheDir: cacheDir, PlainHTTP: true}
	g.SetClient(&gogetter.Client{Ctx: context.Background()})

	u, err := url.Parse("oci://" + host + "/" + ref)
	require.NoError(t, err)

	return g.Get(dst, u)
}

func TestOCIGetterExtractsSourceArtifact(t *testing.T) {
	t.Parallel()

	reg, host := newTestRegistry(t)
	cacheDir := t.TempDir()
	dst := filepath.Join(t.TempDir(), "data")

	// A file from an older download must not stay.
	require.NoError(t, os.MkdirAll(dst, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "stale"), nil, 0o600))

	require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", cacheDir, dst))

	kfd, err := os.ReadFile(filepath.Join(dst, "kfd.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "version: v1.36.1\n", string(kfd))
	assert.FileExists(t, filepath.Join(dst, "templates", "a.tpl"))
	assert.NoFileExists(t, filepath.Join(dst, "stale"))
	assert.NoFileExists(t, filepath.Join(dst, "pax_global_header"))
	assert.Equal(t, int32(1), reg.blobGets.Load())

	// The second pull reads the layer from the store.
	dst2 := filepath.Join(t.TempDir(), "data")
	require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", cacheDir, dst2))
	assert.FileExists(t, filepath.Join(dst2, "kfd.yaml"))
	assert.Equal(t, int32(1), reg.blobGets.Load(), "the second pull must not download the layer")
}

// cachedBlob gives the path of body in the blob store.
func cachedBlob(cacheDir string, body []byte) string {
	return filepath.Join(cacheDir, "blobs", "sha256", digest.FromBytes(body).Encoded())
}

func TestOCIGetterReplacesDamagedBlob(t *testing.T) {
	t.Parallel()

	damages := map[string]func(b []byte) []byte{
		"same size":  func(b []byte) []byte { return make([]byte, len(b)) },
		"truncated":  func(b []byte) []byte { return b[:len(b)/2] },
		"empty":      func(_ []byte) []byte { return nil },
		"extra data": func(b []byte) []byte { return append(bytes.Clone(b), 'x') },
	}

	for name, damage := range damages {
		for _, blob := range []string{"layer", "manifest"} {
			t.Run(blob+" "+name, func(t *testing.T) {
				t.Parallel()

				reg, host := newTestRegistry(t)
				cacheDir := t.TempDir()

				require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", cacheDir, filepath.Join(t.TempDir(), "data")))

				body := reg.manifests["sd/distribution:v1.36.1"]
				if blob == "layer" {
					for _, body = range reg.blobs { // The registry has only this layer.
					}
				}

				// The store writes read-only blobs.
				p := cachedBlob(cacheDir, body)
				require.NoError(t, os.Remove(p))
				require.NoError(t, os.WriteFile(p, damage(body), 0o600))

				dst := filepath.Join(t.TempDir(), "data")
				require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", cacheDir, dst))
				assert.FileExists(t, filepath.Join(dst, "kfd.yaml"))

				got, err := os.ReadFile(p)
				require.NoError(t, err)
				assert.Equal(t, body, got, "the store must have the good blob again")
			})
		}
	}
}

// A parallel furyctl with the same outdir can store a blob after this run finds that the store does not have it.
func TestOCIGetterParallelRunStoresBlobFirst(t *testing.T) {
	t.Parallel()

	reg, host := newTestRegistry(t)
	cacheDir := t.TempDir()
	stored := 0

	reg.beforeGet = func(body []byte) {
		p := cachedBlob(cacheDir, body)
		if os.MkdirAll(filepath.Dir(p), 0o755) == nil && os.WriteFile(p, body, 0o600) == nil {
			stored++
		}
	}

	dst := filepath.Join(t.TempDir(), "data")
	require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", cacheDir, dst))
	assert.FileExists(t, filepath.Join(dst, "kfd.yaml"))
	assert.Equal(t, 2, stored, "the manifest and the layer")
}

// The errors that read gives when a parallel furyctl repairs the same damaged blob.
func TestReadThroughStoreWithParallelRepair(t *testing.T) {
	t.Parallel()

	blob := []byte("blob")
	desc := ocispec.Descriptor{Digest: digest.FromBytes(blob), Size: int64(len(blob))}
	errOther := errors.New("other")

	tests := []struct {
		name      string
		inStore   bool // The damaged blob is still in the store when this run removes it.
		errs      []error
		wantReads int
		wantErr   error
	}{
		{"the other run removed the blob", false, []error{io.ErrUnexpectedEOF, nil}, 2, nil},
		{"the other run stored the blob first", true, []error{io.ErrUnexpectedEOF, errdef.ErrAlreadyExists, nil}, 3, nil},
		{"always damaged", false, []error{io.ErrUnexpectedEOF, io.ErrUnexpectedEOF, io.ErrUnexpectedEOF, nil}, 3, io.ErrUnexpectedEOF},
		{"another error", true, []error{errOther, nil}, 1, errOther},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, err := oci.NewStorage(t.TempDir())
			require.NoError(t, err)

			if tc.inStore {
				require.NoError(t, store.Push(context.Background(), desc, bytes.NewReader(blob)))
			}

			reads := 0
			err = readThroughStore(context.Background(), store,
				func() (ocispec.Descriptor, error) { return desc, nil },
				func() error {
					reads++

					return tc.errs[reads-1]
				})

			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.wantReads, reads)
		})
	}
}

func TestOCIGetterWithoutCache(t *testing.T) {
	t.Parallel()

	reg, host := newTestRegistry(t)

	for range 2 {
		require.NoError(t, ociGet(t, host, "sd/distribution:v1.36.1", "", filepath.Join(t.TempDir(), "data")))
	}

	assert.Equal(t, int32(2), reg.blobGets.Load())
}

func TestOCIGetterRefusesOtherArtifacts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		ref     string
		wantErr string
	}{
		{"sd/sysext/etcd:v3.6.17", `artifactType "application/vnd.sighup.sysext.v1"`},
		{"sd/bad-layer:v1", "[application/vnd.sighup.sysext.v1.raw]"},
		{"sd/two-layers:v1", "must have one " + SourceLayerMediaType + " layer"},
		{"sd/index:v1", "has media type " + ocispec.MediaTypeImageIndex},
		{"sd/distribution:v0.0.0", "cannot get the manifest"},
		{"sd/distribution", "has no tag or digest"},
	}

	for _, tc := range tests {
		t.Run(tc.ref, func(t *testing.T) {
			t.Parallel()

			reg, host := newTestRegistry(t)

			err := ociGet(t, host, tc.ref, t.TempDir(), filepath.Join(t.TempDir(), "data"))
			require.ErrorIs(t, err, ErrOCI)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Equal(t, int32(0), reg.blobGets.Load(), "a refused artifact must not download a layer")
		})
	}
}

func TestOCIGetterFailsFast(t *testing.T) {
	t.Parallel()

	reg, host := newTestRegistry(t)
	reg.status = http.StatusServiceUnavailable

	start := time.Now()
	err := ociGet(t, host, "sd/distribution:v1.36.1", "", filepath.Join(t.TempDir(), "data"))

	require.ErrorIs(t, err, ErrOCI)
	assert.Less(t, time.Since(start), 15*time.Second)
}

func TestOCIGetterGetFileIsRefused(t *testing.T) {
	t.Parallel()

	u, err := url.Parse("oci://registry.sighup.io/sd/sysext/etcd:v3.6.17")
	require.NoError(t, err)

	require.ErrorIs(t, new(OCIGetter).GetFile(t.TempDir(), u), ErrOCI)
}

// addSysext adds an image index with one manifest for each architecture. Each layer is the file itself.
func addSysext(t *testing.T, reg *testRegistry, repoTag string, files map[string][]byte) {
	t.Helper()

	repo, _, _ := strings.Cut(repoTag, ":")
	idx := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex}
	idx.SchemaVersion = 2

	for arch, body := range files {
		layer := ocispec.Descriptor{
			MediaType: "application/vnd.sighup.sysext.v1.raw",
			Digest:    digest.FromBytes(body),
			Size:      int64(len(body)),
			// The title has the file name that furyctl gives to the file, as in the push plugin.
			Annotations: map[string]string{ocispec.AnnotationTitle: "etcd-v3.6.16-" + arch + ".raw"},
		}
		reg.blobs[layer.Digest] = body

		m := manifest(t, "application/vnd.sighup.sysext.v1", layer)
		d := digest.FromBytes(m)
		reg.add(repo+":"+d.String(), ocispec.MediaTypeImageManifest, m)

		idx.Manifests = append(idx.Manifests, ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    d,
			Size:      int64(len(m)),
			Platform:  &ocispec.Platform{OS: "linux", Architecture: arch},
		})
	}

	b, err := json.Marshal(idx)
	require.NoError(t, err)
	reg.add(repoTag, ocispec.MediaTypeImageIndex, b)
}

type countingTracker struct{ total int64 }

func (c *countingTracker) TrackProgress(_ string, _, total int64, rc io.ReadCloser) io.ReadCloser {
	c.total = total

	return rc
}

func TestPullFile(t *testing.T) {
	t.Parallel()

	reg, host := newTestRegistry(t)
	arm, amd := []byte("arm64 raw"), []byte("amd64 raw")
	addSysext(t, reg, "sd/sysext/etcd:v3.6.16", map[string][]byte{"arm64": arm, "amd64": amd})

	ref := host + "/sd/sysext/etcd:v3.6.16"
	dst := filepath.Join(t.TempDir(), "extensions", "etcd-v3.6.16-arm64.raw")
	pin := digest.FromBytes(arm).Encoded()

	progress := &countingTracker{}
	require.NoError(t, PullFile(context.Background(), ref, "arm64", pin, dst, true, progress))
	assert.Equal(t, int64(len(arm)), progress.total, "the tracker gets the layer size")

	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, arm, got)
	assert.Equal(t, int32(1), reg.blobGets.Load())

	// A file with the pinned sha256 is not downloaded again.
	require.NoError(t, PullFile(context.Background(), ref, "arm64", pin, dst, true, nil))
	assert.Equal(t, int32(1), reg.blobGets.Load())

	// A file with another sha256 is replaced.
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0o644))
	require.NoError(t, PullFile(context.Background(), ref, "arm64", pin, dst, true, nil))
	got, err = os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, arm, got)

	// The pin of the other architecture is not in the arm64 manifest.
	err = PullFile(context.Background(), ref, "arm64", digest.FromBytes(amd).Encoded(),
		filepath.Join(t.TempDir(), "x.raw"), true, nil)
	require.ErrorIs(t, err, ErrOCI)
	assert.Contains(t, err.Error(), "has no layer with the sha256")

	// Without a pin, the title selects the layer, and the file is downloaded again.
	require.NoError(t, PullFile(context.Background(), ref, "arm64", "", dst, true, nil))
	assert.Equal(t, int32(3), reg.blobGets.Load())

	err = PullFile(context.Background(), ref, "arm64", "", filepath.Join(t.TempDir(), "x.raw"), true, nil)
	require.ErrorIs(t, err, ErrOCI)
	assert.Contains(t, err.Error(), "has no layer with the title x.raw")
}
