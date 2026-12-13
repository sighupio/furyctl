# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## Bug fixes 🐞

### All kinds

- [[#836](https://github.com/sighupio/furyctl/pull/836)] `renew certificates` and `renew kubeconfigs` now support `--distro-patches`, and `distroPatches` in the `renew` section of the `flags` field. Without it, they stopped with a validation error when the configuration file used a value that only a patched schema allows.
