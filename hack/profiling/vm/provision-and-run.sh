#!/usr/bin/env bash
#
# provision-and-run.sh — runs INSIDE the throwaway VM (as root). Mirrors the
# netdevsim CI bootstrap, then builds pprof images, deploys a plain cluster (no
# Ginkgo), runs hack/profiling/run-profile.sh, and leaves the pprof bundle in
# /home/ubuntu/pprof-out.tgz for the host to copy.
#
# Driven by run-profile-vm.sh on the host. Not meant to run on your laptop.
#
set -euo pipefail

# Source trees rsync'd in by the host. The linuxptp-daemon tree is optional:
# when present, the daemon + cloud-event-proxy images are built from it instead
# of from linuxptp-daemon main (which the ptp-tools Dockerfiles clone).
SRC_OPERATOR="${SRC_OPERATOR:-/home/ubuntu/src/ptp-operator}"
SRC_DAEMON="${SRC_DAEMON:-/home/ubuntu/src/linuxptp-daemon}"

# netdevsim DKMS (matches .github/workflows/netdevsim-ci.yml env)
DKMS_PKG="${DKMS_PKG:-netdevsim}"
DKMS_VER="${DKMS_VER:-6.9.5}"
DKMS_REPO="${DKMS_REPO:-https://github.com/redhat-cne/netdevsim-dkms.git}"
DKMS_BRANCH="${DKMS_BRANCH:-main}"
CRUN_VER="${CRUN_VER:-1.19.1}"
KIND_VER="${KIND_VER:-v0.27.0}"

# Profiling knobs (forwarded to run-profile.sh). Observation only — how
# long/often we watch; the operator runs with production config (README.md).
# There are deliberately NO load-cranking knobs.
export PROFILE_SECONDS="${PROFILE_SECONDS:-120}"
export CAP_INTERVAL="${CAP_INTERVAL:-30}"
export LOCK_TIMEOUT="${LOCK_TIMEOUT:-600}"
export CAPTURE_SECONDS="${CAPTURE_SECONDS:-600}"
# Scenario selection (the test suite deploys GM + clock-under-test).
export PTP_TEST_MODE="${PTP_TEST_MODE:-oc}"

# SKIP_PROFILE=1 stops after the cluster is deployed (pprof images built, kind up,
# operator+daemon running) WITHOUT running run-profile.sh. Pair with the host's
# --keep to leave a pristine deployed cluster to iterate on (e.g. the
# test/tools/ptp-configure tool).
SKIP_PROFILE="${SKIP_PROFILE:-}"

OUT_USER="${OUT_USER:-ubuntu}"
export DEBIAN_FRONTEND=noninteractive
log() { echo -e "\n######## $* ########"; }
# apt_update — retried: an Ubuntu mirror caught mid-sync fails it transiently.
apt_update() {
  local i
  for i in 1 2 3 4 5; do
    apt-get update -y && return 0
    echo "apt-get update failed (attempt ${i}), retrying in 30s"; sleep 30
  done
  return 1
}

# ---------------------------------------------------------------------------
log "APT deps (dkms, build, linuxptp, headers)"
apt_update
apt-get install -y dkms gcc make ethtool linuxptp git curl ca-certificates \
  pciutils openssl jq "linux-headers-$(uname -r)"
if apt-cache show "linux-modules-extra-$(uname -r)" >/dev/null 2>&1; then
  apt-get install -y "linux-modules-extra-$(uname -r)" || true
fi

# Build DKMS first (fail-fast): it's the riskiest step and depends only on the
# apt deps above. If it ever fails, dump make.log so the real compile error is
# visible in the host run.log without needing to keep the VM.
log "Build + install netdevsim DKMS modules (kernel $(uname -r))"
git clone --depth 1 --branch "${DKMS_BRANCH}" "${DKMS_REPO}" /tmp/netdevsim-dkms
mkdir -p "/usr/src/${DKMS_PKG}-${DKMS_VER}"
cp -a /tmp/netdevsim-dkms/Makefile /tmp/netdevsim-dkms/dkms.conf \
  /tmp/netdevsim-dkms/install-udev-rule.sh /tmp/netdevsim-dkms/99-nsim-ptp.rules \
  /tmp/netdevsim-dkms/include /tmp/netdevsim-dkms/ptp \
  /tmp/netdevsim-dkms/dpll /tmp/netdevsim-dkms/netdevsim \
  "/usr/src/${DKMS_PKG}-${DKMS_VER}/"
dkms add "${DKMS_PKG}/${DKMS_VER}" || true
if ! dkms build "${DKMS_PKG}/${DKMS_VER}"; then
  echo "======== DKMS build FAILED on kernel $(uname -r); make.log follows ========"
  cat "/var/lib/dkms/${DKMS_PKG}/${DKMS_VER}/build/make.log" 2>/dev/null || echo "(no make.log)"
  echo "======== end make.log ========"
  exit 1
fi
dkms install --force "${DKMS_PKG}/${DKMS_VER}"
cp /tmp/netdevsim-dkms/99-nsim-ptp.rules /etc/udev/rules.d/
udevadm control --reload-rules || true

