// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/tool/awscli"
	"github.com/sighupio/furyctl/internal/vpnpki"
	execx "github.com/sighupio/furyctl/internal/x/exec"
)

var errFakeAWS = errors.New("fake aws failure")

// fakeS3 is an in-memory bucket behind a fake AWS CLI. It checks the command
// lines the store builds and records the temporary files it sees.
type fakeS3 struct {
	t       *testing.T
	mu      sync.Mutex
	bucket  string
	objects map[string][]byte
	calls   [][]string
	temps   []string
	failOn  string
	// Each next conditional write gets one of createErrs, in order, before S3 answers.
	createErrs []string
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()

	return &fakeS3{t: t, bucket: "furyagent-bucket", objects: map[string][]byte{}}
}

func flag(params []string, name string) string {
	i := slices.Index(params, name)
	if i < 0 || i+1 >= len(params) {
		return ""
	}

	return params[i+1]
}

func (f *fakeS3) S3Api(sensitive bool, params ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, params)

	assert.False(f.t, sensitive, "the output holds no secret, AWS errors must stay readable")
	assert.Equal(f.t, "eu-west-1", flag(params, "--region"))
	assert.Equal(f.t, f.bucket, flag(params, "--bucket"))

	if params[0] == f.failOn {
		return "", errFakeAWS
	}

	key := flag(params, "--key")

	switch params[0] {
	case "list-objects-v2":
		return f.list(flag(params, "--prefix"))

	case "get-object":
		// The output file is the positional argument right after --key <key>.
		out := params[slices.Index(params, "--key")+2]
		f.temps = append(f.temps, filepath.Dir(out))

		data, ok := f.objects[key]
		if !ok {
			return "", errFakeAWS
		}

		if err := os.WriteFile(out, data, 0o600); err != nil {
			return "", fmt.Errorf("fake get-object: %w", err)
		}

		return `{"ContentLength": 1}`, nil

	case "put-object":
		if flag(params, "--if-none-match") != "" {
			assert.Equal(f.t, "*", flag(params, "--if-none-match"))

			if len(f.createErrs) > 0 {
				e := f.createErrs[0]
				f.createErrs = f.createErrs[1:]

				return "", fmt.Errorf("%w: An error occurred (%s) when calling the PutObject operation", errFakeAWS, e)
			}

			if _, ok := f.objects[key]; ok {
				return "", fmt.Errorf("%w: An error occurred (PreconditionFailed) when calling the PutObject "+
					"operation: At least one of the pre-conditions you specified did not hold", errFakeAWS)
			}
		}

		body := flag(params, "--body")
		f.temps = append(f.temps, filepath.Dir(body))

		info, err := os.Stat(body)
		require.NoError(f.t, err)
		assert.Equal(f.t, os.FileMode(0o600), info.Mode().Perm(), "the body is private")

		data, err := os.ReadFile(body)
		require.NoError(f.t, err)

		f.objects[key] = data

		return `{"ETag": "x"}`, nil

	case "copy-object":
		src := strings.TrimPrefix(flag(params, "--copy-source"), f.bucket+"/")
		f.objects[key] = f.objects[src]

		return "{}", nil

	case "delete-object":
		delete(f.objects, key)

		return "", nil
	}

	return "", fmt.Errorf("%w: unexpected command %v", errFakeAWS, params)
}

func (f *fakeS3) S3ApiProbe(params ...string) (string, error) {
	return f.S3Api(false, params...)
}

func (f *fakeS3) list(prefix string) (string, error) {
	type object struct {
		Key string `json:"Key"` //nolint:tagliatelle // the AWS CLI's field name.
	}

	// Like the real CLI, there are no Contents at all when nothing matches.
	res := map[string]any{"Prefix": prefix, "RequestCharged": nil}
	objs := []object{}

	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			objs = append(objs, object{Key: k})
		}
	}

	if len(objs) > 0 {
		res["Contents"] = objs
	}

	out, err := json.Marshal(res)

	return string(out), err
}

