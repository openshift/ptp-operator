#!/usr/bin/env bash
#
# lib-profile.sh — shared machinery for the pprof harness (run-profile.sh).
# Sourced, not executed. run-profile.sh handles scenario setup (deploy via
# ptp-configure) and lock detection; everything mechanical (port-forward, pprof
# capture, timed capture rounds, CEP consumer and procmon injection, profile
# merge, summary, bundle) lives here.
#
# Expects these globals to be set by the sourcing script before use:
#   NS CUT_POD CEP_CONTAINER DAEMON_CONTAINER OUTDIR CPU_SECONDS CAP_INTERVAL
#   CONSUMER_PORT REPO_ROOT BUILD_DIR
# Mutates: PF_PID CONSUMER_PID PROCMON_PID IN_POD_CONSUMER

# build_tool <name> — statically build test/tools/<name> into BUILD_DIR (so it
# can be copied into minimal container images) and print the binary path.
# Returns non-zero (printing nothing) if the build fails.
build_tool() {
  local out="${BUILD_DIR}/$1"
  ( cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$out" "./test/tools/$1" ) >&2 || return 1
  echo "$out"
}

# kill_in_pod <container> <argv0-glob> — SIGTERM processes in the clock-under-test
# container whose argv[0] matches <argv0-glob>, walking /proc (the minimal images
# have no pkill), then wait up to KILL_WAIT_SECONDS for them to exit (zombies
# count as exited). Returns non-zero if one is still running, or if the exec
# fails. Matching argv[0] rather than the whole command line, and skipping the
# sweeping shell itself, keeps the sweep from killing itself (its own command
# line contains the pattern).
KILL_WAIT_SECONDS=10
kill_in_pod() {
  [ -n "${CUT_POD:-}" ] || return 0
  kubectl -n "$NS" exec "$CUT_POD" -c "$1" -- sh -c '
    pids=""
    for p in /proc/[0-9]*; do
      [ "${p#/proc/}" = "$$" ] && continue
      a=$(tr "\0" "\n" < "$p/cmdline" 2>/dev/null | { read -r x; echo "$x"; }) || continue
      case "$a" in $1) kill "${p#/proc/}" 2>/dev/null && pids="$pids ${p#/proc/}" ;; esac
    done
    i=0
    while :; do
      left=""
      for pid in $pids; do
        { read -r _ _ st _ < "/proc/$pid/stat"; } 2>/dev/null || continue
        [ "$st" = Z ] || left="$left $pid"
      done
      [ -z "$left" ] && exit 0
      [ "$i" -ge "$2" ] && { echo "still running after ${2}s:$left" >&2; exit 1; }
      sleep 1; i=$((i+1))
    done' sh "$2" "$KILL_WAIT_SECONDS"
}

log() { echo -e "\n=== $* ==="; }

# ensure a port-forward to the clock-under-test pod: 6060/6061 = daemon/cep pprof,
# 9043 = cep API (used to clear stale subscriptions).
ensure_pf() {
  if [ -z "${PF_PID:-}" ] || ! kill -0 "$PF_PID" 2>/dev/null; then
    kubectl -n "$NS" port-forward "pod/${CUT_POD}" 6060 6061 9043 >/dev/null 2>&1 &
    PF_PID=$!; sleep 3
  fi
}

# capture_round <dir> <round_label> [cpu_seconds] — one pprof round for daemon +
# cep, with a CPU window of cpu_seconds (default CPU_SECONDS).
#
# The daemon and cep CPU profiles are captured concurrently so both cover the
# same window and a round lasts ~secs (not 2x secs). The instant profiles are
# taken first, before the CPU window, so the heap snapshot doesn't include the
# CPU profiler's own buffers; heap and allocs use gc=1 so in-use figures reflect
# live memory rather than garbage awaiting the next GC cycle.
capture_round() {
  local dir="$1" r="$2" secs="${3:-$CPU_SECONDS}"; ensure_pf
  local t; t="$(date +%H%M%S)"
  local tgt name base p q pids=()
  for tgt in "daemon=http://127.0.0.1:6060" "cep=http://127.0.0.1:6061"; do
    name="${tgt%%=*}" base="${tgt#*=}"
    (
      for p in heap goroutine allocs; do
        q=""; [ "$p" = goroutine ] || q="?gc=1"
        curl -fsS --max-time 20 "${base}/debug/pprof/${p}${q}" -o "${dir}/${name}.${p}.${r}.${t}.pprof" 2>/dev/null || true
      done
      curl -fsS --max-time $((secs + 30)) "${base}/debug/pprof/profile?seconds=${secs}" \
        -o "${dir}/${name}.cpu.${r}.${t}.pprof" 2>/dev/null || echo "  WARN ${name}.cpu.${r} failed"
    ) &
    pids+=($!)
  done
  # Wait only for this round's captures: a bare `wait` would also block on the
  # harness's long-lived background jobs (port-forward, consumer, procmon).
  wait "${pids[@]}"
  echo "  captured round ${r} @ ${t} (cpu ${secs}s) -> ${dir}"
}

