#!/usr/bin/env bash
#
# run-profile-vm.sh — run the phased profiling procedure end-to-end inside a
# disposable QEMU/KVM VM. ZERO risk to the host: everything privileged
# (netdevsim DKMS, kind, podman) happens in a throwaway ubuntu-24.04 guest.
# The host only runs qemu as your user (no sudo, no libvirtd, no host modules).
#
# Scenario is chosen by PTP_TEST_MODE (oc | bc | tgm; default oc) and passed to
# run-profile.sh inside the VM.
#
# Flow: download ubuntu cloud image (cached) -> boot a rootless user-net VM ->
# rsync this ptp-operator checkout (and, if SRC_DAEMON is set, a local
# linuxptp-daemon checkout) in -> run the CI-style bootstrap + pprof build +
# deploy + profiling inside -> copy the pprof bundle back to the host -> power
# off and delete the VM.
#
# Requirements (all present, no sudo): qemu-system-x86_64, /dev/kvm (r/w),
# genisoimage, ssh/scp/rsync, curl, flock. ~5GB disk + the run's image pulls.
#
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# --- config (override via env) ----------------------------------------------
SRC_OPERATOR="$(cd "${HERE}/../../.." && pwd)"   # this repo
# Optional local linuxptp-daemon checkout to build the daemon + cloud-event-proxy
# images from. Empty (default) builds them from linuxptp-daemon main.
SRC_DAEMON="${SRC_DAEMON:-}"
WORKDIR="${PTP_VM_WORKDIR:-$HOME/.cache/ptp-profiling-vm}"
# Absolute, so the overlay's backing-file path and the ssh identity path below
# work for a relative PTP_VM_WORKDIR.
mkdir -p "${WORKDIR}" && WORKDIR="$(cd "${WORKDIR}" && pwd)"
OUTDIR="${OUTDIR:-${SRC_OPERATOR}/.local-runs/profiling}"
IMG_URL="${IMG_URL:-https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img}"
VM_CPUS="${VM_CPUS:-8}"
VM_MEM="${VM_MEM:-16384}"          # MiB
VM_DISK="${VM_DISK:-60G}"
SSH_PORT="${SSH_PORT:-2222}"
KEEP_VM="${KEEP_VM:-false}"        # --keep leaves the VM running for debugging
# SKIP_PROFILE=1 deploys the cluster but skips run-profile.sh.
# Pair with --keep to iterate on the deployed cluster (e.g. the ptp-configure tool).
SKIP_PROFILE="${SKIP_PROFILE:-}"

# Phased profiling knobs forwarded into the VM (see hack/profiling/README.md).
# Observation only (how long/often we watch); the operator runs with production
# config — there are deliberately NO load-cranking knobs.
export PROFILE_SECONDS="${PROFILE_SECONDS:-120}"
export CAP_INTERVAL="${CAP_INTERVAL:-30}"
export LOCK_TIMEOUT="${LOCK_TIMEOUT:-600}"
export CAPTURE_SECONDS="${CAPTURE_SECONDS:-600}"
# Scenario selection (the test suite deploys GM + clock-under-test).
export PTP_TEST_MODE="${PTP_TEST_MODE:-oc}"

while [[ "${1:-}" == --* ]]; do
  case "$1" in
    --keep) KEEP_VM=true; shift ;;
    *) echo "unknown flag: $1" >&2; exit 1 ;;
  esac
done

log() { echo -e "\n==== [vm-runner] $* ===="; }
# Shared options; ssh takes -p for the port, scp takes -P.
SSH_BASE=(-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
          -o ConnectTimeout=5 -o LogLevel=ERROR -i "${WORKDIR}/id")
ssh_vm()  { ssh "${SSH_BASE[@]}" -p "${SSH_PORT}" ubuntu@127.0.0.1 "$@"; }
scp_from(){ scp "${SSH_BASE[@]}" -P "${SSH_PORT}" "ubuntu@127.0.0.1:$1" "$2"; }
scp_to()  { scp "${SSH_BASE[@]}" -P "${SSH_PORT}" "$1" "ubuntu@127.0.0.1:$2"; }

[ -r /dev/kvm ] && [ -w /dev/kvm ] || { echo "ERROR: /dev/kvm not usable" >&2; exit 1; }
if [ -n "${SRC_DAEMON}" ]; then
  [ -d "${SRC_DAEMON}/addons" ] || { echo "ERROR: SRC_DAEMON=${SRC_DAEMON} is not a linuxptp-daemon checkout" >&2; exit 1; }
  SRC_DAEMON="$(cd "${SRC_DAEMON}" && pwd)"
