# furyctl release vTBD

Welcome to the latest release of `furyctl` maintained by SIGHUP by ReeVo team.

## New features 🌟

### EKSCluster

- [[#TBD](https://github.com/sighupio/furyctl/pull/TBD)] With a distribution that no longer ships furyagent, furyctl manages the VPN PKI in the VPN bucket and writes the client profiles itself. The new commands `create vpn-client`, `delete vpn-client`, `get vpn-clients` and `renew vpn-server-certificate` replace `furyagent configure openvpn-client`, and `apply` warns when the VPN server certificate expires within 30 days. With older distributions furyctl keeps using furyagent.
- [[#TBD](https://github.com/sighupio/furyctl/pull/TBD)] The upgrade paths `1.36.0-1.37.0` and `1.36.1-1.37.0` remove furyagent before the infrastructure phase, deleting its IAM user after a backup of the infrastructure state, and wait for the VPN client to reconnect to the new VPN instances before going on.
