# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## New features 🌟

### All kinds

- [[#837](https://github.com/sighupio/furyctl/pull/837)] For SD v1.35.2 and later, furyctl now downloads the distribution, the modules and the installers from `registry.sighup.io/sd`, the registry of the SD container images, and no longer from GitHub. For Immutable, the sysext packages and the Flatcar files also come from the registry. furyctl selects the source from the SD version: older SD versions still come from git. The tools do not change. When an artifact is not in the registry, furyctl stops with an error and does not try git.

  The new `--sources` flag (also `flags.global.sources` in `furyctl.yaml` and `FURYCTL_SOURCES`) is for the transition. Its default, `auto`, is the selection by SD version. `git` forces git and the download URLs, as in earlier releases, and `oci` forces the registry. If the machine that runs furyctl cannot reach `registry.sighup.io`, set `--sources=git`. A future release removes or changes the flag, when each supported minor version of SD has its releases in the registry.

### EKSCluster

- [[#840](https://github.com/sighupio/furyctl/pull/840)] With a distribution that no longer ships furyagent, furyctl manages the VPN PKI in the VPN bucket and writes the client profiles itself. The new commands `create vpn-client`, `delete vpn-client`, `get vpn-clients` and `renew vpn-server-certificate` replace `furyagent configure openvpn-client`, and `apply` warns when the VPN server certificate expires within 30 days. With older distributions furyctl keeps using furyagent.
- [[#847](https://github.com/sighupio/furyctl/pull/847)] The same VPN commands also work for a cluster made with the installer-eks modules without SD, where furyctl only manages the VPN and its certificates. Give them `--bucket` with the `vpn_bucket_name` output of the `vpn` module and `--region` with the region of the cluster, and furyctl reads no `furyctl.yaml`. `create vpn-client` also needs `--server` with the public IP of each VPN instance, for example `furyctl create vpn-client alice --bucket <vpn_bucket_name> --region eu-west-1 --server <vpn_ip>`. `create vpn-client --bucket` needs AWS CLI 2.17.34 or later. On a new cluster the first profile also creates the PKI, and the VPN instances use it within 5 minutes.

### Immutable

- [[#837](https://github.com/sighupio/furyctl/pull/837)] The new `spec.infrastructure.upgradeFiles.source` option lets you choose how the nodes get the Flatcar update and the sysext packages during an upgrade. With `registry`, the default, the nodes pull them from the registry. With `furyctl`, furyctl downloads them and copies them to the nodes, for example when your registry mirror cannot hold them. The option needs an SD version that supports it.

## Bug fixes 🐞

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
- [[#843](https://github.com/sighupio/furyctl/pull/843)] `spec.infrastructure.nodes[].storage.files` can now use `contents.local` and `append[].local`. The path is relative to the folder of `furyctl.yaml`, and the file must be inside that folder. Before, the validation accepted these fields, but `apply` failed.
- [[#845](https://github.com/sighupio/furyctl/pull/845)] `apply` no longer treats an existing cluster as a first install when no control plane host answers over SSH. If the Kubernetes API of the cluster from an earlier `apply` answers, furyctl now stops with an error. Before, it skipped the upgrade detection and the checks of the configuration changes. `apply --upgrade` now also stops when it finds no cluster, and a crash of Ansible in the preflight check stops the run.
