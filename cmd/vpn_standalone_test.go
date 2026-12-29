// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package cmd_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/cmd"
	"github.com/sighupio/furyctl/cmd/create"
	"github.com/sighupio/furyctl/cmd/vpn"
	"github.com/sighupio/furyctl/internal/dependencies/tools"
	"github.com/sighupio/furyctl/internal/vpnpki"
)

const (
	// FakeAWS is an aws CLI that serves the s3api calls of the VPN PKI from $FAKE_S3/<bucket>/<key>. It
	// needs --region and writes it to $FAKE_S3/regions, honours --if-none-match as S3 does, and reports
	// itself as $FAKE_AWS_VERSION. Like the real one it accepts a region that is not the one of the
	// bucket, since the AWS CLI follows the redirect of S3.
	fakeAWS = `#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = --version ]; then echo "aws-cli/${FAKE_AWS_VERSION} Python/3.13.5 Linux/6.8.0"; exit 0; fi
[ "$1" = s3api ] || { echo "fake aws: only s3api" >&2; exit 2; }
sub="$2"; shift 2
bucket= key= prefix= body= src= out= region= nonematch=
while [ $# -gt 0 ]; do
  case "$1" in
    --bucket) bucket="$2"; shift 2 ;;
    --key) key="$2"; shift 2 ;;
    --prefix) prefix="$2"; shift 2 ;;
    --body) body="$2"; shift 2 ;;
    --copy-source) src="${2#*/}"; shift 2 ;;
    --region) region="$2"; shift 2 ;;
    --if-none-match) nonematch="$2"; shift 2 ;;
    --output) shift 2 ;;
    *) out="$1"; shift ;;
  esac
done
[ -n "$region" ] || { echo "fake aws: no --region" >&2; exit 2; }
echo "$region" >> "$FAKE_S3/regions"
d="$FAKE_S3/$bucket"
mkdir -p "$d"
case "$sub" in
  list-objects-v2)
    keys=$(cd "$d" && find . -type f | sed 's|^\./||' | { grep "^$prefix" || true; } | sort)
    [ -n "$keys" ] || exit 0
    printf '{"Contents":['; sep=; for k in $keys; do printf '%s{"Key":"%s"}' "$sep" "$k"; sep=,; done; printf ']}\n' ;;
  get-object)
    [ -f "$d/$key" ] || { echo "An error occurred (NoSuchKey) when calling the GetObject operation" >&2; exit 254; }
    cp "$d/$key" "$out"; echo '{}' ;;
  put-object)
    mkdir -p "$(dirname "$d/$key")"
    if [ -n "$nonematch" ]; then
      if ! (set -o noclobber; cat "$body" > "$d/$key") 2>/dev/null; then
        echo "An error occurred (PreconditionFailed) when calling the PutObject operation: At least one of the pre-conditions you specified did not hold" >&2
        exit 254
      fi
    else
      cp "$body" "$d/$key"
    fi
    echo '{}' ;;
  copy-object) mkdir -p "$(dirname "$d/$key")"; cp "$d/$src" "$d/$key"; echo '{}' ;;
  delete-object) rm -f "$d/$key"; echo '{}' ;;
  *) echo "fake aws: $sub not supported" >&2; exit 2 ;;
esac
`

	// The furyctl.yaml of another cluster, whose flags must not reach a command on a bucket given by hand.
	// Its workdir would stop furyctl at once, and its force would skip the confirmation of delete.
	otherClusterConfig = `apiVersion: kfd.sighup.io/v1alpha2
kind: EKSCluster
metadata:
  name: other
flags:
  global:
    workdir: /nonexistent-vpn-check
  delete:
    force: true
`
)

// runFuryctl runs furyctl through its root command, as main does, with stdin as the answer to the
// confirmation. A fatal log fails the test instead of ending the process.
func runFuryctl(t *testing.T, stdin string, args ...string) error {
	t.Helper()

	viper.Reset()
	t.Cleanup(viper.Reset)

	logger := logrus.StandardLogger()
	exit := logger.ExitFunc
	logger.ExitFunc = func(int) { panic("furyctl ended with a fatal error") }

	t.Cleanup(func() { logger.ExitFunc = exit })

	r, w, err := os.Pipe()
	require.NoError(t, err)

	t.Cleanup(func() { _ = r.Close() })

	_, err = io.WriteString(w, stdin)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	oldStdin := os.Stdin
	os.Stdin = r

	defer func() { os.Stdin = oldStdin }()

	root := cmd.NewRootCmd()
	root.SetArgs(append(args, "--outdir", t.TempDir(), "--log", "stdout", "--no-tty"))
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)

	if err := root.Execute(); err != nil {
		return fmt.Errorf("furyctl %v: %w", args, err)
	}

	return nil
}

