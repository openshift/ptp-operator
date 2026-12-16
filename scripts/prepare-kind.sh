#!/bin/bash
set -x
set -euo pipefail

kubectl label node kind-netdevsim-control-plane node-role.kubernetes.io/control-plane=true --overwrite
kubectl label node kind-netdevsim-worker  node-role.kubernetes.io/master= --overwrite
kubectl label node kind-netdevsim-worker2 node-role.kubernetes.io/master= --overwrite
kubectl label node kind-netdevsim-worker3 node-role.kubernetes.io/master= --overwrite

kubectl label node kind-netdevsim-worker node-role.kubernetes.io/worker= --overwrite
kubectl label node kind-netdevsim-worker2 node-role.kubernetes.io/worker= --overwrite
kubectl label node kind-netdevsim-worker3 node-role.kubernetes.io/worker= --overwrite

# Required by config/samples/ptp_v1_ptpoperatorconfig.yaml daemonNodeSelector.
kubectl label node kind-netdevsim-worker feature.node.kubernetes.io/ptp-capable=yes --overwrite
kubectl label node kind-netdevsim-worker2 feature.node.kubernetes.io/ptp-capable=yes --overwrite
kubectl label node kind-netdevsim-worker3 feature.node.kubernetes.io/ptp-capable=yes --overwrite

# Podman mounts sysfs read-only inside Kind node containers even though the
# nodes run privileged. Pods inheriting that /sys cannot write netdevsim
# mock-PHC attributes (extts_enable, extts_delay_ms), so the PHC PPS
# loss/delay conformance tests fail with EROFS. Remount /sys read-write in
# each node container (a no-op when the runtime already mounts it writable).
runtime_exec() {
	local name=$1
	shift
	if podman inspect "$name" &>/dev/null; then
		podman exec "$name" "$@"
	elif docker inspect "$name" &>/dev/null; then
		docker exec "$name" "$@"
	else
		echo "Error: Kind node container '$name' not found" >&2
		return 1
	fi
}

for node in kind-netdevsim-worker kind-netdevsim-worker2 kind-netdevsim-worker3; do
	runtime_exec "$node" mount -o remount,rw /sys
done
