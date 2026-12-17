#!/usr/bin/env bash
#
# run-profile.sh [--target netdevsim|cluster] <oc|bc|tgm> — steady-state pprof
# profiling of linuxptp-daemon + cloud-event-proxy for a chosen PTP clock role.
#
# Targets (--target or TARGET; default netdevsim):
#   netdevsim  kind + netdevsim cluster (scripts/run-on-vm.sh). For tgm, deploys
#              gnss-sim and sets the GNSS_SIM_* env that switches the suite's
#              T-GM setup to the simulator.
#   cluster    any cluster with real PTP hardware (e.g. E810/WPC NICs, real GNSS).
#              Nothing simulated is deployed.
#
# Deploys the scenario, waits until the clock under test locks, then captures
# pprof for BOTH binaries on the clock-under-test pod over a steady-state window
# of CAPTURE_SECONDS (capture rounds of PROFILE_SECONDS, merged per binary and
# profile type), plus per-process CPU/RSS of the PTP tools via procmon.
#
# The scenario is deployed by the test suite's own setup code via `ptp-configure`
# (PTP_TEST_MODE=<mode>) — NOT hand-rolled — and runs with the config as the suite
# ships it (no rate cranking). See README.md for how to read the results and how
# representative they are. Shared machinery lives in lib-profile.sh.
#
# Modes:
#   oc   Ordinary Clock  — suite deploys GM + OC; profile the OC.
#   bc   Boundary Clock  — suite deploys GM + BC; profile the BC.
#   tgm  Telco GrandMstr — suite deploys a WPC ts2phc+GNSS GM; profile the T-GM.
# Lock is read from cloud-event-proxy's CurrentState API (ptp-status/lock-state for
# oc/bc, sync-status/sync-state for tgm), which reports the latest state whether
# the clock locked before or after the harness connected.
#
# Prereqs: a PPROF-ENABLED daemon + CEP image deployed (on netdevsim e.g. by
# `scripts/run-on-vm.sh --no-tests` with
# PODMAN_BUILD_ARGS="--build-arg GO_BUILD_TAGS=pprof"; + the gnss-sim image for
# tgm), the CEP event publisher enabled, kubectl context, Go toolchain.
#
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"   # ptp-operator checkout root
# shellcheck source=lib-profile.sh
source "${SCRIPT_DIR}/lib-profile.sh"

usage() { echo "usage: $(basename "$0") [--target netdevsim|cluster] <oc|bc|tgm>"; }

# --- target (--target or TARGET; default netdevsim) and mode (positional arg or
# PTP_TEST_MODE; default oc) --------------------------------------------------
TARGET="${TARGET:-netdevsim}"
while [[ "${1:-}" == -* ]]; do
  case "$1" in
    --target) TARGET="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 1 ;;
  esac
done
case "$TARGET" in
  netdevsim|cluster) ;;
  *) echo "ERROR: unsupported target '${TARGET}' (netdevsim|cluster)" >&2; exit 1 ;;
esac
MODE="${1:-${PTP_TEST_MODE:-oc}}"
case "$MODE" in
  oc|bc|tgm) ;;
  *) echo "ERROR: unsupported mode '${MODE}' (oc|bc|tgm)" >&2; usage >&2; exit 1 ;;
esac

# --- knobs (override via env) — observation only, no config cranking (see README.md)
# NS and the suite's PTP_NAMESPACE (read by ptp-configure) must agree.
if [ -n "${NS:-}" ] && [ -n "${PTP_NAMESPACE:-}" ] && [ "$NS" != "$PTP_NAMESPACE" ]; then
  echo "ERROR: NS=${NS} conflicts with PTP_NAMESPACE=${PTP_NAMESPACE}" >&2; exit 1
fi
NS="${NS:-${PTP_NAMESPACE:-openshift-ptp}}"
PTP_TEST_CONFIG_FILE="${PTP_TEST_CONFIG_FILE:-${REPO_ROOT}/test/conformance/config/ptptestconfig.yaml}"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/config}"

