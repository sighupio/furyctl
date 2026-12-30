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

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/config"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/distribution"
	"github.com/sighupio/furyctl/internal/state"
	"github.com/sighupio/furyctl/internal/tool/helmfile"
	"github.com/sighupio/furyctl/internal/tool/mise"
	"github.com/sighupio/furyctl/internal/tool/shell"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	iox "github.com/sighupio/furyctl/internal/x/io"
	osx "github.com/sighupio/furyctl/internal/x/os"
	templatex "github.com/sighupio/furyctl/pkg/template"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

var (
	errPruneAbortedByUser = errors.New("operation aborted by user")
	errRemovalRefused     = errors.New("an apply with these flags would save the configuration without deleting the " +
		"plugins removed from furyctl.yaml: put them back and remove them in a later apply, or use --keep-orphan-plugins")
	errRemovedDynamic = errors.New("furyctl cannot delete a plugin whose stored name or namespace is a dynamic value, " +
		"because it does not know the value of the last apply: delete it by hand if it is not used, and use " +
		"--keep-orphan-plugins")
	errOtherCluster = errors.New("furyctl does not delete the removed plugins, because the metadata.name of " +
		"furyctl.yaml is not the one of the last apply: check that this is the right cluster, and use " +
		"--keep-orphan-plugins if you changed the name")
)

type Plugins struct {
	*cluster.OperationPhase

	// True when the last Exec applied plugins.
	applied bool

	helmfileRunner *helmfile.Runner
	shellRunner    *shell.Runner
	dryRun         bool
	kfd            config.KFD
	kind           string
	paths          cluster.CreatorPaths
	stateStore     state.Storer
	keepOrphans    bool
	force          bool
	// The removed plugins to delete, already checked and confirmed.
	orphans []pluginItem
	// Set by the first check: a run that finds staged workers calls CheckRemoved twice.
	orphansChecked bool
	// The stored metadata.name, only when furyctl.yaml has a different one.
	otherCluster string
}

func NewPlugins(
	paths cluster.CreatorPaths,
	kfdManifest config.KFD,
	kind string,
	dryRun bool,
	stateStore state.Storer,
	keepOrphans,
	force bool,
) *Plugins {
	phaseOp := cluster.NewOperationPhase(
		path.Join(paths.WorkDir, cluster.OperationPhasePlugins),
		kfdManifest.Tools,
		paths.BinPath,
	)

	return &Plugins{
		OperationPhase: phaseOp,
		dryRun:         dryRun,
		kind:           kind,
		helmfileRunner: helmfile.NewRunner(
			execx.NewStdExecutor(),
			helmfile.Paths{
				Helmfile:   phaseOp.HelmfilePath,
				WorkDir:    phaseOp.Path,
				PluginsDir: mise.HelmPluginsDir(paths.BinPath),
			},
		),
		shellRunner: shell.NewRunner(
			execx.NewStdExecutor(),
			shell.Paths{
				Shell:   "sh",
				WorkDir: phaseOp.Path,
			},
		),
		kfd:         kfdManifest,
		paths:       paths,
		stateStore:  stateStore,
		keepOrphans: keepOrphans,
		force:       force,
	}
}

// Applied reports whether the last Exec applied plugins.
func (p *Plugins) Applied() bool {
	return p.applied
}

func (p *Plugins) Exec() error {
	logrus.Info("Applying plugins...")

	p.applied = false

	if err := p.CreateRootFolder(); err != nil {
		return fmt.Errorf("error creating plugins phase folder: %w", err)
	}

	specPlugins, hasPlugins, err := p.renderTemplates()
	if err != nil {
		return err
	}

	// Delete first: helm uninstall deletes by name, so after the apply it would also delete the objects that a new
	// plugin took over from the removed release.
	if err := p.prune(); err != nil {
		return err
	}

	if !hasPlugins {
		logrus.Info("No plugins to apply as spec.plugins is not defined")

		return nil
	}

	p.applied = pluginsApplied(specPlugins)

	if p.dryRun {
		logrus.Info("Plugins applied successfully (dry-run mode)")

		return nil
	}

	if err := p.applyPlugins(specPlugins); err != nil {
		return err
	}

	logrus.Info("Plugins applied successfully")

	return nil
}

