# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## New features 🌟

### All kinds

- [[#839](https://github.com/sighupio/furyctl/pull/839)] The new `furyctl exec` command (alias `x`) runs a command with the same tools that furyctl uses first in `PATH`. For example: `furyctl x -- kubectl get nodes` will use the same `kubectl` binary as furyctl. The new `furyctl env` command prints the export lines to use the same tools in the current shell without repeating `furyctl x --` each time: `eval "$(furyctl env)"`.

## Bug fixes 🐞

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
