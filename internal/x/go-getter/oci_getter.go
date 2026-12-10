// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gogetterx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	gogetter "github.com/hashicorp/go-getter"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/cache"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/oras-project/oras-go/v3/registry/remote/retry"
	"github.com/sirupsen/logrus"
)

const (
	// OCIRegistry holds the SD artifacts under sd/. Its tags are immutable.
	OCIRegistry = "registry.sighup.io"

	// SourceLayerMediaType is the layer of a distribution, module or installer artifact: the git archive of the tag.
	SourceLayerMediaType = "application/vnd.sighup.source.v1.tar+gzip"

	// The default retry policy of oras-go can wait about 5 minutes. A broken mirror must fail fast.
	retryMax           = 3
	retryMinWait       = 200 * time.Millisecond
	retryMaxWait       = 2 * time.Second
	retryMaxRetryAfter = 5 * time.Second
)

var (
	ErrOCI = errors.New("oci")

	// OCICacheDir is the blob store that furyctl gives to OCIGetter, shared by all clusters.
	OCICacheDir string //nolint:gochecknoglobals // Set one time at start, as execx.LogDir.
)

// The artifact types that hold a source tree.
func sourceArtifactTypes() []string {
	return []string{
		"application/vnd.sighup.distribution.v1",
		"application/vnd.sighup.module.v1",
		"application/vnd.sighup.installer.v1",
	}
}

// anonymousOnError keeps anonymous access when the Docker credentials cannot be read, for example when the
// config names a credential helper that is not installed. The SD registry is public.
type anonymousOnError struct {
	credentials.Getter
}

func (s anonymousOnError) Get(ctx context.Context, serverAddress string) (credentials.Credential, error) {
	cred, err := s.Getter.Get(ctx, serverAddress)
	if err != nil {
		logrus.Warnf("Cannot read the Docker credentials of %s, furyctl continues without them: %v", serverAddress, err)

		return credentials.EmptyCredential, nil
	}

	return cred, nil
}

func retryPolicy() retry.Policy {
	return &retry.GenericPolicy{
		Retryable:     retry.DefaultPredicate,
		Backoff:       retry.DefaultBackoff,
		MinWait:       retryMinWait,
		MaxWait:       retryMaxWait,
		MaxRetryAfter: retryMaxRetryAfter,
		MaxRetry:      retryMax,
	}
}

// OCIGetter gets oci://<registry>/<repository>:<tag> or oci://<registry>/<repository>@<digest>.
// It accepts only the SD source artifacts, and extracts their single tar+gzip layer into the destination.
type OCIGetter struct {
	getter

	// CacheDir is a content-addressable blob store. A blob in the store is not downloaded again. Empty disables it.
	CacheDir string
	// PlainHTTP uses http instead of https. For tests.
	PlainHTTP bool
}

func (*OCIGetter) ClientMode(_ *url.URL) (gogetter.ClientMode, error) {
	return gogetter.ClientModeDir, nil
}

func (*OCIGetter) GetFile(_ string, u *url.URL) error {
	return fmt.Errorf("%w: %s: the download of a single file from an OCI artifact is not supported", ErrOCI, u)
}