// CheckRemoved checks and asks about the plugins removed from spec.plugins. The creators call it before the first
// phase, so a "no" or a failed check leaves the cluster unchanged. It refuses the removal when the run saves the
// configuration without the plugins phase, or before it: savesEarly says that a run of all the phases does so. It reads
// the stored configuration also when the preflight found no change: the preflight can continue after a failed read.
//
//nolint:revive // clusterExists and savesEarly are facts of the run.
func (p *Plugins) CheckRemoved(clusterExists bool, phase string, savesEarly bool) error {
	if !clusterExists || !distribution.HasFeature(p.kfd, distribution.FeaturePlugins) {
		return nil
	}

	return p.checkOrphans(phase == cluster.OperationPhasePlugins || (phase == cluster.OperationPhaseAll && !savesEarly))
}

// renderTemplates renders the plugins phase templates and returns spec.plugins of the merged configuration.
func (p *Plugins) renderTemplates() (map[any]any, bool, error) {
	furyctlMerger, err := p.CreateFuryctlMerger(
		p.paths.DistroPath,
		p.paths.ConfigPath,
		"kfd-v1alpha2",
		strings.ToLower(p.kind),
	)
	if err != nil {
		return nil, false, fmt.Errorf("error creating furyctl merger: %w", err)
	}

	mCfg, err := templatex.NewConfigWithoutData(furyctlMerger, []string{})
	if err != nil {
		return nil, false, fmt.Errorf("error creating template config: %w", err)
	}

	p.CopyPathsToConfig(&mCfg)

	if !distribution.HasFeature(p.kfd, distribution.FeatureKubeconfigInSchema) {
		mCfg.Data["paths"]["kubeconfig"] = os.Getenv("KUBECONFIG")
	}

	outYaml, err := yamlx.MarshalV2(mCfg)
	if err != nil {
		return nil, false, fmt.Errorf("error marshaling template config: %w", err)
	}

	outDirPath1, err := os.MkdirTemp("", "furyctl-plugins-")
	if err != nil {
		return nil, false, fmt.Errorf("error creating temp dir: %w", err)
	}

	// The commands that come next run for minutes. A signal skips a defer. On a dry run, the template
	// model writes tmpl-debug.log in this folder and tells the user its path.
	if !p.dryRun {
		osx.RegisterTempDir(outDirPath1)
	}

	confPath := filepath.Join(outDirPath1, "config.yaml")

	// The dry run keeps the folder for tmpl-debug.log, not the configuration file: it holds the secrets of the
	// configuration. The folder goes too when the template model wrote nothing in it.
	if p.dryRun {
		defer func() {
			_ = os.Remove(confPath)
			_ = os.Remove(outDirPath1)
		}()
	}

	logrus.Debugf("Plugins configuration file path %s", confPath)

	if err = os.WriteFile(confPath, outYaml, iox.FullRWPermAccess); err != nil {
		return nil, false, fmt.Errorf("error writing config file: %w", err)
	}

	templateModel, err := templatex.NewTemplateModel(
		path.Join(p.paths.DistroPath, "templates", cluster.OperationPhasePlugins),
		p.Path,
		confPath,
		outDirPath1,
		p.paths.ConfigPath,
		".tpl",
		false,
		p.dryRun,
	)
	if err != nil {
		return nil, false, fmt.Errorf("error creating template model: %w", err)
	}

	err = templateModel.Generate()
	if err != nil {
		return nil, false, fmt.Errorf("error generating from template files: %w", err)
	}

	specPlugins, hasPlugins := templateModel.Config.Data["spec"]["plugins"].(map[any]any)

	return specPlugins, hasPlugins, nil
}

