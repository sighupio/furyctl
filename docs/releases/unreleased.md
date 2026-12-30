# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## New features 🌟

### All kinds

- [[#837](https://github.com/sighupio/furyctl/pull/837)] For SD v1.35.2 and later, furyctl now downloads the distribution, the modules and the installers from `registry.sighup.io/sd`, the registry of the SD container images, and no longer from GitHub. For Immutable, the sysext packages and the Flatcar files also come from the registry. furyctl selects the source from the SD version: older SD versions still come from git. The tools do not change. When an artifact is not in the registry, furyctl stops with an error and does not try git.

  The new `--sources` flag (also `flags.global.sources` in `furyctl.yaml` and `FURYCTL_SOURCES`) is for the transition. Its default, `auto`, is the selection by SD version. `git` forces git and the download URLs, as in earlier releases, and `oci` forces the registry. If the machine that runs furyctl cannot reach `registry.sighup.io`, set `--sources=git`. A future release removes or changes the flag, when each supported minor version of SD has its releases in the registry.
- [[#839](https://github.com/sighupio/furyctl/pull/839)] The new `furyctl exec` command (alias `x`) runs a command with the same tools that furyctl uses first in `PATH`. For example: `furyctl x -- kubectl get nodes` will use the same `kubectl` binary as furyctl. The new `furyctl env` command prints the export lines to use the same tools in the current shell without repeating `furyctl x --` each time: `eval "$(furyctl env)"`.
- [[sighupio/distribution#622](https://github.com/sighupio/distribution/issues/622)] `furyctl apply` no longer deletes a resource when the API server refuses to update it, for example because of an invalid value or a change of an immutable field. Before, it always deleted the refused resources and created them again, also PVCs and CRDs with their data. Now it stops, keeps the resource and tells you how to continue. If the resource must be replaced, the new `--force replace-resources` option (also part of `--force all`) does what earlier versions did by default. This needs an SD version that supports it: with earlier versions, the behavior does not change.

### Immutable

- [[#837](https://github.com/sighupio/furyctl/pull/837)] The new `spec.infrastructure.upgradeFiles.source` option lets you choose how the nodes get the Flatcar update and the sysext packages during an upgrade. With `registry`, the default, the nodes pull them from the registry. With `furyctl`, furyctl downloads them and copies them to the nodes, for example when your registry mirror cannot hold them. The option needs an SD version that supports it.

## Bug fixes 🐞

### All kinds

- [[#846](https://github.com/sighupio/furyctl/pull/846)] The message about a newer furyctl release is now a warning that furyctl prints on stderr after the command ends. Before, it could appear in the middle of a command and break the live output, and it could corrupt output that other programs read, for example `get cluster-info --format json`.

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
- [[#843](https://github.com/sighupio/furyctl/pull/843)] `spec.infrastructure.nodes[].storage.files` can now use `contents.local` and `append[].local`. The path is relative to the folder of `furyctl.yaml`, and the file must be inside that folder. Before, the validation accepted these fields, but `apply` failed.
- [[#845](https://github.com/sighupio/furyctl/pull/845)] `apply` no longer treats an existing cluster as a first install when no control plane host answers over SSH. If the Kubernetes API of the cluster from an earlier `apply` answers, furyctl now stops with an error. Before, it skipped the upgrade detection and the checks of the configuration changes. `apply --upgrade` now also stops when it finds no cluster, and a crash of Ansible in the preflight check stops the run.