LOCK_TIMEOUT="${LOCK_TIMEOUT:-600}"       # max wait for the clock to lock (s)
CAPTURE_SECONDS="${CAPTURE_SECONDS:-600}" # steady-state capture window (s)
CPU_SECONDS="${PROFILE_SECONDS:-120}"     # CPU profile length per round (longer =
                                          # more samples for a low-util daemon)
CAP_INTERVAL="${CAP_INTERVAL:-30}"        # gap between capture rounds
PROC_SAMPLE_INTERVAL="${PROC_SAMPLE_INTERVAL:-2}"  # per-process /proc sampling cadence (s)
OUTDIR="${OUTDIR:-${REPO_ROOT}/.local-runs/profiling/pprof-${TARGET}-${MODE}-$(date +%Y%m%d-%H%M%S)}"

CONSUMER_PORT="${CONSUMER_PORT:-9090}"
# gnss-sim (netdevsim target, tgm only)
GNSS_SIM_API_PORT="${GNSS_SIM_API_PORT:-9200}"
GNSS_SIM_IFACE1="${GNSS_SIM_IFACE1:-ens1f0}"
GNSS_SIM_IFACE2="${GNSS_SIM_IFACE2:-ens1f1}"
# -----------------------------------------------------------------------------
# Refuse a reused OUTDIR: merge_profiles would fold in an earlier run's rounds.
if [ -e "${OUTDIR}/profiles" ]; then
  echo "ERROR: ${OUTDIR} already holds a run; set OUTDIR to a new directory" >&2; exit 1
fi
mkdir -p "$OUTDIR"
BUILD_DIR="$(mktemp -d)"   # statically built helper binaries (removed on exit)

# Per-mode CEP resource: lock signal, and what the injected consumer watches.
case "$MODE" in
  tgm)   STATE_RESOURCE_SUFFIX="sync-status/sync-state" ;;
  oc|bc) STATE_RESOURCE_SUFFIX="ptp-status/lock-state" ;;
esac

PF_PID=""; CONSUMER_PID=""; PROCMON_PID=""; IN_POD_CONSUMER="/tmp/${MODE}-consumer-$$"

# current_state — latest event for STATE_RESOURCE from CEP's CurrentState API
# (over the port-forward to 9043). Callers using it in a command substitution
# must call ensure_pf first: a port-forward started inside the subshell would
# not be recorded in PF_PID and so never cleaned up.
current_state() {
  ensure_pf
  curl -fsS --max-time 5 \
    "http://127.0.0.1:9043/api/ocloudNotifications/v2${STATE_RESOURCE}/CurrentState" 2>/dev/null
}
is_locked() {
  local j; ensure_pf; j="$(current_state)" || return 1
  grep -q '"value":"LOCKED"' <<<"$j"
}

