// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cluster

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
	"github.com/sighupio/furyctl/internal/distribution"
	iox "github.com/sighupio/furyctl/internal/x/io"
	statusx "github.com/sighupio/furyctl/internal/x/status"
	"github.com/sighupio/furyctl/pkg/merge"
	templatex "github.com/sighupio/furyctl/pkg/template"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

const (
	OperationPhasePreFlight             = "preflight"
	OperationPhaseInfrastructure        = "infrastructure"
	OperationSubPhasePreInfrastructure  = "pre-infrastructure"
	OperationSubPhasePostInfrastructure = "post-infrastructure"
	OperationPhaseKubernetes            = "kubernetes"
	OperationSubPhasePreKubernetes      = "pre-kubernetes"
	OperationSubPhasePostKubernetes     = "post-kubernetes"
	OperationPhaseDistribution          = "distribution"
	OperationSubPhasePreDistribution    = "pre-distribution"
	OperationSubPhasePostDistribution   = "post-distribution"
	OperationPhasePlugins               = "plugins"
	OperationPhasePreUpgrade            = "pre-upgrade"
	OperationPhaseAll                   = ""

	OperationPhaseOptionVPNAutoConnect = "vpnautoconnect"
)

var (
	ErrUnsupportedPhase = errors.New(
		"unsupported phase, options are: infrastructure, kubernetes, distribution, plugins",
	)
	ErrUnsupportedOperationPhase = errors.New(
		"unsupported operation phase, options are: pre-infrastructure, infrastructure, post-infrastructure, " +
			"pre-kubernetes, kubernetes, post-kubernetes, pre-distribution, distribution, post-distribution, plugins",
	)
	ErrChangesToOtherPhases = errors.New("changes to other phases detected. When using the --phase flag, changes " +
		"only to the section corresponding to the selected phase are accepted. ",
	)
	ErrChangesToSkippedPhases = errors.New("changes to skipped phases detected. When using the --start-from flag, " +
		"changes only to the sections corresponding to the phases that will be applied are accepted. ",
	)
)

func CheckPhase(phase string) error {
	phases := slices.Concat(
		MainPhases(),
		[]string{
			OperationPhasePreFlight,
			OperationPhaseAll,
		})
	if slices.Contains(phases, phase) {
		return nil
	}

	return ErrUnsupportedPhase
}

// SupportedPhases is the list of operation phases supported by a provider.
type SupportedPhases []string

// IsSupported reports whether the given phase is in the list.
func (s SupportedPhases) IsSupported(phase string) bool {
	return slices.Contains(s, phase)
}

// MainPhases returns all the main phases that can be used in the operation phase.
func MainPhases() []string {
	return []string{
		OperationPhaseInfrastructure,
		OperationPhaseKubernetes,
		OperationPhaseDistribution,
		OperationPhasePlugins,
	}
}

// OperationPhases returns all the sub-phases that can be used in the operation phase.
func OperationPhases() []string {
	return []string{
		OperationSubPhasePreInfrastructure,
		OperationSubPhasePostInfrastructure,
		OperationSubPhasePreKubernetes,
		OperationSubPhasePostKubernetes,
		OperationSubPhasePreDistribution,
		OperationSubPhasePostDistribution,
	}
}

func ValidateOperationPhase(phase string) error {
	// Check if the phase is a valid main or additional phase.
	if err := CheckPhase(phase); err == nil {
		return nil
	}

	// Check if the phase is a valid sub-phase.
	if slices.Contains(OperationPhases(), phase) {
		return nil
	}

	return ErrUnsupportedOperationPhase
}

func ValidateMainPhases(phase string) error {
	if slices.Contains(MainPhases(), phase) {
		return nil
	}

	return ErrUnsupportedPhase
}

func GetPhasesOrder() []string {
	return []string{
		"PreInfrastructure",
		"Infrastructure",
		"PostInfrastructure",
		"PreKubernetes",
		"Kubernetes",
		"PostKubernetes",
		"PreDistribution",
		"Distribution",
		"PostDistribution",
	}
}