# run_capture <dir> <seconds> — timed capture rounds spaced CAP_INTERVAL apart,
# kept within <seconds>: the last round's CPU window is shortened to the time
# left, and a round is skipped if less than MIN_ROUND_SECONDS would remain.
MIN_ROUND_SECONDS=10
run_capture() {
  local dir="$1" secs="$2"; mkdir -p "$dir"
  local start; start="$(date +%s)"; local r=0 left
  while left=$(( secs - ($(date +%s) - start) )); [ "$left" -ge "$MIN_ROUND_SECONDS" ]; do
    r=$((r+1)); capture_round "$dir" "r${r}" "$(( left < CPU_SECONDS ? left : CPU_SECONDS ))"
    local spent=$(( $(date +%s) - start ))
    # NB: a bare `[ ] && sleep` trips `set -e` when the test is false (round took
    # >= the window), aborting the whole run — must be a real `if`.
    if [ "$spent" -lt "$secs" ]; then
      sleep "$(( CAP_INTERVAL > secs - spent ? secs - spent : CAP_INTERVAL ))"
    fi
  done
}

# Kill any injected consumer in the cep container and, once it has exited,
# remove stale binaries. Returns non-zero if a consumer is still running.
# Safe before inject and on teardown.
stop_stale_consumer() {
  [ -n "${CUT_POD:-}" ] || return 0
  local c="${CEP_CONTAINER:-cloud-event-proxy}"
  kill_in_pod "$c" '/tmp/*-consumer-*' || return 1
  kubectl -n "$NS" exec "$CUT_POD" -c "$c" -- sh -c 'rm -f /tmp/*-consumer-*' 2>/dev/null || true
}

# stop_consumer — stop the injected consumer (it deletes its subscription on
# SIGTERM) and wait for the local exec stream, so consumer.log is complete and
# no longer being written when it is bundled.
stop_consumer() {
  stop_stale_consumer || echo "  WARN injected consumer did not exit"
  if [ -n "${CONSUMER_PID:-}" ]; then
    kill "$CONSUMER_PID" 2>/dev/null || true
    wait "$CONSUMER_PID" 2>/dev/null || true
    CONSUMER_PID=""
  fi
}

# started_ok <pid> — give a just-backgrounded kubectl exec a moment, then report
# whether it is still running (an immediate failure means the tool didn't start).
started_ok() { sleep 2; kill -0 "$1" 2>/dev/null; }

# inject_consumer <resource> — build test/tools/event-consumer, inject it into the cep
# container, and run it subscribed to <resource>. Sets CONSUMER_PID and writes
# ${OUTDIR}/consumer.log. It must run in cep's netns (its EndpointUri is hardcoded
# to localhost), hence kubectl exec rather than a separate pod. Returns non-zero
# if the build, upload or start fails.
inject_consumer() {
  local resource="$1"
  local bin
  IN_POD_CONSUMER="${IN_POD_CONSUMER:-/tmp/profile-consumer-$$}"
  bin="$(build_tool event-consumer)" || return 1
  # The consumer itself removes a stale subscription for its own endpoint and
  # resource (cep rejects duplicates with 409), leaving other subscribers alone.
  # Clear any consumer left by a previous run on this pod; it must be gone before
  # the replacement binds the same port.
  stop_stale_consumer || return 1
  kubectl -n "$NS" exec -i "$CUT_POD" -c "$CEP_CONTAINER" -- \
    sh -c "cat >${IN_POD_CONSUMER} && chmod +x ${IN_POD_CONSUMER}" < "$bin" || return 1
  kubectl -n "$NS" exec "$CUT_POD" -c "$CEP_CONTAINER" -- \
    "${IN_POD_CONSUMER}" --api-url http://localhost:9043 --resource "$resource" --port "$CONSUMER_PORT" \
    >"${OUTDIR}/consumer.log" 2>&1 &
  # shellcheck disable=SC2034 # read by the sourcing script's cleanup
  CONSUMER_PID=$!
  started_ok "$CONSUMER_PID"
}