// fakeAWSEnv puts the fake aws first in PATH and returns the directory of its buckets.
func fakeAWSEnv(t *testing.T) string {
	t.Helper()

	bin := t.TempDir()
	s3 := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(bin, "aws"), []byte(fakeAWS), 0o755))

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_S3", s3)
	t.Setenv("FAKE_AWS_VERSION", "2.27.43")

	return s3
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	return data
}

func TestVPNCommandsOnABucket(t *testing.T) {
	s3 := fakeAWSEnv(t)
	work := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(work, "furyctl.yaml"), []byte(otherClusterConfig), 0o600))
	t.Chdir(work)

	bucket := filepath.Join(s3, "vpn-bucket")
	pki := filepath.Join(bucket, "pki", "vpn")
	onBucket := []string{"--bucket", "vpn-bucket", "--region", "eu-west-1"}
	servers := []string{"--server", "203.0.113.10", "--server", "203.0.113.11:1195"}

	with := func(parts ...[]string) []string {
		out := []string{}
		for _, p := range parts {
			out = append(out, p...)
		}

		return out
	}

	// Before the first profile the bucket holds no PKI, and the commands that need one say how to create it.
	err := runFuryctl(t, "", with([]string{"get", "vpn-clients"}, onBucket)...)
	require.ErrorIs(t, err, vpn.ErrNoPKI)
	require.ErrorContains(t, err, "furyctl create vpn-client <name> --bucket vpn-bucket --region eu-west-1")

	err = runFuryctl(t, "", with([]string{"delete", "vpn-client", "alice", "--force"}, onBucket)...)
	require.ErrorIs(t, err, vpn.ErrNoPKI)

	// The region given reaches every call of the AWS CLI, and neither the environment nor a default
	// replaces it. The AWS CLI follows the redirect of S3 when it is not the region of the bucket.
	t.Setenv("AWS_REGION", "eu-south-1")
	t.Setenv("AWS_DEFAULT_REGION", "eu-south-1")
	require.NoError(t, os.Remove(filepath.Join(s3, "regions")))

	err = runFuryctl(t, "", "get", "vpn-clients", "--bucket", "vpn-bucket", "--region", "us-east-1")
	require.ErrorIs(t, err, vpn.ErrNoPKI)

	regions := strings.Fields(string(readFile(t, filepath.Join(s3, "regions"))))
	require.NotEmpty(t, regions)

	for _, r := range regions {
		require.Equal(t, "us-east-1", r)
	}

	// An AWS CLI without conditional writes never creates the PKI.
	t.Setenv("FAKE_AWS_VERSION", "2.17.33")

	err = runFuryctl(t, "", with([]string{"create", "vpn-client", "alice"}, onBucket, servers)...)
	require.ErrorIs(t, err, tools.ErrWrongToolVersion)
	require.NoDirExists(t, pki)

	t.Setenv("FAKE_AWS_VERSION", "2.27.43")

	// A server that is not an IP fails before the bucket is touched.
	err = runFuryctl(t, "", with([]string{"create", "vpn-client", "alice"}, onBucket, []string{"--server", "vpn.example.com"})...)
	require.ErrorIs(t, err, create.ErrInvalidServer)
	require.NoDirExists(t, pki)

	// The first profile creates the PKI, with conditional writes.
	require.NoError(t, runFuryctl(t, "", with([]string{"create", "vpn-client", "alice"}, onBucket, servers)...))

	for _, key := range []string{"ca.crt", "ca.key", "ca.crl", "server.crt", "server.key", "ta.key"} {
		require.FileExists(t, filepath.Join(pki, key))
	}

	profile := readFile(t, filepath.Join(work, "alice.ovpn"))
	require.Contains(t, string(profile), "remote 203.0.113.10 1194\n")
	require.Contains(t, string(profile), "remote 203.0.113.11 1195\n")

	ca := readFile(t, filepath.Join(pki, "ca.crt"))

	// Running it again reuses the PKI and the certificate, so the profile is the same.
	require.NoError(t, runFuryctl(t, "", with([]string{"create", "vpn-client", "alice"}, onBucket, servers)...))
	require.True(t, bytes.Equal(profile, readFile(t, filepath.Join(work, "alice.ovpn"))))
	require.True(t, bytes.Equal(ca, readFile(t, filepath.Join(pki, "ca.crt"))))

	// The other commands need neither --server nor a recent AWS CLI, and FURYCTL_SERVER does not reach them.
	t.Setenv("FURYCTL_SERVER", "not:valid")
	t.Setenv("FAKE_AWS_VERSION", "2.8.12")
	require.NoError(t, runFuryctl(t, "", with([]string{"get", "vpn-clients", "--format", "json"}, onBucket)...))

	// Nor does the furyctl.yaml of --workdir, whose invalid sources would end furyctl.
	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, "furyctl.yaml"),
		[]byte(strings.Replace(otherClusterConfig, "  global:\n", "  global:\n    sources: not-valid\n", 1)), 0o600))
	require.NoError(t, runFuryctl(t, "", with([]string{"get", "vpn-clients", "--workdir", other}, onBucket)...))
	t.Chdir(work)

	// The force flag of the other cluster's furyctl.yaml does not skip the confirmation.
	require.NoError(t, runFuryctl(t, "no\n", with([]string{"delete", "vpn-client", "alice"}, onBucket)...))
	require.FileExists(t, filepath.Join(bucket, "pki", "vpn-client", "alice.crt"))

	require.NoError(t, runFuryctl(t, "yes\n", with([]string{"delete", "vpn-client", "alice"}, onBucket)...))
	require.NoFileExists(t, filepath.Join(bucket, "pki", "vpn-client", "alice.crt"))
	require.FileExists(t, filepath.Join(bucket, "pki", "vpn-client", "revoked", "alice.crt"))

	server := readFile(t, filepath.Join(pki, "server.crt"))

	require.NoError(t, runFuryctl(t, "no\n", with([]string{"renew", "vpn-server-certificate"}, onBucket)...))
	require.True(t, bytes.Equal(server, readFile(t, filepath.Join(pki, "server.crt"))), "renewed without confirmation")

	require.NoError(t, runFuryctl(t, "", with([]string{"renew", "vpn-server-certificate", "--force"}, onBucket)...))
	require.False(t, bytes.Equal(server, readFile(t, filepath.Join(pki, "server.crt"))))
	require.True(t, bytes.Equal(ca, readFile(t, filepath.Join(pki, "ca.crt"))))

	t.Setenv("FAKE_AWS_VERSION", "2.27.43")

	// A lost tls-auth key is refused while clients exist, and the bucket stays as it is.
	require.NoError(t, os.Rename(filepath.Join(pki, "ta.key"), filepath.Join(s3, "ta.key")))

	err = runFuryctl(t, "", with([]string{"create", "vpn-client", "bob"}, onBucket, servers)...)
	require.ErrorIs(t, err, vpnpki.ErrInconsistentPKI)
	require.NoFileExists(t, filepath.Join(pki, "ta.key"))
	require.NoFileExists(t, filepath.Join(bucket, "pki", "vpn-client", "bob.crt"))
	require.NoError(t, os.Rename(filepath.Join(s3, "ta.key"), filepath.Join(pki, "ta.key")))

	// A server certificate lost after its key, as an interrupted first run leaves it, is recovered with
	// an explicit renewal, which asks for confirmation as usual. Then the profiles work again.
	require.NoError(t, os.Remove(filepath.Join(pki, "server.crt")))

	require.NoError(t, runFuryctl(t, "no\n", with([]string{"renew", "vpn-server-certificate"}, onBucket)...))
	require.NoFileExists(t, filepath.Join(pki, "server.crt"))

	require.NoError(t, runFuryctl(t, "yes\n", with([]string{"renew", "vpn-server-certificate"}, onBucket)...))
	require.NoError(t, vpnpki.CheckIssued(ca, readFile(t, filepath.Join(pki, "server.crt")),
		readFile(t, filepath.Join(pki, "server.key")), ""))

	require.NoError(t, runFuryctl(t, "", with([]string{"create", "vpn-client", "bob"}, onBucket, servers)...))
	require.FileExists(t, filepath.Join(work, "bob.ovpn"))
}