cleanup() {
  log "Teardown"
  stop_procmon
  stop_consumer
  [ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null || true
  rm -rf "$BUILD_DIR"
  # Leave the deployed scenario (ptp-configure is idempotent: it cleans+recreates).
}
trap cleanup EXIT

dump_logs() {
  local d="${OUTDIR}/logs"; mkdir -p "$d"
  kubectl -n "$NS" logs "$CUT_POD" -c "${DAEMON_CONTAINER}" --tail=400 >"$d/cut-daemon.log" 2>&1 || true
  if [ "$TARGET" = netdevsim ] && [ "$MODE" = tgm ]; then
    kubectl -n "$NS" logs -l app=gnss-sim --tail=100 >"$d/gnss-sim.log" 2>&1 || true
  fi
  cp -f "${OUTDIR}/consumer.log" "$d/" 2>/dev/null || true
}

[ -f "$PTP_TEST_CONFIG_FILE" ] || { echo "ERROR: PTP_TEST_CONFIG_FILE not found: $PTP_TEST_CONFIG_FILE" >&2; exit 1; }

# --- 1. netdevsim tgm needs a simulated GNSS source before ptp-configure -----
# (on a real cluster the T-GM uses the node's real GNSS receiver)
if [ "$TARGET" = netdevsim ] && [ "$MODE" = tgm ]; then
  # Derive the gnss-sim image from the deployed daemon image (same prefix), like
  # scripts/run-tests.sh, unless GNSS_SIM_IMAGE is set.
  if [ -z "${GNSS_SIM_IMAGE:-}" ]; then
    _daemon_img="$(kubectl -n "$NS" get ds linuxptp-daemon \
      -o jsonpath='{range .spec.template.spec.containers[*]}{.name}={.image}{"\n"}{end}' \
      | grep -iE '(linuxptp|daemon)' | grep -viE 'event|cep' | head -1 | cut -d= -f2-)"
    [ -n "$_daemon_img" ] || { echo "ERROR: could not derive gnss-sim image (set GNSS_SIM_IMAGE)" >&2; exit 1; }
    GNSS_SIM_IMAGE="${_daemon_img%:*}:gnss-sim"
  fi
  log "Deploying gnss-sim (image ${GNSS_SIM_IMAGE}, api :${GNSS_SIM_API_PORT})"
  GNSS_SIM_IMAGE="$GNSS_SIM_IMAGE" GNSS_SIM_API_PORT="$GNSS_SIM_API_PORT" \
    bash "${REPO_ROOT}/scripts/configGNSS.sh"
  GNSS_SIM_API_HOST="${GNSS_SIM_API_HOST:-$(cat /tmp/gnss-sim-api-host 2>/dev/null || echo localhost)}"
  log "gnss-sim API: ${GNSS_SIM_API_HOST}:${GNSS_SIM_API_PORT}"
  # gate vars the test-suite TGM path reads (ptphelper.IsGnssSimConfigured + overlay)
  GNSS_SIM_NMEA_DEVICE="${GNSS_SIM_NMEA_DEVICE:-}"
  if [ -z "$GNSS_SIM_NMEA_DEVICE" ]; then
    for g in /dev/gnss*; do [ -c "$g" ] && GNSS_SIM_NMEA_DEVICE="$(basename "$g")" && break; done
    GNSS_SIM_NMEA_DEVICE="${GNSS_SIM_NMEA_DEVICE:-/var/run/ptp/ttyGNSS_TS2PHC}"
  fi
  export GNSS_SIM_NMEA_DEVICE GNSS_SIM_IFACE1 GNSS_SIM_IFACE2 GNSS_SIM_API_HOST GNSS_SIM_API_PORT
fi

# --- 2. Deploy the scenario via the test suite (ptp-configure) ----------------
log "Building ptp-configure"
PTP_CONFIGURE="$(build_tool ptp-configure)"

log "Deploying ${MODE} scenario via ptp-configure"
if ! PTP_TEST_MODE="$MODE" PTP_TEST_CONFIG_FILE="$PTP_TEST_CONFIG_FILE" PTP_NAMESPACE="$NS" \
     "$PTP_CONFIGURE" >"${OUTDIR}/ptp-configure.out" 2>"${OUTDIR}/ptp-configure.log"; then
  echo "ERROR: ptp-configure failed — tail of ptp-configure.log:" >&2
  tail -25 "${OUTDIR}/ptp-configure.log" >&2 || true
  exit 2
fi
cat "${OUTDIR}/ptp-configure.out"
CUT_POD="$(grep -E '^CLOCK_UNDER_TEST_POD=' "${OUTDIR}/ptp-configure.out" | cut -d= -f2)"
CUT_NODE="$(grep -E '^CLOCK_UNDER_TEST_NODE=' "${OUTDIR}/ptp-configure.out" | cut -d= -f2)"
[ -n "$CUT_POD" ] && [ -n "$CUT_NODE" ] || { echo "ERROR: ptp-configure did not report the clock-under-test pod/node" >&2; exit 2; }
STATE_RESOURCE="/cluster/node/${CUT_NODE}/sync/${STATE_RESOURCE_SUFFIX}"
log "Clock under test (${TARGET}/${MODE}): pod=${CUT_POD} node=${CUT_NODE}"

# --- 3. Locate clock-under-test container names ------------------------------
DAEMON_CONTAINER="$(kubectl -n "$NS" get pod "$CUT_POD" -o jsonpath='{range .spec.containers[*]}{.name}{"\n"}{end}' | grep -iE 'linuxptp|daemon' | head -1)"
CEP_CONTAINER="$(kubectl -n "$NS" get pod "$CUT_POD" -o jsonpath='{range .spec.containers[*]}{.name}{"\n"}{end}' | grep -iE 'event|cep' | head -1)"
: "${DAEMON_CONTAINER:=linuxptp-daemon-container}"; : "${CEP_CONTAINER:=cloud-event-proxy}"
log "Containers: daemon=${DAEMON_CONTAINER} cep=${CEP_CONTAINER}"

# --- 4. CEP consumer in cep's netns (keeps cep's event-delivery path active) --
log "Injecting event-consumer into ${CEP_CONTAINER} (resource ${STATE_RESOURCE})"
inject_consumer "$STATE_RESOURCE" || echo "  WARN consumer inject failed (continuing without a subscriber)"

# --- 5. Wait for lock (no capture: cold start is not what we profile) --------
log "Waiting for LOCKED on ${STATE_RESOURCE} (timeout ${LOCK_TIMEOUT}s)"
wait_start="$(date +%s)"; locked=false
while [ "$(( $(date +%s) - wait_start ))" -lt "$LOCK_TIMEOUT" ]; do
  if is_locked; then locked=true; break; fi
  sleep 5
done
if ! $locked; then
  log "TIMEOUT: never reached LOCKED — dumping logs and aborting"
  dump_logs
  echo "Last CurrentState response:"; current_state || echo "(none: CEP API unreachable or resource not published)"; echo
  exit 3
fi
TTL=$(( $(date +%s) - wait_start ))
log "LOCKED after ~${TTL}s"
echo "time_to_lock_seconds=${TTL}" > "${OUTDIR}/time-to-lock.txt"

# --- 6. Steady-state capture -------------------------------------------------
# procmon captures what pprof + cgroup metrics can't: the per-binary CPU/RSS split
# of the PTP tools inside the daemon container. CSV -> proc-usage.csv (bundled).
log "Starting procmon (/proc sampler, every ${PROC_SAMPLE_INTERVAL}s) in ${DAEMON_CONTAINER}"
start_procmon "$PROC_SAMPLE_INTERVAL" || echo "  WARN procmon start failed (continuing without per-process data)"

log "Steady-state capture: ${CAPTURE_SECONDS}s (CPU rounds of ${CPU_SECONDS}s)"
cap_start="$(date +%s)"
run_capture "${OUTDIR}/profiles" "$CAPTURE_SECONDS"
cap_end="$(date +%s)"
# phases.csv tells procsummary which window of proc-usage.csv to summarize.
printf 'phase,start_epoch_ms,end_epoch_ms\nsteady,%d,%d\n' \
  "$(( cap_start * 1000 ))" "$(( cap_end * 1000 ))" > "${OUTDIR}/phases.csv"

# Let procmon take one sample after cap_end, so procsummary can interpolate the
# phase end instead of stopping at the last in-window sample. A fixed sleep
# cannot hang if the sampler has already died.
sleep "$(( PROC_SAMPLE_INTERVAL + 1 ))"
stop_procmon   # flush the sampler before bundling proc-usage.csv
stop_consumer  # close consumer.log before it is bundled
dump_logs
merge_profiles   # add profiles/<target>.<type>.merged.pprof to the bundle
write_summary    # add human-readable summary.txt (per-binary CPU/mem)
make_bundle