func GetPhase(phase string) string {
	switch phase {
	case "PreInfrastructure":
		return OperationSubPhasePreInfrastructure

	case "Infrastructure":
		return OperationPhaseInfrastructure

	case "PostInfrastructure":
		return OperationSubPhasePostInfrastructure

	case "PreKubernetes":
		return OperationSubPhasePreKubernetes

	case "Kubernetes":
		return OperationPhaseKubernetes

	case "PostKubernetes":
		return OperationSubPhasePostKubernetes

	case "PreDistribution":
		return OperationSubPhasePreDistribution

	case "Distribution":
		return OperationPhaseDistribution

	case "PostDistribution":
		return OperationSubPhasePostDistribution

	case "":
		return OperationPhaseAll

	default:
		return ""
	}
}

type OperationPhase struct {
	Path                 string
	TerraformPath        string
	KustomizePath        string
	KubectlPath          string
	YqPath               string
	HelmPath             string
	HelmfilePath         string
	KappPath             string
	TerraformPlanPath    string
	TerraformLogsPath    string
	TerraformOutputsPath string
	TerraformSecretsPath string
	FuryagentPath        string
	// Ansible paths feed `paths.ansiblePlaybook` in the upgrade scripts. Only the preupgrade phase sets
	// them, because the ansible tools section depends on the kind. When empty, the scripts use the host
	// ansible.
	AnsiblePlaybookPath    string
	AnsiblePythonPath      string
	AnsibleCollectionsPath string
	binPath                string
}

type OperationPhaseOption struct {
	Name  string
	Value any
}

func NewOperationPhase(folder string, kfdTools config.KFDTools, binPath string) *OperationPhase {
	basePath := folder

	kustomizePath := path.Join(binPath, "kustomize", kfdTools.Common.Kustomize.Version, "kustomize")
	kubectlPath := path.Join(binPath, "kubectl", kfdTools.Common.Kubectl.Version, "kubectl")
	// Empty when the distribution does not pin furyagent (native VPN management).
	var furyagentPath string

	if furyagentVersion := distribution.EffectiveFuryagentVersion(kfdTools); furyagentVersion != "" {
		furyagentPath = path.Join(binPath, "furyagent", furyagentVersion, "furyagent")
	}
	yqPath := path.Join(binPath, "yq", kfdTools.Common.Yq.Version, "yq")
	helmPath := path.Join(binPath, "helm", kfdTools.Common.Helm.Version, "helm")
	helmfilePath := path.Join(binPath, "helmfile", kfdTools.Common.Helmfile.Version, "helmfile")
	kappPath := path.Join(binPath, "kapp", kfdTools.Common.Kapp.Version, "kapp")

	// Resolve the IaC binary with provider-overrides-common semantics: OpenTofu (tools.eks on new
	// distros, tools.common on older ones) when pinned, otherwise the deprecated terraform tool for
	// distributions that predate OpenTofu.
	var terraformPath string

	if openTofuVersion := distribution.EffectiveOpenTofuVersion(kfdTools); openTofuVersion != "" {
		terraformPath = path.Join(binPath, "opentofu", openTofuVersion, "tofu")
	} else {
		terraformPath = path.Join(binPath, "terraform", kfdTools.Common.Terraform.Version, "terraform")
	}

	planPath := path.Join(basePath, "terraform", "plan")
	logsPath := path.Join(basePath, "terraform", "logs")
	outputsPath := path.Join(basePath, "terraform", "outputs")
	secretsPath := path.Join(basePath, "terraform", "secrets")

	return &OperationPhase{
		Path:                 basePath,
		TerraformPath:        terraformPath,
		KustomizePath:        kustomizePath,
		KubectlPath:          kubectlPath,
		TerraformPlanPath:    planPath,
		TerraformLogsPath:    logsPath,
		TerraformOutputsPath: outputsPath,
		TerraformSecretsPath: secretsPath,
		binPath:              binPath,
		YqPath:               yqPath,
		HelmPath:             helmPath,
		HelmfilePath:         helmfilePath,
		KappPath:             kappPath,
		FuryagentPath:        furyagentPath,
	}
}