func (g *OCIGetter) Get(dst string, u *url.URL) error {
	ctx := g.Context()
	ref := u.Host + u.Path

	parsed, err := properties.NewReference(ref)
	if err != nil {
		return fmt.Errorf("%w: invalid reference %q: %w", ErrOCI, ref, err)
	}

	if parsed.GetReference() == "" {
		return fmt.Errorf("%w: %s has no tag or digest", ErrOCI, ref)
	}

	// No registries.conf: its mirror entries fall back to the main registry without a warning.
	props := &properties.Registry{
		Reference: parsed,
		Transport: properties.Transport{PlainHTTP: g.PlainHTTP},
	}

	builder := remote.NewClientBuilder()
	builder.RetryPolicy = retryPolicy
	builder.UserAgent = "furyctl"

	// The Docker credentials, as the other OCI tools use them. Anonymous access when there are none.
	if store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{}); err == nil {
		builder.CredentialStore = anonymousOnError{store}
	} else {
		logrus.Debugf("oci: no Docker credentials: %v", err)
	}

	repo, err := builder.NewRepository(props)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrOCI, ref, err)
	}

	var (
		target oras.ReadOnlyTarget = repo
		store  *oci.Storage
	)

	if g.CacheDir != "" {
		if store, err = oci.NewStorage(g.CacheDir); err != nil {
			return fmt.Errorf("%w: cache %s: %w", ErrOCI, g.CacheDir, err)
		}

		target = cache.CacheReadOnlyTarget(repo, store)
	}

	desc, raw, err := oras.FetchBytes(ctx, target, props.Reference.GetReference(), oras.DefaultFetchBytesOptions)
	if err != nil {
		return fmt.Errorf("%w: cannot get the manifest of %s: %w", ErrOCI, ref, err)
	}

	layer, err := sourceLayer(ref, desc, raw)
	if err != nil {
		return err
	}

	logrus.Debugf("oci: %s is %s, layer %s", ref, desc.Digest, layer.Digest)

	err = g.extract(target, layer, dst)

	// A damaged blob in the store fails every run: remove it and download it again.
	if store != nil && errors.Is(err, content.ErrMismatchedDigest) {
		logrus.Warnf("The cached layer %s is damaged, furyctl downloads it again", layer.Digest)

		if delErr := store.Delete(ctx, layer); delErr == nil {
			err = g.extract(target, layer, dst)
		}
	}

	return err
}

// sourceLayer checks that the manifest is an SD source artifact, and gives its layer.
func sourceLayer(ref string, desc ocispec.Descriptor, raw []byte) (ocispec.Descriptor, error) {
	if desc.MediaType != ocispec.MediaTypeImageManifest {
		return ocispec.Descriptor{}, fmt.Errorf(
			"%w: %s has media type %s, so it is not a source artifact (distribution, module or installer)",
			ErrOCI, ref, desc.MediaType,
		)
	}

	var m ocispec.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("%w: cannot read the manifest of %s: %w", ErrOCI, ref, err)
	}

	if !slices.Contains(sourceArtifactTypes(), m.ArtifactType) {
		return ocispec.Descriptor{}, fmt.Errorf(
			"%w: %s has artifactType %q, expected one of %s",
			ErrOCI, ref, m.ArtifactType, strings.Join(sourceArtifactTypes(), ", "),
		)
	}

	if len(m.Layers) != 1 || m.Layers[0].MediaType != SourceLayerMediaType {
		types := make([]string, 0, len(m.Layers))
		for _, l := range m.Layers {
			types = append(types, l.MediaType)
		}

		return ocispec.Descriptor{}, fmt.Errorf(
			"%w: %s must have one %s layer, it has [%s]",
			ErrOCI, ref, SourceLayerMediaType, strings.Join(types, ", "),
		)
	}

	return m.Layers[0], nil
}

// extract writes the layer to a temporary file, checks its digest, and extracts it into dst.
// The digest check also covers a blob that comes from the store.
func (g *OCIGetter) extract(target oras.ReadOnlyTarget, layer ocispec.Descriptor, dst string) error {
	ctx := g.Context()

	rc, err := target.Fetch(ctx, layer)
	if err != nil {
		return fmt.Errorf("%w: cannot get layer %s: %w", ErrOCI, layer.Digest, err)
	}

	tmp, err := os.CreateTemp("", "furyctl-oci-")
	if err != nil {
		_ = rc.Close()

		return fmt.Errorf("%w: %w", ErrOCI, err)
	}

	defer os.Remove(tmp.Name())

	vr := content.NewVerifyReader(rc, layer)
	_, copyErr := Copy(ctx, tmp, vr)

	if copyErr == nil {
		copyErr = vr.Verify()
	}

	// Close writes the blob to the store, after the full read.
	closeErr := rc.Close()

	if err := tmp.Close(); err != nil && copyErr == nil {
		copyErr = err
	}

	if copyErr != nil {
		return fmt.Errorf("%w: cannot read layer %s: %w", ErrOCI, layer.Digest, copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("%w: cannot store layer %s: %w", ErrOCI, layer.Digest, closeErr)
	}

	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("%w: %w", ErrOCI, err)
	}

	if err := new(gogetter.TarGzipDecompressor).Decompress(dst, tmp.Name(), true, g.umask()); err != nil {
		return fmt.Errorf("%w: cannot extract layer %s: %w", ErrOCI, layer.Digest, err)
	}

	return nil
}
