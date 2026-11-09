# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## Breaking Changes 💔

### All kinds

- [[#818](https://github.com/sighupio/furyctl/pull/818)] `furyctl diff` has a new output: a CONFIG table with one row for each changed field, with secrets hidden, and a RESOURCES section with the objects an apply would create, update or delete in the cluster. Scripts that parse the old `.path: old -> new` lines must be changed. To get the resources, `furyctl diff` now works like `furyctl apply --dry-run`: it takes the lock of apply, downloads the dependencies and connects to the nodes, so it is slower than before. Use the new `--config-only` flag to print only the CONFIG table, without the lock, the downloads or the dry run.

## Bug fixes 🐞

### All kinds

- [[#818](https://github.com/sighupio/furyctl/pull/818)] `furyctl diff` now creates the folder of the cluster when the `--outdir` folder has none. A new `--outdir` still needs the binaries of an earlier apply, for example with `--bin-path`.

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
- [[#843](https://github.com/sighupio/furyctl/pull/843)] `spec.infrastructure.nodes[].storage.files` can now use `contents.local` and `append[].local`. The path is relative to the folder of `furyctl.yaml`, and the file must be inside that folder. Before, the validation accepted these fields, but `apply` failed.
- [[#845](https://github.com/sighupio/furyctl/pull/845)] `apply` no longer treats an existing cluster as a first install when no control plane host answers over SSH. If the Kubernetes API of the cluster from an earlier `apply` answers, furyctl now stops with an error. Before, it skipped the upgrade detection and the checks of the configuration changes. `apply --upgrade` now also stops when it finds no cluster, and a crash of Ansible in the preflight check stops the run.