fi
mkdir -p "${OUTDIR}"

# Take exclusive ownership of WORKDIR before touching anything in it: another
# invocation may be running, or a --keep VM may still be using its disk. Either
# way, refuse and leave WORKDIR as it is (use a different PTP_VM_WORKDIR).
exec 9>"${WORKDIR}/.lock"
flock -n 9 || { echo "ERROR: ${WORKDIR} is in use by another run (set PTP_VM_WORKDIR)" >&2; exit 1; }
if [ -f "${WORKDIR}/vm.pid" ] && kill -0 "$(cat "${WORKDIR}/vm.pid")" 2>/dev/null; then
  echo "ERROR: a VM from ${WORKDIR} is still running (pid $(cat "${WORKDIR}/vm.pid"), a --keep run?);" \
       "stop it or set PTP_VM_WORKDIR" >&2
  exit 1
fi

# Only shut down a VM this invocation launched: if qemu failed to start (e.g.
# SSH_PORT already taken), ssh on that port would reach some other VM.
VM_LAUNCHED=false
CAPTURE_DONE=""      # set once the in-VM run has produced a bundle
BUNDLE_COPIED=false
cleanup() {
  local rc=$?
  if [[ "${VM_LAUNCHED}" == true ]]; then
    if [[ "${KEEP_VM}" == true ]]; then
      log "Leaving VM running (--keep). SSH: ssh ${SSH_BASE[*]} -p ${SSH_PORT} ubuntu@127.0.0.1"
      return
    fi
    if [[ "${BUNDLE_COPIED}" != true ]] && [[ -n "${CAPTURE_DONE}" ]]; then
      log "Bundle copy failed; leaving the VM running so the results aren't lost"
      echo "  Retry: scp ${SSH_BASE[*]} -P ${SSH_PORT} ubuntu@127.0.0.1:/home/ubuntu/pprof-out.tgz <dest>"
      echo "  Then stop it: kill \$(cat ${WORKDIR}/vm.pid)"
      return
    fi
    log "Shutting down + deleting VM"
    ssh_vm "sudo poweroff" >/dev/null 2>&1 || true
    sleep 5
    # qemu removes its pidfile on a clean poweroff
    [ -f "${WORKDIR}/vm.pid" ] && kill "$(cat "${WORKDIR}/vm.pid")" 2>/dev/null || true
  fi
  rm -f "${WORKDIR}/overlay.qcow2" "${WORKDIR}/seed.iso" "${WORKDIR}/vm.pid"
  exit $rc
}
trap cleanup EXIT

# --- base image (cached) ----------------------------------------------------
if [ ! -s "${WORKDIR}/base.img" ]; then
  log "Downloading ubuntu-24.04 cloud image (one-time, cached)"
  curl -fSL --retry 5 -o "${WORKDIR}/base.img.tmp" "${IMG_URL}"
  mv "${WORKDIR}/base.img.tmp" "${WORKDIR}/base.img"
fi

log "Creating disk overlay + cloud-init seed"
qemu-img create -f qcow2 -F qcow2 -b "${WORKDIR}/base.img" "${WORKDIR}/overlay.qcow2" >/dev/null
qemu-img resize "${WORKDIR}/overlay.qcow2" "${VM_DISK}" >/dev/null
[ -f "${WORKDIR}/id" ] || ssh-keygen -t ed25519 -N "" -f "${WORKDIR}/id" >/dev/null
PUBKEY="$(cat "${WORKDIR}/id.pub")"
cat > "${WORKDIR}/user-data" <<EOF
#cloud-config
ssh_pwauth: false
ssh_authorized_keys:
  - ${PUBKEY}
EOF
cat > "${WORKDIR}/meta-data" <<EOF
instance-id: ptp-prof-$$
local-hostname: ptp-prof
EOF
genisoimage -quiet -output "${WORKDIR}/seed.iso" -volid cidata -joliet -rock \
  "${WORKDIR}/user-data" "${WORKDIR}/meta-data"

log "Booting VM (${VM_CPUS} vCPU, ${VM_MEM} MiB, ssh on 127.0.0.1:${SSH_PORT})"
qemu-system-x86_64 \
  -name ptp-profiling-vm -machine accel=kvm -cpu host \
  -smp "${VM_CPUS}" -m "${VM_MEM}" \
  -drive "if=virtio,file=${WORKDIR}/overlay.qcow2,format=qcow2" \
  -drive "if=virtio,file=${WORKDIR}/seed.iso,format=raw" \
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:${SSH_PORT}-:22" \
  -device virtio-net-pci,netdev=net0 \
  -display none -serial "file:${WORKDIR}/serial.log" \
  -pidfile "${WORKDIR}/vm.pid" -daemonize 9>&-