// CreateRootFolder is the first step of each phase, so it also reports the phase to the terminal.
func (op *OperationPhase) CreateRootFolder() error {
	name := filepath.Base(op.Path)
	if name == "upgrades" {
		// The pre-upgrade phase works in the upgrades folder.
		name = OperationPhasePreUpgrade
	}

	statusx.Phase(name)

	if _, err := os.Stat(op.Path); !os.IsNotExist(err) {
		return nil
	}

	err := os.MkdirAll(op.Path, iox.FullPermAccess)
	if err != nil {
		return fmt.Errorf("error creating folder %s: %w", op.Path, err)
	}

	return nil
}

func (op *OperationPhase) CreateTerraformFolderStructure() error {
	for _, dir := range []string{
		op.TerraformPlanPath,
		op.TerraformLogsPath,
		op.TerraformSecretsPath,
		op.TerraformOutputsPath,
	} {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			if err := os.Mkdir(dir, iox.FullPermAccess); err != nil {
				return fmt.Errorf("error creating folder %s: %w", dir, err)
			}
		}
	}

	return nil
}

func (*OperationPhase) CopyFromTemplate(
	cfg templatex.Config,
	prefix,
	sourcePath,
	targetPath,
	furyctlConfPath string,
) error {
	outYaml, err := yamlx.MarshalV2(cfg)
	if err != nil {
		return fmt.Errorf("error marshaling template config: %w", err)
	}

	outDirPath, err := os.MkdirTemp("", fmt.Sprintf("furyctl-%s-", prefix))
	if err != nil {
		return fmt.Errorf("error creating temp dir: %w", err)
	}

	defer os.RemoveAll(outDirPath)

	confPath := filepath.Join(outDirPath, "config.yaml")

	logrus.Debugf("%s configuration file path %s", prefix, confPath)

	if err = os.WriteFile(confPath, outYaml, iox.FullRWPermAccess); err != nil {
		return fmt.Errorf("error writing config file: %w", err)
	}

	templateModel, err := templatex.NewTemplateModel(
		sourcePath,
		targetPath,
		confPath,
		outDirPath,
		furyctlConfPath,
		".tpl",
		false,
		false,
	)
	if err != nil {
		return fmt.Errorf("error creating template model: %w", err)
	}

	err = templateModel.Generate()
	if err != nil {
		return fmt.Errorf("error generating from template files: %w", err)
	}

	return nil
}

func (op *OperationPhase) CopyPathsToConfig(cfg *templatex.Config) {
	cfg.Data["paths"] = map[any]any{
		"helm":            op.HelmPath,
		"helmfile":        op.HelmfilePath,
		"kubectl":         op.KubectlPath,
		"kustomize":       op.KustomizePath,
		"terraform":       op.TerraformPath,
		"vendorPath":      path.Join(op.Path, "..", "vendor"),
		"yq":              op.YqPath,
		"kapp":            op.KappPath,
		"ansiblePlaybook": op.AnsiblePlaybookCmd(),
	}
}

// CopyKFDToConfig exposes the distribution's kfd.yaml (distribution and module versions) to the
// templates as `.kfd`.
func (*OperationPhase) CopyKFDToConfig(cfg *templatex.Config, distroPath string) error {
	kfd, err := distribution.KFDData(distroPath)
	if err != nil {
		return fmt.Errorf("error reading kfd for templates: %w", err)
	}

	cfg.Data["kfd"] = kfd

	return nil
}

// AnsiblePlaybookCmd returns the command templated scripts (upgrade paths) must use to run
// ansible-playbook. When ansible is host (not pinned) it is the bare `ansible-playbook`, preserving
// existing behaviour; when mise-managed it is the venv python + entrypoint with the collections path, so
// scripts keep working without ansible on the host PATH.
func (op *OperationPhase) AnsiblePlaybookCmd() string {
	if op.AnsiblePythonPath == "" {
		return "ansible-playbook"
	}

	return fmt.Sprintf(
		"ANSIBLE_COLLECTIONS_PATH=%q %q %q",
		op.AnsibleCollectionsPath, op.AnsiblePythonPath, op.AnsiblePlaybookPath,
	)
}

func (op *OperationPhase) Self() *OperationPhase {
	return op
}

