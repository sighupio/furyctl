// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package netx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sighupio/furyctl/internal/git"
	"github.com/sighupio/furyctl/internal/semver"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	gogetterx "github.com/sighupio/furyctl/internal/x/go-getter"
	iox "github.com/sighupio/furyctl/internal/x/io"
	osx "github.com/sighupio/furyctl/internal/x/os"
)

var (
	ErrCannotCacheDownload          = errors.New("cannot cache download")
	ErrCannotCheckLocalCache        = errors.New("cannot check local cache")
	ErrCannotGetKeyFromURL          = errors.New("cannot get key from url")
	ErrCannotCopyCacheToDestination = errors.New("cannot copy cache to destination")
	ErrCannotCopyDownloadToCache    = errors.New("cannot copy download to cache")
	ErrCannotClearCache             = errors.New("cannot clear cache")
	URLPrefixRegexp                 = regexp.MustCompile(`^[A-z0-9]+::`)

	// Captures the git ref of a download URL, as in "?ref=v1.2.3&depth=1".
	refRegexp = regexp.MustCompile(`[?&]ref=([^&]*)`)
	// Matches a full git commit SHA.
	commitSHARegexp = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

// immutableRef reports whether the ref of src always resolves to the same commit.
// A version tag and a commit SHA do. A branch does not.
//
// The cache key is the URL, which cannot tell two commits of one branch apart. A
// cached branch therefore stays stale for ever: a push to that branch is invisible
// to every later run. Only an immutable ref is safe to serve from the cache.
func immutableRef(src string) bool {
	if rest, ok := strings.CutPrefix(src, "oci://"); ok {
		return immutableOCIRef(rest)
	}

	match := refRegexp.FindStringSubmatch(src)
	if match == nil || match[1] == "" {
		// No ref means the default branch, which moves.
		return false
	}

	ref := match[1]

	if _, err := semver.NewVersion(ref); err == nil {
		return true
	}

	return commitSHARegexp.MatchString(ref)
}

// immutableOCIRef applies the git rule to <registry>/<repository>:<tag> and <registry>/<repository>@<digest>.
// A digest is immutable. A semver tag is immutable only on the SD registry, where Harbor tag immutability
// guarantees it: a mirror can push a tag again.
func immutableOCIRef(ref string) bool {
	if strings.Contains(ref, "@") {
		return true
	}

	repo, ok := strings.CutPrefix(ref, gogetterx.OCIRegistry+"/")
	if !ok {
		return false
	}

	_, tag, ok := strings.Cut(repo, ":")
	if !ok {
		return false
	}

	_, err := semver.NewVersion(tag)

	return err == nil
}

type Client interface {
	Download(src, dst string) error
	Clear() error
	ClearItem(src string) error
}

// TopDotSkipper gives a Client that copies a local directory without the dot files and folders at its
// top, for example .git.
type TopDotSkipper interface {
	WithoutTopDotFiles() Client
}

func WithLocalCache(c Client, dir string) Client {
	return &LocalCacheClientDecorator{
		client: c,
		dir:    dir,
	}
}

type LocalCacheClientDecorator struct {
	client Client
	dir    string
}

// WithoutTopDotFiles keeps the cache and gives the option to the client, when the client has it.
func (d *LocalCacheClientDecorator) WithoutTopDotFiles() Client {
	if c, ok := d.client.(TopDotSkipper); ok {
		return &LocalCacheClientDecorator{client: c.WithoutTopDotFiles(), dir: d.dir}
	}

	return d
}

func (d *LocalCacheClientDecorator) Clear() error {
	if err := os.RemoveAll(d.dir); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotClearCache, err)
	}

	return nil
}

func (d *LocalCacheClientDecorator) ClearItem(src string) error {
	key := d.getKeyFromURL(src)

	if err := os.RemoveAll(key); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotClearCache, err)
	}

	return nil
}