log "Podman 5.x + crun"
mkdir -p /etc/apt/keyrings
curl -fsSL "https://download.opensuse.org/repositories/devel:/kubic:/libcontainers:/unstable/xUbuntu_$(lsb_release -rs)/Release.key" \
  | gpg --dearmor | tee /etc/apt/keyrings/devel_kubic_libcontainers_unstable.gpg > /dev/null
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/devel_kubic_libcontainers_unstable.gpg] \
  https://download.opensuse.org/repositories/devel:/kubic:/libcontainers:/unstable/xUbuntu_$(lsb_release -rs)/ /" \
  | tee /etc/apt/sources.list.d/devel:kubic:libcontainers:unstable.list > /dev/null
apt_update
apt-get install -y podman
curl -fsSL -o /usr/bin/crun \
  "https://github.com/containers/crun/releases/download/${CRUN_VER}/crun-${CRUN_VER}-linux-amd64"
chmod +x /usr/bin/crun
podman --version; crun --version | head -1

log "kind + kubectl + oc"
ARCH=$(dpkg --print-architecture)
curl -fsSLo /usr/bin/kind "https://kind.sigs.k8s.io/dl/${KIND_VER}/kind-linux-${ARCH}"
chmod +x /usr/bin/kind
curl -sL https://mirror.openshift.com/pub/openshift-v4/clients/ocp/stable/openshift-client-linux.tar.gz \
  | tar xz -C /usr/local/bin oc kubectl
oc version --client || true
sysctl -w fs.inotify.max_user_instances=512
sysctl -w fs.inotify.max_user_watches=524288

log "Go toolchain (for harness build steps)"
GO_VER="$(curl -fsSL 'https://go.dev/VERSION?m=text' | head -1)"
curl -fsSL "https://go.dev/dl/${GO_VER}.linux-${ARCH}.tar.gz" | tar -C /usr/local -xz
export PATH="/usr/local/go/bin:/usr/local/bin:${PATH}"
go version

log "Start podman API service (kind exec serialization)"
bash "${SRC_OPERATOR}/scripts/start-podman-api-service.sh" || true

if [[ -d "${SRC_DAEMON}" ]]; then
  # Same source swap the netdevsim CI does in called mode. This edits the copy
  # of ptp-operator inside the VM, never the host checkout.
  log "Stage local linuxptp-daemon source into the image build"
  rm -rf "${SRC_OPERATOR}/linuxptp-daemon-src"
  cp -a "${SRC_DAEMON}" "${SRC_OPERATOR}/linuxptp-daemon-src"
  rm -rf "${SRC_OPERATOR}/linuxptp-daemon-src/.git"
  for df in Dockerfile.lptpd Dockerfile.cep; do
    sed -i "s|^RUN git clone .*linuxptp-daemon.*|COPY linuxptp-daemon-src/ /go/src/github.com/k8snetworkplumbingwg/linuxptp-daemon|" \
      "${SRC_OPERATOR}/ptp-tools/$df"
    grep -q '^COPY linuxptp-daemon-src/' "${SRC_OPERATOR}/ptp-tools/$df" \
      || { echo "ERROR: $df patch did not apply" >&2; exit 1; }
  done
else
  log "No local linuxptp-daemon source; images build from linuxptp-daemon main"
fi

log "Build pprof images + deploy cluster (no Ginkgo)"
export KIND_EXPERIMENTAL_PROVIDER=podman
export ENABLE_CEPV2=true
export PODMAN_BUILD_ARGS="--build-arg GO_BUILD_TAGS=pprof"
VM_IP="$(hostname -I | awk '{print $1}')"
cd "${SRC_OPERATOR}/scripts"
./run-on-vm.sh --dkms --no-tests "${VM_IP}"

if [[ -n "${SKIP_PROFILE}" ]]; then
  log "SKIP_PROFILE set — cluster deployed, skipping run-profile.sh"
  echo "Deployed pprof cluster is ready. To iterate (e.g. ptp-configure):"
  echo "  export KUBECONFIG=/root/.kube/config"
  echo "  cd ${SRC_OPERATOR} && go build -o /usr/local/bin/ptp-configure ./test/tools/ptp-configure"
  echo "  PTP_TEST_MODE=oc \\"
  echo "  PTP_TEST_CONFIG_FILE=${SRC_OPERATOR}/test/conformance/config/ptptestconfig.yaml \\"
  echo "  ptp-configure"
  log "DONE (deploy only)"
  exit 0
fi

log "Run ${PTP_TEST_MODE} profiling procedure (scenario deployed by the test suite via ptp-configure)"
export KUBECONFIG=/root/.kube/config
export PTP_TEST_CONFIG_FILE="${SRC_OPERATOR}/test/conformance/config/ptptestconfig.yaml"
export OUTDIR=/root/pprof-out
# T-GM also needs the gnss-sim image (built with the other images; harmless otherwise).
export GNSS_SIM_IMAGE="${VM_IP}/test:gnss-sim"
bash "${SRC_OPERATOR}/hack/profiling/run-profile.sh" --target netdevsim "${PTP_TEST_MODE}"

log "Stage results for host copy-out"
cp -f /root/pprof-out.tgz "/home/${OUT_USER}/pprof-out.tgz" 2>/dev/null \
  || tar -C /root -czf "/home/${OUT_USER}/pprof-out.tgz" "$(basename /root/pprof-out)"
chown "${OUT_USER}:${OUT_USER}" "/home/${OUT_USER}/pprof-out.tgz"
echo "RESULT_BUNDLE=/home/${OUT_USER}/pprof-out.tgz"
log "DONE"
