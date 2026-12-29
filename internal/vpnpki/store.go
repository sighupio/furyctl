// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package vpnpki manages the PKI of the OpenVPN server that runs on the bastion
// host of an EKSCluster, with its CA, server and client certificates, CRL,
// tls-auth key and client profiles. It replaces furyagent and keeps its storage layout, so
// that the PKI and the profiles of existing clusters keep working.
package vpnpki

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

var (
	// ErrNotFound is returned by a [Store] when the requested object does not exist.
	ErrNotFound = errors.New("object not found")
	// ErrExists is returned by [Store.Create] when the object already exists.
	ErrExists = errors.New("object already exists")
)

// Store is where the PKI lives. Keys are object keys such as "pki/vpn/ca.crt".
type Store interface {
	// Get returns the content of key, or an error wrapping [ErrNotFound].
	Get(ctx context.Context, key string) ([]byte, error)
	// Put writes data to key, overwriting it if it exists.
	Put(ctx context.Context, key string, data []byte) error
	// Create writes data to key only when key does not exist, in one atomic step, so that of two runs
	// creating the same object exactly one succeeds. Otherwise it returns an error wrapping [ErrExists].
	Create(ctx context.Context, key string, data []byte) error
	// Exists tells whether key exists.
	Exists(ctx context.Context, key string) (bool, error)
	// List returns the full keys that start with prefix, at any depth.
	List(ctx context.Context, prefix string) ([]string, error)
	// Move renames from to to, overwriting to if it exists.
	Move(ctx context.Context, from, to string) error
}

// MemStore is an in-memory [Store], for tests.
type MemStore struct {
	objects map[string][]byte
	mu      sync.Mutex
}

// NewMemStore returns an empty [MemStore].
func NewMemStore() *MemStore {
	return &MemStore{objects: map[string][]byte{}}
}

// Get implements [Store].
func (m *MemStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}

	return append([]byte(nil), data...), nil
}

// Put implements [Store].
func (m *MemStore) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.objects[key] = append([]byte(nil), data...)

	return nil
}

// Create implements [Store].
func (m *MemStore) Create(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.objects[key]; ok {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}

	m.objects[key] = append([]byte(nil), data...)

	return nil
}

// Exists implements [Store].
func (m *MemStore) Exists(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, ok := m.objects[key]

	return ok, nil
}

// List implements [Store].
func (m *MemStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	keys := []string{}

	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}

	slices.Sort(keys)

	return keys, nil
}

// Move implements [Store].
func (m *MemStore) Move(_ context.Context, from, to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, ok := m.objects[from]
	if !ok {
		return fmt.Errorf("%s: %w", from, ErrNotFound)
	}

	m.objects[to] = data
	delete(m.objects, from)

	return nil
}