//nolint:paralleltest // it changes the environment, stdin and viper.
func TestVPNCommandsOnABucketFlagGroups(t *testing.T) {
	fakeAWSEnv(t)
	t.Chdir(t.TempDir())

	for _, tc := range []struct {
		desc string
		args []string
		want string
	}{
		{
			desc: "create without --server",
			args: []string{"create", "vpn-client", "alice", "--bucket", "b", "--region", "eu-west-1"},
			want: "missing [server]",
		},
		{
			desc: "create with --server and without --bucket",
			args: []string{"create", "vpn-client", "alice", "--region", "eu-west-1", "--server", "203.0.113.10"},
			want: "missing [bucket]",
		},
		{
			desc: "delete without --region",
			args: []string{"delete", "vpn-client", "alice", "--bucket", "b"},
			want: "missing [region]",
		},
		{
			desc: "get with --bucket and --config",
			args: []string{"get", "vpn-clients", "--bucket", "b", "--region", "eu-west-1", "--config", "cluster.yaml"},
			want: "[bucket config] were all set",
		},
		{
			desc: "get with an empty --bucket",
			args: []string{"get", "vpn-clients", "--bucket=", "--region", "eu-west-1"},
			want: "must not be empty",
		},
		{
			desc: "create with an empty --server",
			args: []string{"create", "vpn-client", "alice", "--bucket", "b", "--region", "eu-west-1", "--server="},
			want: "give at least one VPN instance",
		},
		{
			desc: "renew with --server, which only create has",
			args: []string{"renew", "vpn-server-certificate", "--bucket", "b", "--region", "eu-west-1", "--server", "203.0.113.10"},
			want: "unknown flag: --server",
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			require.ErrorContains(t, runFuryctl(t, "", tc.args...), tc.want)
		})
	}
}
