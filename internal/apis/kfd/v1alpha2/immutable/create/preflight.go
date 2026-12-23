// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package create

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	r3diff "github.com/r3labs/diff/v3"
	"github.com/samber/lo"
	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/config"
	preflightx "github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/preflight"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/public"
	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/immutable/supported"
	"github.com/sighupio/furyctl/internal/cluster"
	parserx "github.com/sighupio/furyctl/internal/parser"
	"github.com/sighupio/furyctl/internal/state"
	"github.com/sighupio/furyctl/internal/tool/ansible"
	"github.com/sighupio/furyctl/internal/tool/kubectl"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	kubex "github.com/sighupio/furyctl/internal/x/kube"
	"github.com/sighupio/furyctl/pkg/diffs"
	rules "github.com/sighupio/furyctl/pkg/rulesextractor"
	templatex "github.com/sighupio/furyctl/pkg/template"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

var (
	errImmutable   = errors.New("immutable path changed")
	errUnsupported = errors.New("unsupported reducer values detected")

	errNoAdminConf = errors.New("no control plane host gave admin.conf")
)

type Status struct {
	Diffs         r3diff.Changelog
	Success       bool
	ClusterExists bool
	// AllNodesAnswer is true when every node of spec.infrastructure.nodes answered. It is
	// false when the distribution gives no state file, because furyctl does not know then.
	AllNodesAnswer bool
}

type PreFlight struct {
	*cluster.OperationPhase

	furyctlConf    public.ImmutableKfdV1Alpha2
	paths          cluster.CreatorPaths
	stateStore     state.Storer
	kubeRunner     *kubectl.Runner
	ansibleRunner  *ansible.Runner
	kfdManifest    config.KFD
	dryRun         bool
	force          []string
	phase          string
	startFrom      string
	upgradeEnabled bool
}

func NewPreFlight(
	furyctlConf public.ImmutableKfdV1Alpha2,
	kfdManifest config.KFD,
	paths cluster.CreatorPaths,
	dryRun bool,
	stateStore state.Storer,
	force []string,
	phase string,
	startFrom string,
	upgradeEnabled bool,
) *PreFlight {
	p := cluster.NewOperationPhase(
		path.Join(paths.WorkDir, cluster.OperationPhasePreFlight),
		kfdManifest.Tools,
		paths.BinPath,
	)

	return &PreFlight{
		OperationPhase: p,
		furyctlConf:    furyctlConf,
		paths:          paths,
		stateStore:     stateStore,
		ansibleRunner: ansible.NewRunner(
			execx.NewStdExecutor(),
			ansible.PathsForVersion(paths.BinPath, kfdManifest.Tools.Immutable.Ansible.Version, p.Path),
		),
		kubeRunner: kubectl.NewRunner(
			execx.NewStdExecutor(),
			kubectl.Paths{
				Kubectl: p.KubectlPath,
				WorkDir: p.Path,
			},
			true,
			true,
			false,
		),
		kfdManifest:    kfdManifest,
		dryRun:         dryRun,
		force:          force,
		phase:          phase,
		startFrom:      startFrom,
		upgradeEnabled: upgradeEnabled,
	}
}

