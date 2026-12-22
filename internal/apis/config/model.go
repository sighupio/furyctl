// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package config

type Furyctl struct {
	APIVersion string      `yaml:"apiVersion" validate:"required,api-version"`
	Kind       string      `yaml:"kind"       validate:"required,cluster-kind"`
	Metadata   FuryctlMeta `yaml:"metadata"   validate:"required"`
	Spec       FuryctlSpec `yaml:"spec"       validate:"required"`
}

type FuryctlSpec struct {
	DistributionVersion string `yaml:"distributionVersion" validate:"required"`
}

type FuryctlMeta struct {
	Name string `yaml:"name" validate:"required"`
}

type KFD struct {
	Version        string        `yaml:"version"        validate:"required,permissive-semver"`
	Modules        KFDModules    `yaml:"modules"        validate:"required"`
	Kubernetes     KFDKubernetes `yaml:"kubernetes"     validate:"required"`
	FuryctlSchemas KFDSchemas    `yaml:"furyctlSchemas" validate:"required"`
	Tools          KFDTools      `yaml:"tools"          validate:"required"`
}

type KFDModules struct {
	Auth       string `yaml:"auth"       validate:"required"`
	Aws        string `yaml:"aws"`
	Dr         string `yaml:"dr"         validate:"required"`
	Ingress    string `yaml:"ingress"    validate:"required"`
	Logging    string `yaml:"logging"    validate:"required"`
	Monitoring string `yaml:"monitoring" validate:"required"`
	Networking string `yaml:"networking" validate:"required"`
	Tracing    string `yaml:"tracing"`
	Utilities  string `yaml:"utilities"`
	Opa        string `yaml:"opa"        validate:"required"`
}

type KFDProvider struct {
	Version   string `yaml:"version"`
	Installer string `yaml:"installer"`
}

type KFDKubernetes struct {
	Eks        KFDProvider `yaml:"eks"        validate:"required"`
	OnPremises KFDProvider `yaml:"onpremises"`
	Immutable  KFDProvider `yaml:"immutable"`
}

type KFDSchemas struct {
	Eks []KFDSchema `yaml:"eks"`
}

type KFDSchema struct {
	APIVersion string `yaml:"apiVersion" validate:"required,api-version"`
	Kind       string `yaml:"kind"       validate:"required,cluster-kind"`
}

type KFDTools struct {
	Common KFDToolsCommon `yaml:"common" validate:"required"`
	Eks    KFDToolsEks    `yaml:"eks"    validate:"required"`
	// OnPremises and Immutable are provider sections that pin ansible (its only consumer). Optional:
	// only newer distributions ship them; when absent furyctl uses the host ansible (backward compatible).
	OnPremises KFDToolsOnPremises `yaml:"onpremises"`
	Immutable  KFDToolsImmutable  `yaml:"immutable"`
}

type KFDToolsCommon struct {
	// Furyagent is pinned by distributions that still use it for the VPN (see FeatureNativeVPN).
	Furyagent KFDTool `yaml:"furyagent"`
	Kubectl   KFDTool `yaml:"kubectl"   validate:"required"`
	Kustomize KFDTool `yaml:"kustomize" validate:"required"`
	Terraform KFDTool `yaml:"terraform"`
	OpenTofu  KFDTool `yaml:"opentofu"  validate:"required"`
	Yq        KFDTool `yaml:"yq"        validate:"required"`
	Kapp      KFDTool `yaml:"kapp"`
	Helm      KFDTool `yaml:"helm"`
	Helmfile  KFDTool `yaml:"helmfile"`
}

// KFDToolsOnPremises and KFDToolsImmutable are the provider sections for the OnPremises and Immutable
// kinds — the only kinds that use ansible, so it is pinned per provider (mirroring tools.eks).
type KFDToolsOnPremises struct {
	Ansible KFDToolAnsible `yaml:"ansible"`
}

type KFDToolsImmutable struct {
	Ansible KFDToolAnsible `yaml:"ansible"`
}

// KFDToolAnsible pins ansible(-core) and its build toolchain. Python and Uv build the mise/pipx venv and
// depend on the ansible version (e.g. ansible-core 2.21 needs python >= 3.11), so the distribution owns
// them alongside the ansible version. Both are optional: furyctl falls back to its built-in defaults.
type KFDToolAnsible struct {
	Version     string                 `yaml:"version"`
	Python      string                 `yaml:"python"`
	Uv          string                 `yaml:"uv"`
	Collections []KFDAnsibleCollection `yaml:"collections"`
}

type KFDAnsibleCollection struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type KFDToolsEks struct {
	Awscli KFDTool `yaml:"awscli" validate:"required"`
	// OpenTofu and Furyagent are optional here: distributions may pin them under tools.eks (newer
	// layout) or tools.common (older layout). The Effective* resolvers prefer eks, then fall back to
	// common, so both layouts work.
	OpenTofu  KFDTool `yaml:"opentofu"`
	Furyagent KFDTool `yaml:"furyagent"`
}

type KFDTool struct {
	Version   string            `yaml:"version"`
	Checksums map[string]string `yaml:"checksums"`
}