func (d *LocalCacheClientDecorator) Download(src, dst string) error {
	csrc := URLPrefixRegexp.ReplaceAllString(src, "")

	hlc, err := d.hasLocalCache(csrc)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCacheDownload, err)
	}

	// A branch moves, so its cached copy can be behind the remote. Drop the entry and
	// the stale destination, then download again.
	if hlc && !immutableRef(csrc) {
		if err := d.ClearItem(csrc); err != nil {
			return fmt.Errorf("%w: %w", ErrCannotCacheDownload, err)
		}

		if err := os.RemoveAll(dst); err != nil {
			return fmt.Errorf("%w: %w", ErrCannotCacheDownload, err)
		}

		hlc = false
	}

	if hlc {
		if _, err := os.Stat(dst); err != nil {
			// A signal stops the copy, so that furyctl can remove the destination.
			return execx.Track(func(ctx context.Context) error { //nolint:wrapcheck // The function wraps it.
				return d.copyCacheToDestination(ctx, csrc, dst)
			})
		}

		return nil
	}

	if err := d.client.Download(src, dst); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCacheDownload, err)
	}

	// The copy reads dst. A signal stops it before furyctl removes dst.
	if err := execx.Track(func(ctx context.Context) error {
		return d.copyDownloadToLocalCache(ctx, csrc, dst)
	}); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCacheDownload, err)
	}

	return nil
}

func (d *LocalCacheClientDecorator) hasLocalCache(src string) (bool, error) {
	key := d.getKeyFromURL(src)

	if _, err := os.Stat(key); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("%w: %w", ErrCannotCheckLocalCache, err)
	}

	return true, nil
}

func (d *LocalCacheClientDecorator) getKeyFromURL(url string) string {
	cleanURL := git.CleanupRepoURL(url)

	urlSum := sha256.Sum256([]byte(cleanURL))

	return filepath.Join(d.dir, hex.EncodeToString(urlSum[:]))
}

func (d *LocalCacheClientDecorator) copyCacheToDestination(ctx context.Context, cacheFolder, destFolder string) error {
	key := d.getKeyFromURL(cacheFolder)

	if _, err := os.Stat(destFolder); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %w", ErrCannotCopyCacheToDestination, err)
		}

		if err := os.MkdirAll(destFolder, iox.FullPermAccess); err != nil {
			return fmt.Errorf("%w: %w", ErrCannotCopyCacheToDestination, err)
		}
	}

	if err := iox.CopyRecursiveContext(ctx, os.DirFS(key), destFolder); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCopyCacheToDestination, err)
	}

	return nil
}

// copyDownloadToLocalCache copies the download to a partial folder. Then it renames the folder to the
// cache key. Only a complete copy gets the name of the cache entry, so an interrupted copy leaves no entry.
func (d *LocalCacheClientDecorator) copyDownloadToLocalCache(
	ctx context.Context,
	downloadFolder, cacheFolder string,
) error {
	key := d.getKeyFromURL(downloadFolder)

	if err := os.MkdirAll(d.dir, iox.FullPermAccess); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCopyDownloadToCache, err)
	}

	removeStalePartials(d.dir)

	partial, err := os.MkdirTemp(d.dir, "partial-")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCopyDownloadToCache, err)
	}

	defer os.RemoveAll(partial)

	// A second signal or a kill skips the defer.
	osx.RegisterTempDir(partial)

	if err := iox.CopyRecursiveContext(ctx, os.DirFS(cacheFolder), partial); err != nil {
		return fmt.Errorf("%w: %w", ErrCannotCopyDownloadToCache, err)
	}

	if err := os.Rename(partial, key); err != nil {
		// A parallel run can create the entry first. Its copy is also complete.
		if _, serr := os.Stat(key); serr == nil {
			return nil
		}

		return fmt.Errorf("%w: %w", ErrCannotCopyDownloadToCache, err)
	}

	return nil
}

// A copy to the cache takes seconds. An older partial folder is from a killed run.
const stalePartialAge = time.Hour

// removeStalePartials removes the partial folders that a killed run left in dir. A parallel run can
// use a new partial folder, so the function removes only the old ones.
func removeStalePartials(dir string) {
	partials, err := filepath.Glob(filepath.Join(dir, "partial-*"))
	if err != nil {
		return
	}

	for _, p := range partials {
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > stalePartialAge {
			_ = os.RemoveAll(p) // A folder that stays only uses disk space.
		}
	}
}