// applyPlugins applies the helm releases with helmfile and the kustomize plugins with apply.sh, each only when
// spec.plugins lists at least one.
func (p *Plugins) applyPlugins(specPlugins map[any]any) error {
	specPluginsHelm, hasHelm := specPlugins["helm"].(map[any]any)
	releases, hasReleases := specPluginsHelm["releases"].([]any)
	kustomize, hasKustomize := specPlugins["kustomize"].([]any)

	if hasHelm && hasReleases && len(releases) > 0 {
		if err := p.helmfileRunner.Init(p.HelmPath); err != nil {
			return fmt.Errorf("error applying plugins with helmfile: %w", err)
		}

		if err := p.helmfileRunner.Apply(); err != nil {
			return fmt.Errorf("error applying plugins with helmfile: %w", err)
		}
	}

	if hasKustomize && len(kustomize) > 0 {
		if _, err := p.shellRunner.Run(path.Join(p.Path, "scripts", "apply.sh"), "false"); err != nil {
			return fmt.Errorf("error applying plugins with kustomize: %w", err)
		}
	}

	return nil
}

// pluginItem is one plugin of spec.plugins as the cluster knows it: a kapp app or a helm release.
type pluginItem struct {
	kind      string
	name      string
	namespace string
}

func (i pluginItem) String() string {
	if i.kind == "kustomize" {
		return i.name + " (kustomize)"
	}

	return fmt.Sprintf("%s (helm, namespace %s)", i.name, i.namespace)
}

// isDynamic reports whether the name or the namespace is an {env://} or {file://} reference.
func (i pluginItem) isDynamic() bool {
	return strings.Contains(i.name+i.namespace, "://")
}

// manualDelete tells how to delete the plugin by hand. A distribution without kapp applies the kustomize plugins with
// kubectl, so there no command knows their resources.
func (i pluginItem) manualDelete(kfd config.KFD) string {
	switch {
	case i.kind == "helm":
		return fmt.Sprintf("helm uninstall -n %s %s", i.namespace, i.name)

	case distribution.HasFeature(kfd, distribution.FeatureKappSupport):
		return "kapp delete -n kube-system -a kfd-plugin-" + i.name

	default:
		return i.String() + ": delete its resources with kubectl"
	}
}

func (i pluginItem) pruneArgs() []string {
	if i.kind == "kustomize" {
		return []string{"kustomize", i.name}
	}

	return []string{"helm", i.name, i.namespace}
}

type pluginsEntry struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
}

// pluginsConfig reads spec.plugins of a raw furyctl.yaml by name only: values, files and {env://} references
// are never resolved. The lint forbids nested structs, hence one named type per level.
type pluginsConfig struct {
	Metadata pluginsEntry `yaml:"metadata"`
	Spec     pluginsSpec  `yaml:"spec"`
}

type pluginsSpec struct {
	Plugins pluginsBlock `yaml:"plugins"`
}

type pluginsBlock struct {
	Kustomize []pluginsEntry `yaml:"kustomize"`
	Helm      pluginsHelm    `yaml:"helm"`
}

type pluginsHelm struct {
	Releases []pluginsEntry `yaml:"releases"`
}

// items lists the kustomize plugins and then the helm releases, the last one of each group first: the order to delete
// them, as delete.sh does. Helm repositories install nothing, so they are not items.
func (b pluginsBlock) items() []pluginItem {
	items := make([]pluginItem, 0, len(b.Kustomize)+len(b.Helm.Releases))

	for _, k := range slices.Backward(b.Kustomize) {
		items = append(items, pluginItem{kind: "kustomize", name: k.Name})
	}

	for _, r := range slices.Backward(b.Helm.Releases) {
		items = append(items, pluginItem{kind: "helm", name: r.Name, namespace: r.Namespace})
	}

	return items
}

