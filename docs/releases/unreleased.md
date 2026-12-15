# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## Bug fixes 🐞

### Immutable

- [[#TBD](https://github.com/sighupio/furyctl/pull/TBD)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, each `apply` downloaded them again (about 1 GB) and did not use them.
