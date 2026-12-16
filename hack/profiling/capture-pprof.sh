#!/usr/bin/env bash
#
# capture-pprof.sh — pull pprof profiles from the pprof-enabled linuxptp-daemon
# and cloud-event-proxy over a load window, at a fixed interval.
#
# This is a standalone profiling helper — it is NOT tied to the Ginkgo test
# suite or to run-profile.sh. It assumes the binaries were built with
# `-tags pprof` (linuxptp-daemon pkg/profiling; see README.md) and that their
# loopback pprof endpoints are reachable at the URLs below. In a kube deployment, port-forward first, e.g.:
#
#   kubectl -n openshift-ptp port-forward pod/<linuxptp-daemon-pod> 6060 6061
#
# then run this script against the forwarded localhost ports.
#
# Each capture pulls a CPU profile (blocks for PROFILE_SECONDS) plus instant
# heap/goroutine snapshots, written to a timestamped file under OUTDIR. Open
# any of them with:  go tool pprof -http=: <file>   (or drag into GoLand).
#
set -euo pipefail

# --- knobs (override via env) ------------------------------------------------
DURATION="${DURATION:-300}"               # total capture window, seconds
INTERVAL="${INTERVAL:-60}"                # seconds between the START of each capture
PROFILE_SECONDS="${PROFILE_SECONDS:-30}"  # length of each CPU profile sample
OUTDIR="${OUTDIR:-./pprof-$(date +%Y%m%d-%H%M%S)}"

# Targets as "name=baseURL". Comment out one to skip it. Defaults match the
# ports linuxptp-daemon (6060) and cloud-event-proxy (6061) listen on.
declare -A TARGETS=(
  [daemon]="${DAEMON_PPROF:-http://127.0.0.1:6060}"
  [cep]="${CEP_PPROF:-http://127.0.0.1:6061}"
)

# Which instant (non-CPU) profiles to also grab each round.
INSTANT_PROFILES=(heap goroutine allocs)
# -----------------------------------------------------------------------------

mkdir -p "$OUTDIR"
echo "capture-pprof: window=${DURATION}s interval=${INTERVAL}s cpu-sample=${PROFILE_SECONDS}s -> ${OUTDIR}"

fetch() { # url outfile
  local url="$1" out="$2"
  if curl -fsS --max-time $((PROFILE_SECONDS + 30)) "$url" -o "$out"; then
    echo "  ok   $(basename "$out") ($(wc -c < "$out") bytes)"
  else
    echo "  FAIL $(basename "$out")  <- $url" >&2
    rm -f "$out"
  fi
}

start="$(date +%s)"
round=0
while :; do
  now="$(date +%s)"
  elapsed=$(( now - start ))
  [ "$elapsed" -ge "$DURATION" ] && break
  round=$(( round + 1 ))
  stamp="$(date +%H%M%S)"
  echo "[round ${round}] t+${elapsed}s @ ${stamp}"

  for name in "${!TARGETS[@]}"; do
    base="${TARGETS[$name]}"
    # CPU profile blocks for PROFILE_SECONDS; instant profiles return immediately.
    fetch "${base}/debug/pprof/profile?seconds=${PROFILE_SECONDS}" \
          "${OUTDIR}/${name}.cpu.r${round}.${stamp}.pprof"
    for p in "${INSTANT_PROFILES[@]}"; do
      fetch "${base}/debug/pprof/${p}" "${OUTDIR}/${name}.${p}.r${round}.${stamp}.pprof"
    done
  done

  # Pace to INTERVAL from the start of this round (CPU sample already consumed time).
  spent=$(( $(date +%s) - now ))
  sleep_for=$(( INTERVAL - spent ))
  if [ "$sleep_for" -gt 0 ]; then sleep "$sleep_for"; fi
done

echo "capture-pprof: done, ${round} round(s) in ${OUTDIR}"