// removedPlugins returns the items of the stored spec.plugins that the current one lacks. The Secret holds the file as
// it was applied, so an item is still there when the raw furyctl.yaml or the rendered spec.plugins, with its {env://}
// and {file://} values resolved, lists it. The stored configuration is the only record of what furyctl installed:
// nothing found live in the cluster is deleted.
func (p *Plugins) removedPlugins() ([]pluginItem, error) {
	stored, err := p.storedPlugins()
	if err != nil {
		return nil, err
	}

	var current pluginsConfig

	raw, err := os.ReadFile(p.paths.ConfigPath)
	if err == nil {
		err = yamlx.UnmarshalV2(raw, &current)
	}

	if err != nil {
		return nil, fmt.Errorf("error reading spec.plugins: %w", err)
	}

	if len(removedItems(stored.Spec.Plugins, current.Spec.Plugins.items())) == 0 {
		return nil, nil
	}

	// This also renders prune.sh, which the check runs before the plugins phase.
	rendered, _, err := p.renderTemplates()
	if err != nil {
		return nil, err
	}

	var applied pluginsBlock

	raw, err = yamlx.MarshalV2(rendered)
	if err == nil {
		err = yamlx.UnmarshalV2(raw, &applied)
	}

	if err != nil {
		return nil, fmt.Errorf("error reading the rendered spec.plugins: %w", err)
	}

	if stored.Metadata.Name != current.Metadata.Name {
		p.otherCluster = stored.Metadata.Name
	}

	return removedItems(stored.Spec.Plugins, append(current.Spec.Plugins.items(), applied.items()...)), nil
}

// storedPlugins reads the name of the cluster and spec.plugins of the configuration stored by the last apply. When the
// read fails, the run stops before it stores the new configuration over the only record of the removed plugins.
func (p *Plugins) storedPlugins() (pluginsConfig, error) {
	var stored pluginsConfig

	raw, err := p.stateStore.GetConfig()
	if err == nil {
		err = yamlx.UnmarshalV2(raw, &stored)
	}

	switch {
	case errors.Is(err, state.ErrConfigNotFound):
		logrus.Info("No previous configuration in the cluster, no plugin will be deleted")

		return pluginsConfig{}, nil

	case err != nil && (p.keepOrphans || p.dryRun):
		logrus.Warnf("Could not read the previous configuration from the cluster, no plugin will be deleted: %v", err)

		return pluginsConfig{}, nil

	case err != nil:
		return pluginsConfig{}, fmt.Errorf(
			"error looking for removed plugins, use --keep-orphan-plugins to skip this check: %w", err)
	}

	return stored, nil
}

// removedItems lists the items of stored that current lacks, in the order of items.
func removedItems(stored pluginsBlock, current []pluginItem) []pluginItem {
	removed := []pluginItem{}

	for _, item := range stored.items() {
		if !slices.Contains(current, item) {
			removed = append(removed, item)
		}
	}

	return removed
}

