#!/usr/bin/env bash
# Opt-in live bridge and nftables qualification inside isolated user namespaces.
set -euo pipefail
if [[ ${K8LABS_NETWORK_LIVE:-0} != 1 ]]; then
	printf '%s\n' 'Set K8LABS_NETWORK_LIVE=1 to run disposable network qualification.' >&2
	exit 2
fi
repo=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
for tool in go ip nft unshare; do command -v "${tool}" >/dev/null; done
parent_netns=$(readlink /proc/self/ns/net)
export K8LABS_NETWORK_PARENT_NETNS="${parent_netns}"
# Positional arguments are expanded by the isolated shell.
# shellcheck disable=SC2016
exec unshare -Urnm bash -c '
  set -euo pipefail
  mount -t sysfs sysfs /sys
  if [[ $(readlink /proc/self/ns/net) == "${K8LABS_NETWORK_PARENT_NETNS}" ]]; then
    printf "%s\n" "Refusing to run live network qualification outside an isolated namespace" >&2
    exit 2
  fi
  cd "$1"
  K8LABS_NETWORK_LIVE=1 exec go test -count=1 -run ^TestLiveNetworkManager$ -v ./tests/livenetwork
' _ "${repo}"