func (p *PreFlight) Exec(renderedConfig map[string]any) (*Status, error) {
	status := &Status{
		Diffs:          r3diff.Changelog{},
		Success:        false,
		ClusterExists:  false,
		AllNodesAnswer: false,
	}

	logrus.Info("Running preflight checks...")

	if err := p.Render(); err != nil {
		return status, err
	}

	kc, err := p.FetchKubeconfig()

	status.AllNodesAnswer = kc.AllNodesAnswer
	status.ClusterExists = kc.ClusterExists

	if errors.Is(err, errNoAdminConf) {
		noClusterWarning, err := p.checkNoCluster()
		if err != nil {
			return status, err
		}

		// The warnings come after the check, because they say that the run continues.
		warn(kc.HostsWarning, noClusterWarning)

		status.Success = true

		logrus.Debug("Cluster does not exist, skipping state checks")

		logrus.Info("Preflight checks completed successfully")

		return status, nil
	}

	warn(kc.HostsWarning)

	if err != nil {
		return status, err
	}

	diffChecker, err := p.CreateDiffChecker(renderedConfig)
	if err != nil {
		if !cluster.IsForceEnabledForFeature(p.force, cluster.ForceFeatureMigrations) {
			return status, fmt.Errorf(
				"error creating configuration diff checker: %w; "+
					"if this happened after a failed attempt at creating a cluster, retry using the \"--force migrations\" flag",
				err,
			)
		}

		logrus.WithError(err).Warn("error creating configuration diff checker but force flag was used. Continuing")
	} else {
		d, err := diffChecker.GenerateDiff()
		if err != nil {
			return status, fmt.Errorf("error while generating diff: %w", err)
		}

		status.Diffs = d

		if len(d) > 0 {
			logrus.Debugf(
				"Differences found from previous cluster configuration:\n%s",
				diffChecker.DiffToString(d),
			)

			logrus.Info("Cluster configuration has changed, checking for immutability violations...")

			if err := p.CheckStateDiffs(d, diffChecker); err != nil {
				return status, fmt.Errorf("error checking state diffs: %w", err)
			}

			logrus.Info("Cluster configuration has changed, checking for unsupported reducers violations...")

			if err := p.CheckReducerDiffs(d, diffChecker); err != nil {
				return status, fmt.Errorf("error checking reducer diffs: %w", err)
			}

			if (p.phase != cluster.OperationPhaseAll || p.startFrom != cluster.OperationPhaseAll) && !p.upgradeEnabled {
				logrus.Info("Cluster configuration has changed, checking if changes are supported in the phases to apply...")

				if err := cluster.AssertPhaseDiffs(d, p.phase, p.startFrom, supported.Phases()); err != nil {
					return status, fmt.Errorf("error checking changes to other phases: %w", err)
				}
			}
		}
	}

	logrus.Info("Preflight checks completed successfully")

	status.Success = true

	return status, nil
}

// Kubeconfig is what FetchKubeconfig learns about the cluster.
type Kubeconfig struct {
	// AllNodesAnswer is true when every node of spec.infrastructure.nodes answered.
	AllNodesAnswer bool
	// ClusterExists is true when a control plane host gave admin.conf and KUBECONFIG points to it.
	ClusterExists bool
	// HostsWarning names the hosts that did not answer, for the caller to log. Empty when there is none.
	HostsWarning string
}

// FetchKubeconfig fetches admin.conf from the control plane hosts, points KUBECONFIG to it and probes the API.
// It returns errNoAdminConf when no control plane host gives admin.conf. It does not use the state store.
// The caller renders the preflight folder first.
func (p *PreFlight) FetchKubeconfig() (Kubeconfig, error) {
	var kc Kubeconfig

	adminConfPath := path.Join(p.Path, "admin.conf")

	adminConfPlaybook, err := preflightx.AdminConfPlaybookName(p.Path)
	if err != nil {
		return kc, fmt.Errorf("error selecting admin.conf playbook: %w", err)
	}

	// The phase folder holds the files of an earlier run, because CreateRootFolder keeps a
	// folder that exists. A cluster that the operator removed would therefore read as a cluster
	// that is there. Remove the files, so that only the playbook below can put them back.
	if err := removeEarlierRun(adminConfPath, path.Join(p.Path, clusterStateFile)); err != nil {
		return kc, err
	}

	playbookErr := p.runAdminConfPlaybook(adminConfPlaybook)

	probe, hasProbe, err := readClusterState(p.Path)
	if err != nil {
		return kc, err
	}

	kc.AllNodesAnswer, kc.HostsWarning, err = hostsAnswer(
		probe, hasProbe, playbookErr, adminConfPlaybook, p.controlPlaneHosts(),
		lo.Map(p.furyctlConf.Spec.Infrastructure.Nodes,
			func(n public.SpecInfrastructureNode, _ int) string { return n.Hostname }),
	)
	if err != nil {
		return kc, err
	}

	if err := adminConfFetched(adminConfPath); err != nil {
		return kc, err
	}

	if err := kubex.SetConfigEnv(adminConfPath); err != nil {
		return kc, fmt.Errorf("error setting kubeconfig env: %w", err)
	}

	// ClusterExists comes after KUBECONFIG points to the cluster that the check found.
	kc.ClusterExists = true

	logrus.Info("Checking that the Kubernetes API is reachable...")

	if _, err := p.kubeRunner.Version(); err != nil {
		return kc, fmt.Errorf("cluster is unreachable, make sure you have access to the cluster: %w", err)
	}

	return kc, nil
}

