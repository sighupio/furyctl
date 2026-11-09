# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## Breaking Changes 💔

### All kinds

- [[#818](https://github.com/sighupio/furyctl/pull/818)] `furyctl diff` has a new output: a CONFIG table with one row for each changed field, with secrets hidden, and a RESOURCES section with the objects an apply would create, update or delete in the cluster. Scripts that parse the old `.path: old -> new` lines must be changed. To get the resources, `furyctl diff` now works like `furyctl apply --dry-run`: it takes the lock of apply, downloads the dependencies and connects to the nodes, so it is slower than before. Use the new `--config-only` flag to print only the CONFIG table, without the lock, the downloads or the dry run.

## Bug fixes 🐞

### All kinds

- [[#818](https://github.com/sighupio/furyctl/pull/818)] `furyctl diff` now creates the folder of the cluster when the `--outdir` folder has none. A new `--outdir` still needs the binaries of an earlier apply, for example with `--bin-path`.
