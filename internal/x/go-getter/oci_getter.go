// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gogetterx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gogetter "github.com/hashicorp/go-getter"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/cache"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/oras-project/oras-go/v3/registry/remote/retry"
	"github.com/sirupsen/logrus"

	iox "github.com/sighupio/furyctl/internal/x/io"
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

	// The reads of one blob: the first, one after a repair, and one after a parallel furyctl stored the blob.
	storeReads = 3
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

// repositoryFor parses ref and gives a client for its repository, with the Docker credentials, the retries and the
// user agent, and the tag or digest to fetch. It sends no request to the registry.
func repositoryFor(ref string, plainHTTP bool) (*remote.Repository, string, error) {
	parsed, err := properties.NewReference(ref)
	if err != nil {
		return nil, "", fmt.Errorf("%w: invalid reference %q: %w", ErrOCI, ref, err)
	}

	if parsed.GetReference() == "" {
		return nil, "", fmt.Errorf("%w: %s has no tag or digest", ErrOCI, ref)
	}

	// No registries.conf: its mirror entries fall back to the main registry without a warning.
	props := &properties.Registry{
		Reference: parsed,
		Transport: properties.Transport{PlainHTTP: plainHTTP},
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
		return nil, "", fmt.Errorf("%w: %s: %w", ErrOCI, ref, err)
	}

	return repo, parsed.GetReference(), nil
}

func (g *OCIGetter) Get(dst string, u *url.URL) error {
	ctx := g.Context()
	ref := u.Host + u.Path

	repo, tag, err := repositoryFor(ref, g.PlainHTTP)
	if err != nil {
		return err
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

	var (
		desc ocispec.Descriptor
		raw  []byte
	)

	if err := readThroughStore(ctx, store,
		func() (ocispec.Descriptor, error) { return repo.Resolve(ctx, tag) },
		func() error {
			var err error

			desc, raw, err = oras.FetchBytes(ctx, target, tag, oras.DefaultFetchBytesOptions)

			return err //nolint:wrapcheck // Wrapped below.
		},
	); err != nil {
		return fmt.Errorf("%w: cannot get the manifest of %s: %w", ErrOCI, ref, err)
	}

	layer, err := sourceLayer(ref, desc, raw)
	if err != nil {
		return err
	}

	logrus.Debugf("oci: %s is %s, layer %s", ref, desc.Digest, layer.Digest)

	return readThroughStore(ctx, store,
		func() (ocispec.Descriptor, error) { return layer, nil },
		func() error { return g.extract(target, layer, dst) },
	)
}

// readThroughStore runs read again when the store can be the cause of its error:
//   - A parallel furyctl stored the blob after read did not find it. The next read gets it from the store.
//   - The blob in the store is damaged, which fails every run. It is removed, and the next read downloads it.
//
// The two can occur one after the other, when a parallel furyctl repairs the same blob.
// The function blob gives the descriptor of the blob, and runs only when the blob is damaged.
func readThroughStore(
	ctx context.Context,
	store *oci.Storage,
	blob func() (ocispec.Descriptor, error),
	read func() error,
) error {
	if store == nil {
		return read()
	}

	var err error

	for range storeReads {
		err = read()

		switch {
		case errors.Is(err, errdef.ErrAlreadyExists):

		case errors.Is(err, content.ErrMismatchedDigest),
			errors.Is(err, content.ErrTrailingData),
			errors.Is(err, io.ErrUnexpectedEOF):
			desc, blobErr := blob()
			if blobErr != nil {
				return err
			}

			// ErrNotFound: a parallel furyctl removed the blob first, or the download was damaged.
			if delErr := store.Delete(ctx, desc); delErr != nil && !errors.Is(delErr, errdef.ErrNotFound) {
				return err
			}

			logrus.Warnf("The blob %s is damaged, furyctl removed it from the cache", desc.Digest)

		default:
			return err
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

// PullFile writes to dst the layer of ref, for linux/<arch>, whose sha256 is the pin of immutable.yaml. It is for the
// sysext and Flatcar artifacts, whose layers are the files themselves. A dst with the same sha256 is not downloaded
// again. The file goes to a temporary name first, so a stopped download never leaves a partial dst.
// With an empty sha256, it selects the layer whose title is the file name of dst, and always downloads it.
func PullFile(
	ctx context.Context,
	ref, arch, sha256Hex, dst string,
	plainHTTP bool,
	progress gogetter.ProgressTracker,
) error {
	if sha256Hex != "" {
		if same, err := hasSHA256(dst, sha256Hex); err != nil || same {
			return err
		}
	}

	platform := "linux/" + arch

	repo, tag, err := repositoryFor(ref, plainHTTP)
	if err != nil {
		return err
	}

	opts := oras.DefaultFetchBytesOptions
	opts.TargetPlatform = &ocispec.Platform{OS: "linux", Architecture: arch}

	_, raw, err := oras.FetchBytes(ctx, repo, tag, opts)
	if err != nil {
		return fmt.Errorf("%w: cannot get the %s manifest of %s: %w", ErrOCI, platform, ref, err)
	}

	var m ocispec.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%w: cannot read the manifest of %s: %w", ErrOCI, ref, err)
	}

	want := digest.NewDigestFromEncoded(digest.SHA256, strings.ToLower(sha256Hex))
	match := func(l ocispec.Descriptor) bool { return l.Digest == want }
	what := "the sha256 " + sha256Hex + " of immutable.yaml"

	if sha256Hex == "" {
		title := filepath.Base(dst)
		match = func(l ocispec.Descriptor) bool { return l.Annotations[ocispec.AnnotationTitle] == title }
		what = "the title " + title
	}

	i := slices.IndexFunc(m.Layers, match)
	if i < 0 {
		return fmt.Errorf("%w: %s for %s has no layer with %s", ErrOCI, ref, platform, what)
	}

	return writeLayer(ctx, repo, m.Layers[i], dst, progress)
}

// writeLayer writes the verified layer to dst through a temporary file in the same folder.
func writeLayer(
	ctx context.Context,
	target oras.ReadOnlyTarget,
	layer ocispec.Descriptor,
	dst string,
	progress gogetter.ProgressTracker,
) error {
	if err := os.MkdirAll(filepath.Dir(dst), iox.FullPermAccess); err != nil {
		return fmt.Errorf("%w: %w", ErrOCI, err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOCI, err)
	}

	defer os.Remove(tmp.Name())

	rc, err := target.Fetch(ctx, layer)
	if err != nil {
		_ = tmp.Close()

		return fmt.Errorf("%w: cannot get layer %s: %w", ErrOCI, layer.Digest, err)
	}

	if progress != nil {
		rc = progress.TrackProgress(dst, 0, layer.Size, rc)
	}

	vr := content.NewVerifyReader(rc, layer)
	_, err = Copy(ctx, tmp, vr)

	if err == nil {
		err = vr.Verify()
	}

	_ = rc.Close()

	if cerr := tmp.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = os.Chmod(tmp.Name(), iox.RWPermAccess)
	}

	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}

	if err != nil {
		return fmt.Errorf("%w: cannot write layer %s to %s: %w", ErrOCI, layer.Digest, dst, err)
	}

	return nil
}

// hasSHA256 tells whether the file exists and has the sha256.
func hasSHA256(path, sha256Hex string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrOCI, err)
	}

	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, fmt.Errorf("%w: %w", ErrOCI, err)
	}

	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), sha256Hex), nil
}