// hostsAnswer reads the state of the hosts that the admin.conf playbook left. It gives whether every node
// answered, and a warning for the operator.
func hostsAnswer(
	probe clusterState, hasProbe bool, playbookErr error, playbook string, controlPlane, nodes []string,
) (bool, string, error) {
	switch {
	case playbookErr != nil && (hasProbe || playbook != preflightx.LegacyVerifyPlaybook):
		// This playbook does not fail when a host does not answer, so its error is a true error,
		// also when Ansible stops before it writes the state file.
		return false, "", fmt.Errorf("error checking the hosts of the cluster: %w", playbookErr)

	case hasProbe:
		logrus.Info(probe.summary())

		warning, err := probe.assess(controlPlane)
		if err != nil {
			return false, "", err
		}

		return probe.answers(nodes), warning, nil

	case playbookErr != nil:
		// A distribution released before the state file gives a playbook that fails when a host
		// does not answer. This kind creates its machines in the infrastructure phase, so a first
		// apply cannot reach the control plane hosts, and an error here is the normal answer for
		// a cluster that is not there yet. The run therefore continues, and the admin.conf check gives
		// the same answer as before. What keeps the run away from another cluster is the gate of
		// the creator, which stops a phase that reads a cluster when there is none.
		logrus.Debugf("%s: %v", playbook, playbookErr)

		return false, fmt.Sprintf(
			"furyctl could not read these control plane hosts: %s. It continues as if the cluster "+
				"does not exist. A first apply gives this message, because the infrastructure phase "+
				"creates those hosts. If the cluster is there, stop furyctl and make sure that these "+
				"hosts answer.",
			strings.Join(controlPlane, ", "),
		), nil

	default:
		// A distribution released before the state file gives a playbook that ran without an
		// error, so every control plane host answered. The admin.conf check of the caller decides.
		return false, "", nil
	}
}

// warn logs each warning that is not empty.
func warn(warnings ...string) {
	for _, w := range warnings {
		if w != "" {
			logrus.Warn(w)
		}
	}
}

// The local admin.conf answers whether the cluster has one: the playbook fetches it when a control plane node
// holds one and does not fail when no node holds one, which keeps an error of the playbook an error.
func adminConfFetched(adminConfPath string) error {
	if _, err := os.Stat(adminConfPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("error reading the kubeconfig of the cluster: %w", err)
		}

		return errNoAdminConf
	}

	return nil
}

// removeEarlierRun ignores a missing file: a first run has none.
func removeEarlierRun(files ...string) error {
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("error removing %s of an earlier run: %w", path.Base(f), err)
		}
	}

	return nil
}

func (p *PreFlight) CreateDiffChecker(renderedConfig map[string]any) (diffs.Checker, error) {
	clusterCfg := map[string]any{}

	storedCfgStr, err := p.stateStore.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("error while getting current cluster config: %w", err)
	}

	clusterRenderedCfg, err := p.stateStore.GetRenderedConfig()
	if err == nil {
		if err := yamlx.UnmarshalV3(clusterRenderedCfg, &clusterCfg); err != nil {
			return nil, fmt.Errorf("error while unmarshalling rendered config file: %w", err)
		}

		return diffs.NewBaseChecker(clusterCfg, renderedConfig), nil
	}

	if err := yamlx.UnmarshalV3(storedCfgStr, &clusterCfg); err != nil {
		return nil, fmt.Errorf("error while unmarshalling config file: %w", err)
	}

	cfg, err := yamlx.FromFileV3[map[string]any](p.paths.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("error while reading config file: %w", err)
	}

	return diffs.NewBaseChecker(clusterCfg, cfg), nil
}

func (p *PreFlight) CheckStateDiffs(d r3diff.Changelog, diffChecker diffs.Checker) error {
	r, err := rules.NewImmutableClusterRulesExtractor(
		p.paths.DistroPath,
		diffChecker.GetCurrentConfig(),
		supported.Phases(),
	)
	if err != nil {
		if !errors.Is(err, rules.ErrReadingRulesFile) {
			return fmt.Errorf("error while creating rules builder: %w", err)
		}

		logrus.Warn("No rules file found, skipping immutable checks")

		return nil
	}

	// Extract the paths from the rules left after filtering out the ones with matching safe conditions.
	filteredInfraImmutableRules := r.FilterSafeImmutableRules(r.GetImmutableRules("infrastructure"), d)
	filteredKubeImmutableRules := r.FilterSafeImmutableRules(r.GetImmutableRules("kubernetes"), d)
	filteredDistroImmutableRules := r.FilterSafeImmutableRules(r.GetImmutableRules("distribution"), d)

	infraImmutablePaths := rules.Paths(filteredInfraImmutableRules)
	kubeImmutablePaths := rules.Paths(filteredKubeImmutableRules)
	distroImmutablePaths := rules.Paths(filteredDistroImmutableRules)

	errs := slices.Concat(
		diffChecker.AssertImmutableViolations(d, infraImmutablePaths),
		diffChecker.AssertImmutableViolations(d, kubeImmutablePaths),
		diffChecker.AssertImmutableViolations(d, distroImmutablePaths),
	)

	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", errImmutable, errors.Join(errs...))
	}

	return nil
}

