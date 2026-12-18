// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unit

package vpnpki_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sighupio/furyctl/internal/vpnpki"
)

func TestMemStore(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := vpnpki.NewMemStore()

	_, err := s.Get(ctx, "a/b")
	require.ErrorIs(t, err, vpnpki.ErrNotFound)

	require.NoError(t, s.Put(ctx, "a/b", []byte("one")))
	require.NoError(t, s.Put(ctx, "a/c/d", []byte("two")))
	require.NoError(t, s.Put(ctx, "z", []byte("three")))

	data, err := s.Get(ctx, "a/b")
	require.NoError(t, err)
	assert.Equal(t, []byte("one"), data)

	// The store keeps its own copy.
	data[0] = 'X'
	again, err := s.Get(ctx, "a/b")
	require.NoError(t, err)
	assert.Equal(t, []byte("one"), again)

	ok, err := s.Exists(ctx, "a/b")
	require.NoError(t, err)
	assert.True(t, ok)

	keys, err := s.List(ctx, "a/")
	require.NoError(t, err)
	assert.Equal(t, []string{"a/b", "a/c/d"}, keys)

	require.NoError(t, s.Move(ctx, "a/b", "a/moved"))

	ok, err = s.Exists(ctx, "a/b")
	require.NoError(t, err)
	assert.False(t, ok)

	data, err = s.Get(ctx, "a/moved")
	require.NoError(t, err)
	assert.Equal(t, []byte("one"), data)

	require.ErrorIs(t, s.Move(ctx, "missing", "x"), vpnpki.ErrNotFound)
}