func (*OperationPhase) CreateFuryctlMerger(
	distroPath string,
	furyctlConfPath string,
	apiVersion string,
	kind string,
) (*merge.Merger, error) {
	defaultsFilePath := path.Join(distroPath, "defaults", fmt.Sprintf("%s-%s.yaml", kind, apiVersion))

	defaultsFile, err := yamlx.FromFileV2[map[any]any](defaultsFilePath)
	if err != nil {
		return &merge.Merger{}, fmt.Errorf("%s - %w", defaultsFilePath, err)
	}

	furyctlConf, err := yamlx.FromFileV2[map[any]any](furyctlConfPath)
	if err != nil {
		return &merge.Merger{}, fmt.Errorf("%s - %w", furyctlConfPath, err)
	}

	merger := merge.NewMerger(
		merge.NewDefaultModel(defaultsFile, ".data"),
		merge.NewDefaultModel(furyctlConf, ".spec.distribution"),
	)

	_, err = merger.Merge()
	if err != nil {
		return nil, fmt.Errorf("error merging furyctl config: %w", err)
	}

	reverseMerger := merge.NewMerger(
		*merger.GetCustom(),
		*merger.GetBase(),
	)

	_, err = reverseMerger.Merge()
	if err != nil {
		return nil, fmt.Errorf("error merging furyctl config: %w", err)
	}

	return reverseMerger, nil
}

// AssertPhaseDiffs checks that the changelog has no changes to phases that the current run does not apply,
// either because --phase selects a single phase or because --start-from skips the phases before it.
func AssertPhaseDiffs(d r3diff.Changelog, currentPhase, startFrom string, supportedPhases []string) error {
	if currentPhase != OperationPhaseAll {
		if changes := changesToPhases(d, lo.Without(supportedPhases, currentPhase)); len(changes) > 0 {
			logrus.Debugf("unsupported changes to other phases: %s", changes)

			return ErrChangesToOtherPhases
		}
	}

	if startFrom != OperationPhaseAll {
		if changes := changesToPhases(d, skippedPhases(startFrom, supportedPhases)); len(changes) > 0 {
			logrus.Debugf("unsupported changes to skipped phases: %s", changes)

			return ErrChangesToSkippedPhases
		}
	}

	return nil
}

// PhasesToRun returns the main phases that an apply runs, in order: the phase of --phase alone,
// or the supported phases without the phases that --start-from skips.
func PhasesToRun(supported []string, phase, startFrom string) []string {
	if phase != OperationPhaseAll {
		return []string{phase}
	}

	return supported[len(skippedPhases(startFrom, supported)):]
}

// PhasesToDelete returns the main phases that a delete runs, in order: the phase of --phase alone,
// or the supported phases without the plugins phase, the last phase first.
func PhasesToDelete(supported []string, phase string) []string {
	if phase != OperationPhaseAll {
		return []string{phase}
	}

	phases := lo.Without(supported, OperationPhasePlugins)
	slices.Reverse(phases)

	return phases
}

// skippedPhases returns the supported phases that a run with --start-from does not apply.
func skippedPhases(startFrom string, supportedPhases []string) []string {
	mainPhase := strings.TrimPrefix(strings.TrimPrefix(startFrom, "pre-"), "post-")

	idx := slices.Index(supportedPhases, mainPhase)
	if idx < 0 {
		return nil
	}

	// Starting from a post sub-phase also skips the phase it belongs to.
	if strings.HasPrefix(startFrom, "post-") {
		idx++
	}

	return supportedPhases[:idx]
}

// changesToPhases returns the paths in the changelog that belong to one of the given phases.
func changesToPhases(d r3diff.Changelog, phases []string) []string {
	changes := make([]string, 0)

	prefixes := lo.Map(phases, func(s string, _ int) string {
		return fmt.Sprintf(".spec.%s.", s)
	})

	for _, dfs := range d {
		joinedPath := "." + strings.Join(dfs.Path, ".")

		if slices.ContainsFunc(prefixes, func(s string) bool {
			return strings.HasPrefix(joinedPath, s)
		}) {
			changes = append(changes, joinedPath)
		}
	}

	return changes
}
