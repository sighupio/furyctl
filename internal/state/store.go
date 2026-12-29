// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package state

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/tool/kubectl"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	iox "github.com/sighupio/furyctl/internal/x/io"
	kubex "github.com/sighupio/furyctl/internal/x/kube"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

var (
	// ErrConfigNotFound means the furyctl-config Secret does not exist in the cluster, as before a first install.
	ErrConfigNotFound          = errors.New("furyctl configuration state not found in the cluster")
	errSecretDataNotFound      = errors.New("secret data not found")
	errSecretConfigKeyNotFound = errors.New("secret config key not found")
)

type Storer interface {
	StoreKFD() error
	StoreConfig(rendered map[string]any) error
	GetConfig() ([]byte, error)
	GetRenderedConfig() ([]byte, error)
}

type Store struct {
	DistroPath    string
	ConfigPath    string
	WorkDir       string
	KubectlRunner *kubectl.Runner
}

func NewStore(distroPath, configPath, workDir, kubectlVersion, binPath string) *Store {
	runner := kubectl.NewRunner(execx.NewStdExecutor(), kubectl.Paths{
		Kubectl: path.Join(binPath, "kubectl", kubectlVersion, "kubectl"),
		WorkDir: workDir,
	}, true, true, false)

	return &Store{
		DistroPath:    distroPath,
		ConfigPath:    configPath,
		WorkDir:       workDir,
		KubectlRunner: runner,
	}
}

func (s *Store) StoreKFD() error {
	x, err := os.ReadFile(path.Join(s.DistroPath, "kfd.yaml"))
	if err != nil {
		return fmt.Errorf("error while reading config file: %w", err)
	}

	data := map[string]string{
		"kfd": base64.StdEncoding.EncodeToString(x),
	}

	secret, err := kubex.CreateSecret("furyctl-kfd", "kube-system", data)
	if err != nil {
		return fmt.Errorf("error while creating secret: %w", err)
	}

	secretPath := path.Join(s.WorkDir, "secrets-kfd.yaml")

	if err := iox.WriteFile(secretPath, secret); err != nil {
		return fmt.Errorf("error while writing secret: %w", err)
	}

	defer os.Remove(secretPath)

	logrus.Info("Saving distribution configuration file in the cluster...")

	if err := s.KubectlRunner.Apply(secretPath); err != nil {
		return fmt.Errorf("error while saving distribution configuration file in the cluster: %w", err)
	}

	return nil
}

func (s *Store) StoreConfig(rendered map[string]any) error {
	x, err := os.ReadFile(s.ConfigPath)
	if err != nil {
		return fmt.Errorf("error while reading config file: %w", err)
	}

	renderedYaml, err := yamlx.MarshalV3(rendered)
	if err != nil {
		return fmt.Errorf("error while marshalling config file: %w", err)
	}

	data := map[string]string{
		"config":   base64.StdEncoding.EncodeToString(x),
		"rendered": base64.StdEncoding.EncodeToString(renderedYaml),
	}

	secret, err := kubex.CreateSecret("furyctl-config", "kube-system", data)
	if err != nil {
		return fmt.Errorf("error while creating secret: %w", err)
	}

	secretPath := path.Join(s.WorkDir, "secrets.yaml")

	if err := iox.WriteFile(secretPath, secret); err != nil {
		return fmt.Errorf("error while writing secret: %w", err)
	}

	defer os.Remove(secretPath)

	logrus.Info("Saving furyctl configuration file in the cluster...")

	if err := s.KubectlRunner.Apply(secretPath); err != nil {
		return fmt.Errorf("error while saving furyctl configuration file in the cluster: %w", err)
	}

	return nil
}

func (s *Store) GetConfig() ([]byte, error) {
	return s.getBaseConfig("config")
}

func (s *Store) GetRenderedConfig() ([]byte, error) {
	return s.getBaseConfig("rendered")
}

func (s *Store) getBaseConfig(key string) ([]byte, error) {
	secret := map[string]any{}

	out, err := s.KubectlRunner.Get(true, "kube-system", "secret", "furyctl-config", "-o", "yaml", "--ignore-not-found")
	if err != nil {
		return nil, fmt.Errorf("error while getting current cluster config: %w", err)
	}

	// The output also holds the warnings of kubectl, so it is not always empty when the Secret does not exist.
	if !strings.Contains(out, "kind: Secret") {
		return nil, ErrConfigNotFound
	}

	if err := yamlx.UnmarshalV3([]byte(out), secret); err != nil {
		return nil, fmt.Errorf("error while unmarshalling current cluster config: %w", err)
	}

	data, ok := secret["data"].(map[string]any)
	if !ok {
		return nil, errSecretDataNotFound
	}

	configData, ok := data[key].(string)
	if !ok {
		return nil, fmt.Errorf("%w: %q", errSecretConfigKeyNotFound, key)
	}

	decodedConfig, err := base64.StdEncoding.DecodeString(configData)
	if err != nil {
		return nil, fmt.Errorf("error while decoding current cluster config: %w", err)
	}

	return decodedConfig, nil
}
