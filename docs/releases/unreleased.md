# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## Bug fixes 🐞

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
- [[#843](https://github.com/sighupio/furyctl/pull/843)] `spec.infrastructure.nodes[].storage.files` can now use `contents.local` and `append[].local`. The path is relative to the folder of `furyctl.yaml`, and the file must be inside that folder. Before, the validation accepted these fields, but `apply` failed.
- [[#845](https://github.com/sighupio/furyctl/pull/845)] `apply` no longer treats an existing cluster as a first install when no control plane host answers over SSH. If the Kubernetes API of the cluster from an earlier `apply` answers, furyctl now stops with an error. Before, it skipped the upgrade detection and the checks of the configuration changes. `apply --upgrade` now also stops when it finds no cluster, and a crash of Ansible in the preflight check stops the run.
