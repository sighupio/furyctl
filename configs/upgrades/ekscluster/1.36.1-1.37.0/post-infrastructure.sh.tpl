#!/usr/bin/env sh

set -e

kubectlbin="{{ .paths.kubectl }}"

# installer-eks v4.0.0 replaces the VPN instances, so the VPN client loses the connection and takes
# about two minutes to reconnect on its own. furyctl saves the upgrade state in the cluster right
# after this script, through the VPN, so wait until the cluster API answers again.
# The wait lasts at most 10 minutes. If the VPN does not come back, connect it again and run the same
# furyctl command, which resumes the upgrade.

attempts=60

while ! "$kubectlbin" get --raw=/readyz --request-timeout=5s >/dev/null 2>&1; do
  if [ "$attempts" -eq 60 ]; then
    echo "Waiting for the cluster API to answer through the VPN, the VPN client reconnects on its own once the VPN instances are replaced..."
  fi

  attempts=$((attempts - 1))

  if [ "$attempts" -le 0 ]; then
    echo "error: the cluster API did not answer through the VPN in 10 minutes, connect the VPN again and run the same furyctl command" >&2
    exit 1
  fi

  sleep 10
done

echo "The cluster API answers"