func (p *PreFlight) CheckReducerDiffs(d r3diff.Changelog, diffChecker diffs.Checker) error {
	r, err := rules.NewImmutableClusterRulesExtractor(
		p.paths.DistroPath,
		diffChecker.GetCurrentConfig(),
		supported.Phases(),
	)
	if err != nil {
		if !errors.Is(err, rules.ErrReadingRulesFile) {
			return fmt.Errorf("error while creating rules builder: %w", err)
		}

		logrus.Warn("No rules file found, skipping reducer checks")

		return nil
	}

	errs := slices.Concat(
		diffChecker.AssertReducerUnsupportedViolations(
			d,
			r.GetUnsupportedRules(cluster.OperationPhaseInfrastructure),
		),
		diffChecker.AssertReducerUnsupportedViolations(
			d,
			r.GetUnsupportedRules(cluster.OperationPhaseKubernetes),
		),
		diffChecker.AssertReducerUnsupportedViolations(
			d,
			r.GetUnsupportedRules(cluster.OperationPhaseDistribution),
		),
	)

	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", errUnsupported, errors.Join(errs...))
	}

	return nil
}

// Render writes the preflight inventory and ansible.cfg, which delete also uses.
func (p *PreFlight) Render() error {
	if err := p.CreateRootFolder(); err != nil {
		return fmt.Errorf("error creating preflight phase folder: %w", err)
	}

	furyctlMerger, err := p.CreateFuryctlMerger(
		p.paths.DistroPath,
		p.paths.ConfigPath,
		"kfd-v1alpha2",
		"immutable",
	)
	if err != nil {
		return fmt.Errorf("error creating furyctl merger: %w", err)
	}

	mCfg, err := templatex.NewConfigWithoutData(furyctlMerger, []string{})
	if err != nil {
		return fmt.Errorf("error creating template config: %w", err)
	}

	mCfg.Data["kubernetes"] = map[any]any{
		"version": p.kfdManifest.Kubernetes.Immutable.Version,
	}

	if err := p.CopyFromTemplate(
		mCfg,
		"preflight",
		path.Join(p.paths.DistroPath, "templates", cluster.OperationPhasePreFlight, "immutable"),
		p.Path,
		p.paths.ConfigPath,
	); err != nil {
		return fmt.Errorf("error copying from template: %w", err)
	}

	return nil
}

// AnsibleRunner runs in the phase folder, against the inventory of Render.
func (p *PreFlight) AnsibleRunner() *ansible.Runner {
	return p.ansibleRunner
}

// runAdminConfPlaybook runs the playbook that reads the cluster. The legacy playbook fails when a
// host does not answer, which is normal on a first apply, so its failure saves no output file.
func (p *PreFlight) runAdminConfPlaybook(name string) error {
	run := p.ansibleRunner.Playbook
	if name == preflightx.LegacyVerifyPlaybook {
		run = p.ansibleRunner.PlaybookProbe
	}

	_, err := run(name)

	return err
}

// checkNoCluster looks for a cluster in the kubeconfig that the kubernetes phase of an earlier apply saved.
func (p *PreFlight) checkNoCluster() (string, error) {
	kubeconfig := path.Join(p.paths.WorkDir, cluster.OperationPhaseKubernetes, "admin.conf")

	// The address can be a dynamic value, for example "{env://API_ADDRESS}".
	address, err := parserx.NewConfigParser(filepath.Dir(p.paths.ConfigPath)).
		ParseMultipleDynamicValues(p.furyctlConf.Spec.Kubernetes.ControlPlane.Address)
	if err != nil {
		return "", fmt.Errorf("error parsing the control plane address: %w", err)
	}

	return assessNoCluster(kubeconfig, probeSavedKubeconfig(kubeconfig, address), p.upgradeEnabled)
}

// controlPlaneHosts gives the hosts that this check probes. Its inventory holds the
// control plane group only.
func (p *PreFlight) controlPlaneHosts() []string {
	hosts := make([]string, 0, len(p.furyctlConf.Spec.Kubernetes.ControlPlane.Members))

	for _, m := range p.furyctlConf.Spec.Kubernetes.ControlPlane.Members {
		hosts = append(hosts, m.Hostname)
	}

	return hosts
}
