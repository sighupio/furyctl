# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.


## New features 🌟

### EKSCluster

- [[#840](https://github.com/sighupio/furyctl/pull/840)] With a distribution that no longer ships furyagent, furyctl manages the VPN PKI in the VPN bucket and writes the client profiles itself. The new commands `create vpn-client`, `delete vpn-client`, `get vpn-clients` and `renew vpn-server-certificate` replace `furyagent configure openvpn-client`, and `apply` warns when the VPN server certificate expires within 30 days. With older distributions furyctl keeps using furyagent.

## Bug fixes 🐞

### Immutable

- [[#838](https://github.com/sighupio/furyctl/pull/838)] `apply` no longer downloads the Flatcar boot files and the sysext packages when every node is installed and no node must boot. Before, the first `apply` after an upgrade downloaded the files of the new Flatcar version (about 1 GB), and each other `apply` needed access to the download URLs to check the files.
