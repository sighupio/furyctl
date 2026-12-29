// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package distribution

import (
	"errors"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/semver"
)

type Feature string

var ErrPluginsFeatureNotSupported = errors.New("plugins feature not supported")

const (
	FeatureClusterUpgrade     = Feature("ClusterUpgrade")
	FeatureTracingModule      = Feature("TracingModule")
	FeatureUtilitiesModule    = Feature("UtilitiesModule")
	FeatureKubeconfigInSchema = Feature("KubeconfigInSchema")
	FeaturePlugins            = Feature("Plugins")
	FeatureYqSupport          = Feature("YqSupport")
	FeatureKubernetesLogTypes = Feature("KubernetesLogTypes")
	FeatureKappSupport        = Feature("KappSupport")
	FeatureOpenTofuSupport    = Feature("OpenTofuSupport")
	FeatureOCIArtifacts       = Feature("OCIArtifacts")
	// FeatureNativeVPN means that furyctl manages the OpenVPN PKI and client profiles itself, without
	// furyagent.
	FeatureNativeVPN = Feature("NativeVPN")
)

func HasFeature(kfd config.KFD, name Feature) bool {
	switch name {
	case FeatureClusterUpgrade:
		return hasFeatureClusterUpgrade(kfd)

	case FeatureKubeconfigInSchema:
		return hasFeatureKubeconfigInSchema(kfd)

	case FeatureTracingModule:
		return hasFeatureTracingModule(kfd)

	case FeatureUtilitiesModule:
		return hasFeatureUtilitiesModule(kfd)

	case FeaturePlugins:
		return hasFeaturePlugins(kfd)

	case FeatureYqSupport:
		return hasFeatureYQSupport(kfd)

	case FeatureKubernetesLogTypes:
		return hasFeatureKubernetesLogTypes(kfd)

	case FeatureKappSupport:
		return hasFeatureKappSupport(kfd)

	case FeatureOpenTofuSupport:
		return hasFeatureOpenTofuSupport(kfd)

	case FeatureOCIArtifacts:
		return hasFeatureOCIArtifacts(kfd)

	case FeatureNativeVPN:
		return hasFeatureNativeVPN(kfd)

	default:
		return false
	}
}

func hasFeatureClusterUpgrade(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v125, err := semver.NewVersion("v1.25.7")
	if err != nil {
		return false
	}

	return v1.GreaterThanOrEqual(v125)
}

func hasFeatureKubeconfigInSchema(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1259, err := semver.NewVersion("v1.25.9")
	if err != nil {
		return false
	}

	v1260, err := semver.NewVersion("v1.26.0")
	if err != nil {
		return false
	}

	v1264, err := semver.NewVersion("v1.26.4")
	if err != nil {
		return false
	}

	return (v1.GreaterThanOrEqual(v1259) && v1.LessThan(v1260)) ||
		v1.GreaterThanOrEqual(v1264)
}

func hasFeatureTracingModule(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1264, err := semver.NewVersion("v1.26.4")
	if err != nil {
		return false
	}

	return v1.GreaterThanOrEqual(v1264)
}

// hasFeatureOCIArtifacts tells whether registry.sighup.io/sd has all the artifacts of the SD version. The Immutable
// installers of v1.35.0 and v1.35.1 lack the sha256 or update pins that the OCI path needs.
func hasFeatureOCIArtifacts(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1352, err := semver.NewVersion("v1.35.2")
	if err != nil {
		return false
	}

	return v1.GreaterThanOrEqual(v1352)
}

func hasFeatureUtilitiesModule(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1360, err := semver.NewVersion("v1.36.0")
	if err != nil {
		return false
	}

	return v1.GreaterThanOrEqual(v1360)
}

func hasFeaturePlugins(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1258, err := semver.NewVersion("v1.25.8")
	if err != nil {
		return false
	}

	v1260, err := semver.NewVersion("v1.26.0")
	if err != nil {
		return false
	}

	v1262, err := semver.NewVersion("v1.26.2")
	if err != nil {
		return false
	}

	return v1.GreaterThanOrEqual(v1258) && v1.LessThan(v1260) ||
		v1.GreaterThanOrEqual(v1262)
}

func hasFeatureYQSupport(kfd config.KFD) bool {
	v, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1253, err := semver.NewVersion("v1.25.3")
	if err != nil {
		return false
	}

	return v.GreaterThan(v1253)
}

func hasFeatureKubernetesLogTypes(kfd config.KFD) bool {
	v1, err := semver.NewVersion(kfd.Version)
	if err != nil {
		return false
	}

	v1259, err := semver.NewVersion("v1.25.9")
	if err != nil {
		return false
	}

	v1264, err := semver.NewVersion("v1.26.4")
	if err != nil {
		return false
	}

	v12Seven2, err := semver.NewVersion("v1.27.2")
	if err != nil {
		return false
	}

	v1260, err := semver.NewVersion("v1.26.0")
	if err != nil {
		return false
	}

	v12Seven0, err := semver.NewVersion("v1.27.0")
	if err != nil {
		return false
	}

	return v1.GreaterThan(v1259) && v1.LessThan(v1260) ||
		v1.GreaterThan(v1264) && v1.LessThan(v12Seven0) ||
		v1.GreaterThan(v12Seven2)
}

func hasFeatureKappSupport(kfd config.KFD) bool {
	// If defined or empty, do not mark it as supported.
	return kfd.Tools.Common.Kapp.Version != ""
}

func hasFeatureOpenTofuSupport(kfd config.KFD) bool {
	// If empty(previous kfd.yaml), do not mark it as supported.
	return EffectiveOpenTofuVersion(kfd.Tools) != ""
}

func hasFeatureNativeVPN(kfd config.KFD) bool {
	// Every distribution released so far pins furyagent and keeps it, so the native flow starts with
	// the first one that does not.
	return EffectiveFuryagentVersion(kfd.Tools) == ""
}
