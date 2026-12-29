// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpnpki

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	iox "github.com/sighupio/furyctl/internal/x/io"
)

// AWSCLI is the part of furyctl's AWS CLI runner (internal/tool/awscli) that S3Store uses.
type AWSCLI interface {
	S3Api(sensitive bool, params ...string) (string, error)
	// S3ApiProbe runs a command whose failure can be an expected answer, without saving its output.
	S3ApiProbe(params ...string) (string, error)
}

// createAttempts is how many times Create sends a conditional write that S3 refuses with 409
// ConditionalRequestConflict, which AWS documents as a conflict with another write to retry.
const createAttempts = 3

// s3Object and s3List are the part of the list-objects-v2 output that S3Store reads.
type s3Object struct {
	Key string `json:"Key"` //nolint:tagliatelle // the AWS CLI's field name.
}

type s3List struct {
	Contents []s3Object `json:"Contents"` //nolint:tagliatelle // the AWS CLI's field name.
}

// S3Store is a [Store] over the furyagent S3 bucket, driven by the AWS CLI, so
// that credentials work as for the rest of furyctl (profiles, SSO, env vars).
//
// Object contents only ever go through temporary files with mode 0600 in a
// private directory, removed at the end of each call, so they never appear on a
// command line, on stdout or in the logs. That is why the commands are not run
// as sensitive, since their output holds only metadata and AWS errors such as
// expired credentials stay readable.
type S3Store struct {
	aws    AWSCLI
	bucket string
	region string
}

// NewS3Store returns a [Store] over bucket. An empty region uses the AWS CLI default.
func NewS3Store(aws AWSCLI, bucket, region string) *S3Store {
	return &S3Store{aws: aws, bucket: bucket, region: region}
}

// Get implements [Store].
func (s *S3Store) Get(ctx context.Context, key string) ([]byte, error) {
	ok, err := s.Exists(ctx, key)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, fmt.Errorf("%w: s3://%s/%s", ErrNotFound, s.bucket, key)
	}

	var data []byte

	err = withTempDir(func(dir string) error {
		path := filepath.Join(dir, "object")

		if _, err := s.s3api(false, "get-object", "--bucket", s.bucket, "--key", key, path); err != nil {
			return fmt.Errorf("error while downloading s3://%s/%s: %w", s.bucket, key, err)
		}

		read, rerr := os.ReadFile(path)
		if rerr != nil {
			return fmt.Errorf("error while reading s3://%s/%s: %w", s.bucket, key, rerr)
		}

		data = read

		return nil
	})
	if err != nil {
		return nil, err
	}

	return data, nil
}

// Put implements [Store].
func (s *S3Store) Put(_ context.Context, key string, data []byte) error {
	return s.withBody(key, data, func(path string) error {
		if _, err := s.s3api(false, "put-object", "--bucket", s.bucket, "--key", key, "--body", path); err != nil {
			return fmt.Errorf("error while uploading s3://%s/%s: %w", s.bucket, key, err)
		}

		return nil
	})
}

// Create implements [Store] with a conditional write, put-object --if-none-match '*', which S3 refuses
// with 412 PreconditionFailed when the object exists. It needs AWS CLI 2.17.34 or later, and an older one
// fails with an error instead of writing without the condition.
func (s *S3Store) Create(_ context.Context, key string, data []byte) error {
	return s.withBody(key, data, func(path string) error {
		var err error

		for range createAttempts {
			_, err = s.s3api(true, "put-object", "--bucket", s.bucket, "--key", key, "--body", path,
				"--if-none-match", "*")

			switch {
			case err == nil:
				return nil

			case strings.Contains(err.Error(), "(PreconditionFailed)"):
				return fmt.Errorf("%w: s3://%s/%s", ErrExists, s.bucket, key)

			case !strings.Contains(err.Error(), "(ConditionalRequestConflict)"):
				return fmt.Errorf("error while creating s3://%s/%s: %w", s.bucket, key, err)
			}
		}

		return fmt.Errorf("error while creating s3://%s/%s: %w", s.bucket, key, err)
	})
}

// Exists implements [Store].
func (s *S3Store) Exists(ctx context.Context, key string) (bool, error) {
	keys, err := s.List(ctx, key)
	if err != nil {
		return false, err
	}

	return slices.Contains(keys, key), nil
}

// List implements [Store]. The AWS CLI follows the pagination by itself.
func (s *S3Store) List(_ context.Context, prefix string) ([]string, error) {
	out, err := s.s3api(false, "list-objects-v2", "--bucket", s.bucket, "--prefix", prefix, "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("error while listing s3://%s/%s: %w", s.bucket, prefix, err)
	}

	keys := []string{}

	if strings.TrimSpace(out) == "" {
		return keys, nil
	}

	var res s3List

	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return nil, fmt.Errorf("error while reading the list of s3://%s/%s: %w", s.bucket, prefix, err)
	}

	for _, o := range res.Contents {
		keys = append(keys, o.Key)
	}

	slices.Sort(keys)

	return keys, nil
}

// Move implements [Store]: a server-side copy, then the delete of the source.
func (s *S3Store) Move(ctx context.Context, from, to string) error {
	ok, err := s.Exists(ctx, from)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: s3://%s/%s", ErrNotFound, s.bucket, from)
	}

	if _, err := s.s3api(false, "copy-object", "--bucket", s.bucket, "--copy-source", s.bucket+"/"+from,
		"--key", to); err != nil {
		return fmt.Errorf("error while copying s3://%s/%s to %s: %w", s.bucket, from, to, err)
	}

	if _, err := s.s3api(false, "delete-object", "--bucket", s.bucket, "--key", from); err != nil {
		return fmt.Errorf("error while deleting s3://%s/%s: %w", s.bucket, from, err)
	}

	return nil
}

// s3api runs an s3api command in the region of the bucket. A probe is a command whose failure can be
// an expected answer, which saves no output file.
//
//nolint:revive // probe only picks the method of the runner, the rest is the same.
func (s *S3Store) s3api(probe bool, params ...string) (string, error) {
	if s.region != "" {
		params = append(params, "--region", s.region)
	}

	var (
		out string
		err error
	)

	if probe {
		out, err = s.aws.S3ApiProbe(params...)
	} else {
		out, err = s.aws.S3Api(false, params...)
	}

	if err != nil {
		return "", fmt.Errorf("aws s3api %s: %w", params[0], err)
	}

	return out, nil
}

// withBody writes data to a private temporary file and runs fn with its path.
func (s *S3Store) withBody(key string, data []byte, fn func(path string) error) error {
	return withTempDir(func(dir string) error {
		path := filepath.Join(dir, "object")

		if err := os.WriteFile(path, data, iox.FullRWPermAccess); err != nil {
			return fmt.Errorf("error while preparing s3://%s/%s: %w", s.bucket, key, err)
		}

		return fn(path)
	})
}

// withTempDir runs fn with a new private directory, removed afterwards.
func withTempDir(fn func(dir string) error) error {
	dir, err := os.MkdirTemp("", "furyctl-vpnpki-")
	if err != nil {
		return fmt.Errorf("error while creating a temporary directory: %w", err)
	}

	defer os.RemoveAll(dir)

	return fn(dir)
}