// checkOrphans warns about the plugins removed from spec.plugins and keeps in p.orphans the ones to delete before the
// apply: none on a dry run, with --keep-orphan-plugins, or when the distribution has no prune script.
func (p *Plugins) checkOrphans(canDelete bool) error {
	if p.orphansChecked {
		return nil
	}

	p.orphansChecked = true

	removed, err := p.removedPlugins()
	if err != nil || len(removed) == 0 {
		return err
	}

	list := make([]string, 0, len(removed))
	commands := make([]string, 0, len(removed))

	for _, item := range removed {
		list = append(list, "  - "+item.String())
		commands = append(commands, "  "+item.manualDelete(p.kfd))
	}

	if p.keepOrphans {
		warnList("--keep-orphan-plugins keeps these plugins in the cluster. After a successful apply, furyctl no longer "+
			"tracks them:", list)

		return nil
	}

	// The rendered prune.sh is not proof: the phase folder is never cleaned, so it survives a downgrade.
	// The nilerr lint reads a nil return after a failed Stat as a swallowed error, hence the named condition.
	_, statErr := os.Stat(path.Join(p.paths.DistroPath, "templates", "plugins", "scripts", "prune.sh.tpl"))
	hasPruneScript := statErr == nil

	switch {
	case !hasPruneScript:
		warnList("This distribution version cannot delete the plugins removed from furyctl.yaml. Delete them manually:",
			commands)

		return nil

	// Also on a dry run, because the apply would stop here.
	case p.otherCluster != "":
		return fmt.Errorf("%w. Last apply: %s. Removed plugins:\n%s", errOtherCluster, p.otherCluster,
			strings.Join(list, "\n"))

	case !canDelete:
		return fmt.Errorf("%w. Removed plugins:\n%s", errRemovalRefused, strings.Join(list, "\n"))

	case slices.ContainsFunc(removed, pluginItem.isDynamic):
		return fmt.Errorf("%w. Removed plugins:\n%s", errRemovedDynamic, strings.Join(list, "\n"))

	case p.dryRun:
		warnList("These plugins were removed from furyctl.yaml and would be deleted from the cluster (dry-run mode):", list)

		return nil
	}

	deleted := make([]string, 0, len(removed))

	for i, item := range removed {
		// The script lists the volumes that the delete takes with the plugin, one for each line.
		volumes, err := p.shellRunner.Stdout(p.pruneCommand(item, "--check")...)
		if err != nil {
			return fmt.Errorf(
				"error checking plugin %s, use --keep-orphan-plugins to keep the removed plugins: %w", item, err)
		}

		deleted = append(deleted, list[i])

		for volume := range strings.FieldsFuncSeq(volumes, func(r rune) bool { return r == '\n' }) {
			deleted = append(deleted, "    with its data: "+volume)
		}
	}

	// The question does not appear with --force.
	if p.force {
		warnList("These plugins were removed from furyctl.yaml and will be deleted from the cluster:", deleted)
	}

	confirmed, err := cluster.AskConfirmationWithMessage(p.force,
		"\nWARNING: these plugins were removed from furyctl.yaml and will be deleted from the cluster:\n"+
			strings.Join(deleted, "\n"))
	if err != nil {
		return fmt.Errorf("error while asking for confirmation: %w", err)
	}

	if !confirmed {
		return errPruneAbortedByUser
	}

	p.orphans = removed

	return nil
}

// warnList logs the header and then one warning per line: logrus quotes a message with newlines, so one warning
// would print a literal \n.
func warnList(header string, lines []string) {
	logrus.Warn(header)

	for _, line := range lines {
		logrus.Warn(line)
	}
}

// prune deletes the confirmed plugins. The script checks each one again before it deletes it.
func (p *Plugins) prune() error {
	for _, item := range p.orphans {
		logrus.Infof("Deleting plugin %s...", item)

		if _, err := p.shellRunner.Run(p.pruneCommand(item)...); err != nil {
			return fmt.Errorf("error deleting plugin %s: %w", item, err)
		}
	}

	p.orphans = nil

	return nil
}

// pruneCommand runs the distribution's prune.sh for one item, arguments passed one by one, never as a shell string. The
// flags go first: prune.sh does not read them after the plugin.
func (p *Plugins) pruneCommand(item pluginItem, flags ...string) []string {
	return slices.Concat([]string{path.Join(p.Path, "scripts", "prune.sh")}, flags, item.pruneArgs())
}

// pluginsApplied reports whether spec.plugins holds something to apply: a Helm release or a
// kustomize entry. Helm repositories alone apply nothing.
func pluginsApplied(specPlugins map[any]any) bool {
	if helm, ok := specPlugins["helm"].(map[any]any); ok {
		if releases, ok := helm["releases"].([]any); ok && len(releases) > 0 {
			return true
		}
	}

	kustomize, ok := specPlugins["kustomize"].([]any)

	return ok && len(kustomize) > 0
}