func TestS3StoreRoundTrip(t *testing.T) {
	t.Parallel()

	f := newFakeS3(t)
	s := vpnpki.NewS3Store(f, f.bucket, "eu-west-1")
	ctx := t.Context()
	secret := []byte("-----BEGIN RSA PRIVATE KEY-----\nsecret\n-----END RSA PRIVATE KEY-----\n")

	_, err := s.Get(ctx, "pki/vpn/ca.key")
	require.ErrorIs(t, err, vpnpki.ErrNotFound)

	require.NoError(t, s.Put(ctx, "pki/vpn/ca.key", secret))
	require.NoError(t, s.Put(ctx, "pki/vpn-client/alice.crt", []byte("alice")))
	require.NoError(t, s.Put(ctx, "pki/vpn-client/alice.key", []byte("alice key")))

	got, err := s.Get(ctx, "pki/vpn/ca.key")
	require.NoError(t, err)
	assert.Equal(t, secret, got)

	// Exists matches the whole key, not a prefix of it.
	ok, err := s.Exists(ctx, "pki/vpn/ca")
	require.NoError(t, err)
	assert.False(t, ok)

	keys, err := s.List(ctx, "pki/vpn-client/")
	require.NoError(t, err)
	assert.Equal(t, []string{"pki/vpn-client/alice.crt", "pki/vpn-client/alice.key"}, keys)

	require.NoError(t, s.Move(ctx, "pki/vpn-client/alice.crt", "pki/vpn-client/revoked/alice.crt"))
	assert.Equal(t, []byte("alice"), f.objects["pki/vpn-client/revoked/alice.crt"])
	assert.NotContains(t, f.objects, "pki/vpn-client/alice.crt")

	require.ErrorIs(t, s.Move(ctx, "pki/vpn-client/nobody.crt", "x"), vpnpki.ErrNotFound)

	// No content on any command line, and every temporary directory is gone.
	for _, c := range f.calls {
		assert.NotContains(t, strings.Join(c, " "), "secret")
	}

	require.NotEmpty(t, f.temps)

	for _, d := range f.temps {
		_, err := os.Stat(d)
		require.ErrorIs(t, err, os.ErrNotExist, d)
	}
}

func TestS3StoreErrors(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	for _, cmd := range []string{"list-objects-v2", "get-object", "put-object", "copy-object", "delete-object"} {
		f := newFakeS3(t)
		f.objects["a"] = []byte("x")
		f.failOn = cmd
		s := vpnpki.NewS3Store(f, f.bucket, "eu-west-1")

		var err error

		switch cmd {
		case "list-objects-v2", "get-object":
			_, err = s.Get(ctx, "a")
		case "put-object":
			err = s.Put(ctx, "a", []byte("y"))
		default:
			err = s.Move(ctx, "a", "b")
		}

		require.ErrorIs(t, err, errFakeAWS, cmd)
		require.NotErrorIs(t, err, vpnpki.ErrNotFound, cmd)
	}
}

func TestS3StoreCreate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conditional := func(f *fakeS3) int {
		n := 0

		for _, c := range f.calls {
			if c[0] == "put-object" && flag(c, "--if-none-match") == "*" {
				n++
			}
		}

		return n
	}

	f := newFakeS3(t)
	s := vpnpki.NewS3Store(f, f.bucket, "eu-west-1")

	// 412 means that the object exists, and it is left as it is.
	require.NoError(t, s.Create(ctx, "pki/vpn/ca.key", []byte("first")))
	require.ErrorIs(t, s.Create(ctx, "pki/vpn/ca.key", []byte("second")), vpnpki.ErrExists)
	assert.Equal(t, []byte("first"), f.objects["pki/vpn/ca.key"])

	// 409 is retried a few times.
	f = newFakeS3(t)
	f.createErrs = []string{"ConditionalRequestConflict", "ConditionalRequestConflict"}
	s = vpnpki.NewS3Store(f, f.bucket, "eu-west-1")
	require.NoError(t, s.Create(ctx, "pki/vpn/ca.key", []byte("x")))
	assert.Equal(t, 3, conditional(f))

	f = newFakeS3(t)
	f.createErrs = []string{"ConditionalRequestConflict", "ConditionalRequestConflict", "ConditionalRequestConflict"}
	s = vpnpki.NewS3Store(f, f.bucket, "eu-west-1")
	err := s.Create(ctx, "pki/vpn/ca.key", []byte("x"))
	require.ErrorIs(t, err, errFakeAWS)
	require.NotErrorIs(t, err, vpnpki.ErrExists)
	assert.Equal(t, 3, conditional(f))
	assert.NotContains(t, f.objects, "pki/vpn/ca.key")

	// 403 and any other error stop at once, and are not taken for an existing object.
	f = newFakeS3(t)
	f.createErrs = []string{"AccessDenied"}
	s = vpnpki.NewS3Store(f, f.bucket, "eu-west-1")
	err = s.Create(ctx, "pki/vpn/ca.key", []byte("x"))
	require.ErrorIs(t, err, errFakeAWS)
	require.NotErrorIs(t, err, vpnpki.ErrExists)
	assert.Equal(t, 1, conditional(f))
	assert.NotContains(t, f.objects, "pki/vpn/ca.key")
}

func TestS3StoreWithManager(t *testing.T) {
	t.Parallel()

	f := newFakeS3(t)
	m := vpnpki.Manager{Store: vpnpki.NewS3Store(f, f.bucket, "eu-west-1")}

	_, err := m.EnsureServerPKI(t.Context())
	require.NoError(t, err)

	_, err = m.ClientMaterial(t.Context(), "alice")
	require.NoError(t, err)

	require.NoError(t, m.RevokeClient(t.Context(), "alice"))

	clients, err := m.ListClients(t.Context())
	require.NoError(t, err)
	require.Len(t, clients, 1)
	assert.True(t, clients[0].Revoked)

	// The path of furyctl apply sends no conditional write, so it keeps working with AWS CLI 2.8.12, and
	// checks the CA with its two keys instead of listing the whole PKI.
	for _, c := range f.calls {
		assert.NotContains(t, c, "--if-none-match")
		assert.NotEqual(t, "pki/vpn", flag(c, "--prefix"))
	}
}