VM_LAUNCHED=true

wait_for_ssh() {
  for i in $(seq 1 60); do
    if ssh_vm true 2>/dev/null; then echo "  ssh up after ${i} tries"; return 0; fi
    sleep 5
  done
  echo "ERROR: VM never came up; see ${WORKDIR}/serial.log" >&2; exit 1
}

log "Waiting for SSH (cloud-init may take a minute)"
wait_for_ssh

# The stock ubuntu-24.04 cloud image boots the 6.8 GA kernel, but netdevsim-dkms
# 6.9.5 needs kernel headers >= 6.9 (it references UDP_TUNNEL_NIC_INFO_MAY_SLEEP,
# added in 6.9). Install the HWE kernel (what the CI runners use) and reboot
# before provisioning so the DKMS build matches.
log "Upgrading guest to the HWE kernel (netdevsim-dkms needs >= 6.9; GA image is 6.8)"
# apt-get update is retried: an Ubuntu mirror caught mid-sync fails it transiently.
# shellcheck disable=SC2016 # expanded by the guest shell
ssh_vm 'for i in 1 2 3 4 5; do
          sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq && break
          [ "$i" = 5 ] && exit 1; echo "apt-get update failed, retrying in 30s"; sleep 30
        done && \
        sudo DEBIAN_FRONTEND=noninteractive apt-get install -y linux-generic-hwe-24.04'
log "Rebooting into HWE kernel"
ssh_vm 'sudo reboot' || true
sleep 10
wait_for_ssh
log "Guest kernel now: $(ssh_vm uname -r)"

log "Copying source trees into the VM"
ssh_vm "mkdir -p ~/src/ptp-operator"
# rsync splits --rsh on spaces but honors double quotes, so quote the identity
# path in case WORKDIR contains spaces.
RSYNC_RSH="ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o LogLevel=ERROR -i \"${WORKDIR}/id\" -p ${SSH_PORT}"
RSYNC_OPTS=(-a -e "${RSYNC_RSH}" \
  --exclude '.git' --exclude '.local-runs' --exclude 'linuxptp-daemon-src')
rsync "${RSYNC_OPTS[@]}" "${SRC_OPERATOR}/" "ubuntu@127.0.0.1:src/ptp-operator/"
if [ -n "${SRC_DAEMON}" ]; then
  ssh_vm "mkdir -p ~/src/linuxptp-daemon"
  rsync "${RSYNC_OPTS[@]}" "${SRC_DAEMON}/" "ubuntu@127.0.0.1:src/linuxptp-daemon/"
fi

log "Provisioning + running profiling inside the VM (this takes a while)"
scp_to "${HERE}/provision-and-run.sh" "/home/ubuntu/provision-and-run.sh"
ssh_vm "sudo PROFILE_SECONDS='${PROFILE_SECONDS}' CAP_INTERVAL='${CAP_INTERVAL}' \
  LOCK_TIMEOUT='${LOCK_TIMEOUT}' CAPTURE_SECONDS='${CAPTURE_SECONDS}' \
  PTP_TEST_MODE='${PTP_TEST_MODE}' \
  SKIP_PROFILE='${SKIP_PROFILE}' \
  bash /home/ubuntu/provision-and-run.sh"

if [[ -n "${SKIP_PROFILE}" ]]; then
  log "SKIP_PROFILE set — cluster deployed, no profiling run, no bundle to copy."
  if [[ "${KEEP_VM}" == true ]]; then
    echo "  SSH in: ssh ${SSH_BASE[*]} -p ${SSH_PORT} ubuntu@127.0.0.1"
    echo "  then: sudo -i, export KUBECONFIG=/root/.kube/config, iterate on the cluster."
  else
    echo "  NOTE: VM will now be torn down (no --keep); pass --keep to iterate on it."
  fi
  exit 0
fi

CAPTURE_DONE=1
log "Copying pprof bundle back to host"
DEST="${OUTDIR}/pprof-${PTP_TEST_MODE}-$(date +%Y%m%d-%H%M%S).tgz"
scp_from "/home/ubuntu/pprof-out.tgz" "${DEST}"
BUNDLE_COPIED=true
log "DONE. Bundle: ${DEST}"
echo "  tar xzf '${DEST}' && go tool pprof -http=: <extracted>/profiles/daemon.cpu.merged.pprof"