# start_procmon <interval_seconds> — build + inject procmon into the daemon
# container and run it, streaming per-process CPU/RSS CSV to ${OUTDIR}/proc-usage.csv.
# This captures the PTP binaries (ptp4l/phc2sys/ts2phc/pmc/gpsd/…) the daemon forks,
# which cgroup/cAdvisor only report as one lumped container total. Sets PROCMON_PID.
# Returns non-zero if the build, upload or start fails.
start_procmon() {
  local interval="${1:-2}" bin
  stop_procmon   # clear any sampler left by a previous run on this pod
  bin="$(build_tool procmon)" || return 1
  kubectl -n "$NS" exec -i "$CUT_POD" -c "$DAEMON_CONTAINER" -- \
    sh -c 'cat >/tmp/procmon && chmod +x /tmp/procmon' < "$bin" || return 1
  kubectl -n "$NS" exec "$CUT_POD" -c "$DAEMON_CONTAINER" -- \
    /tmp/procmon -interval "${interval}s" \
    >"${OUTDIR}/proc-usage.csv" 2>>"${OUTDIR}/procmon.log" &
  PROCMON_PID=$!
  started_ok "$PROCMON_PID"
}

# stop_procmon — kill the local exec stream and any in-pod procmon.
stop_procmon() {
  [ -n "${PROCMON_PID:-}" ] && kill "$PROCMON_PID" 2>/dev/null || true
  [ -n "${CUT_POD:-}" ] || return 0
  local c="${DAEMON_CONTAINER:-linuxptp-daemon-container}"
  kill_in_pod "$c" /tmp/procmon 2>/dev/null || true
  kubectl -n "$NS" exec "$CUT_POD" -c "$c" -- rm -f /tmp/procmon 2>/dev/null || true
}

# merge_profiles — combine the per-round pprof files in OUTDIR/profiles into one
# aggregate per {target,type}, written as profiles/<target>.<type>.merged.pprof.
# For a low-utilization service the per-round sample counts are small; merging the
# rounds is the cheap way to get usable statistics (see README.md). Needs
# the go toolchain (present wherever the harness runs). Individual rounds are kept.
merge_profiles() {
  command -v go >/dev/null 2>&1 || { echo "  (go toolchain absent; skipping profile merge)"; return 0; }
  log "Merging profile rounds"
  local dir="${OUTDIR}/profiles" name type files
  for name in daemon cep; do
    for type in cpu heap goroutine allocs; do
      files=("${dir}/${name}.${type}.r"*.pprof)
      [ -e "${files[0]}" ] || continue
      if go tool pprof -proto -output="${dir}/${name}.${type}.merged.pprof" "${files[@]}" >/dev/null 2>&1; then
        echo "  merged profiles/${name}.${type}.merged.pprof (${#files[@]} rounds)"
      else
        echo "  WARN merge failed: profiles/${name}.${type}"
      fi
    done
  done
}

# write_summary — generate the human-readable per-binary CPU/mem
# summary (summary.txt) from proc-usage.csv + phases.csv. Needs the go toolchain.
write_summary() {
  command -v go >/dev/null 2>&1 || { echo "  (go toolchain absent; skipping summary)"; return 0; }
  [ -f "${OUTDIR}/proc-usage.csv" ] && [ -f "${OUTDIR}/phases.csv" ] || {
    echo "  (proc-usage.csv/phases.csv missing; skipping summary)"; return 0; }
  log "Writing per-binary CPU/mem summary"
  local out; out="$(cd "$OUTDIR" && pwd)"   # absolute: go run happens from REPO_ROOT
  ( cd "$REPO_ROOT" && go run ./test/tools/procsummary "$out" ) \
    || echo "  WARN summary generation failed"
}

# make_bundle — tar OUTDIR and print off-box analysis hints.
make_bundle() {
  local bundle="${OUTDIR}.tgz"
  tar -C "$(dirname "$OUTDIR")" -czf "$bundle" "$(basename "$OUTDIR")"
  log "DONE. Bundle: ${bundle}"
  cat <<EOF

  Analyze OFF the box (.merged.pprof = all rounds combined):
    tar xzf $(basename "$bundle")
    go tool pprof -http=: $(basename "$OUTDIR")/profiles/daemon.cpu.merged.pprof
    go tool pprof -http=: $(basename "$OUTDIR")/profiles/cep.cpu.merged.pprof
EOF
}