// fakeAWSScript is an "aws" executable that serves s3api from a directory.
const fakeAWSScript = `#!/usr/bin/env bash
set -euo pipefail
root="$FAKE_S3_ROOT"
echo "$*" >> "$root/../calls"
shift # s3api
cmd="$1"; shift
bucket= key= prefix= body= out= nonematch=
while [ $# -gt 0 ]; do
  case "$1" in
    --bucket) bucket="$2"; shift 2;;
    --key) key="$2"; shift 2;;
    --prefix) prefix="$2"; shift 2;;
    --body) body="$2"; shift 2;;
    --if-none-match) nonematch="$2"; shift 2;;
    --region|--output) shift 2;;
    *) out="$1"; shift;;
  esac
done
case "$cmd" in
  list-objects-v2)
    if [ "$bucket" = denied ]; then echo "An error occurred (AccessDenied) when calling the ListObjectsV2 operation: Access Denied" >&2; exit 254; fi
    sep='{"Contents": ['
    found=
    while IFS= read -r f; do
      k="${f#"$root"/}"
      case "$k" in "$prefix"*) printf '%s{"Key": "%s"}' "$sep" "$k"; sep=', '; found=1;; esac
    done < <(find "$root" -type f | sort)
    if [ -n "$found" ]; then echo ']}'; else echo '{"RequestCharged": null}'; fi;;
  get-object) cp "$root/$key" "$out"; echo '{"ContentLength": 1}';;
  put-object)
    if [ "$bucket" = denied ]; then echo "An error occurred (AccessDenied) when calling the PutObject operation: Access Denied" >&2; exit 254; fi
    if [ -n "$nonematch" ] && [ -e "$root/$key" ]; then
      echo "An error occurred (PreconditionFailed) when calling the PutObject operation: At least one of the pre-conditions you specified did not hold" >&2
      exit 254
    fi
    mkdir -p "$(dirname "$root/$key")"; cp "$body" "$root/$key"; echo '{"ETag": "x"}';;
esac
`

func TestS3StoreThroughAWSCLIRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake aws is a bash script")
	}

	dir := t.TempDir()
	root := filepath.Join(dir, "bucket")
	require.NoError(t, os.MkdirAll(root, 0o700))

	bin := filepath.Join(dir, "aws")
	require.NoError(t, os.WriteFile(bin, []byte(fakeAWSScript), 0o700))

	t.Setenv("FAKE_S3_ROOT", root)

	runner := awscli.NewRunner(execx.NewStdExecutor(), awscli.Paths{Awscli: bin, WorkDir: dir})
	s := vpnpki.NewS3Store(runner, "furyagent-bucket", "eu-west-1")
	ctx := t.Context()

	_, err := s.Get(ctx, "pki/vpn/ca.crt")
	require.ErrorIs(t, err, vpnpki.ErrNotFound)

	require.NoError(t, s.Put(ctx, "pki/vpn/ca.crt", []byte("ca\n")))

	got, err := s.Get(ctx, "pki/vpn/ca.crt")
	require.NoError(t, err)
	assert.Equal(t, []byte("ca\n"), got)

	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	assert.Contains(t, string(calls), "s3api put-object --bucket furyagent-bucket --key pki/vpn/ca.crt --body ")
	assert.Contains(t, string(calls), "--region eu-west-1")
	assert.NotContains(t, string(calls), "ca\n--")

	// AWS errors reach the user.
	_, err = vpnpki.NewS3Store(runner, "denied", "eu-west-1").List(ctx, "pki/")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AccessDenied")

	// The conditional write reads the answers of the real runner.
	require.ErrorIs(t, s.Create(ctx, "pki/vpn/ca.crt", []byte("other\n")), vpnpki.ErrExists)
	require.NoError(t, s.Create(ctx, "pki/vpn/ta.key", []byte("ta\n")))

	err = vpnpki.NewS3Store(runner, "denied", "eu-west-1").Create(ctx, "pki/vpn/ta.key", []byte("ta\n"))
	require.Error(t, err)
	require.NotErrorIs(t, err, vpnpki.ErrExists)
	assert.Contains(t, err.Error(), "AccessDenied")

	got, err = s.Get(ctx, "pki/vpn/ca.crt")
	require.NoError(t, err)
	assert.Equal(t, []byte("ca\n"), got)

	calls, err = os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	assert.Contains(t, string(calls), "s3api put-object --bucket furyagent-bucket --key pki/vpn/ta.key --body ")
	assert.Contains(t, string(calls), "--if-none-match *")
}
