# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## New features 🌟

### All kinds

- [[#837](https://github.com/sighupio/furyctl/pull/837)] For SD v1.35.2 and later, furyctl now downloads the distribution, the modules and the installers from `registry.sighup.io/sd`, the registry of the SD container images, and no longer from GitHub. For Immutable, the sysext packages and the Flatcar files also come from the registry. furyctl selects the source from the SD version: older SD versions still come from git. The tools do not change. When an artifact is not in the registry, furyctl stops with an error and does not try git.

  The new `--sources` flag (also `flags.global.sources` in `furyctl.yaml` and `FURYCTL_SOURCES`) is for the transition. Its default, `auto`, is the selection by SD version. `git` forces git and the download URLs, as in earlier releases, and `oci` forces the registry. If the machine that runs furyctl cannot reach `registry.sighup.io`, set `--sources=git`. A future release removes or changes the flag, when each supported minor version of SD has its releases in the registry.

## Bug fixes 🐞

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
