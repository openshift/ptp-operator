# Profiling linuxptp-daemon and cloud-event-proxy

Captures pprof profiles (CPU, heap, goroutine, allocs) of `linuxptp-daemon` and
`cloud-event-proxy` (CEP) while a PTP clock is locked, plus per-process CPU and
memory for the tools the daemon runs (`ptp4l`, `phc2sys`, `ts2phc`, ...).

A run deploys a scenario with the conformance suite's setup code (no specs are
run), waits until CEP reports the clock under test as `LOCKED`, then profiles
for a fixed window. The PtpConfigs are the suite's, unmodified.

## Requirements

The daemon and CEP must be built with the `pprof` build tag. On netdevsim:

```bash
PODMAN_BUILD_ARGS="--build-arg GO_BUILD_TAGS=pprof" ./scripts/run-on-vm.sh --dkms --no-tests <ip>
```

The VM runner below does this for you. On a real cluster you need to build,
push and deploy pprof-enabled images yourself.

## Running

**In a disposable VM (recommended locally).** Boots a QEMU/KVM guest, builds a
netdevsim cluster, profiles, copies the bundle to `.local-runs/profiling/` and
deletes the VM. Needs `qemu-system-x86_64`, a writable `/dev/kvm`, `genisoimage`,
`ssh`, `rsync` and `curl`; no sudo.

```bash
./hack/profiling/vm/run-profile-vm.sh                        # oc
PTP_TEST_MODE=bc ./hack/profiling/vm/run-profile-vm.sh       # or tgm
SRC_DAEMON=../linuxptp-daemon ./hack/profiling/vm/run-profile-vm.sh  # unmerged daemon change
```

Use `--keep` to leave the VM running so you can re-run `run-profile.sh` inside it.

**On an existing netdevsim cluster:**

```bash
./hack/profiling/run-profile.sh bc
```

**On a cluster with real hardware:**

```bash
KUBECONFIG=~/.kube/lab ./hack/profiling/run-profile.sh --target cluster bc
```

This also needs the CEP event publisher enabled, and a topology that supports
the mode. Like the conformance suite, it replaces the suite's test PtpConfigs
and restarts the daemon pods.

Modes: `oc` (GM + ordinary clock), `bc` (GM + boundary clock) and `tgm` (T-GM
with GNSS; on netdevsim this uses gnss-sim).

### Knobs

| Variable | Default | Meaning |
|----------|---------|---------|
| `CAPTURE_SECONDS` | 600 | Length of the profiling window |
| `LOCK_TIMEOUT` | 600 | Max seconds to wait for lock |
| `PROFILE_SECONDS` | 120 | CPU profile length per round |
| `CAP_INTERVAL` | 30 | Gap between rounds |
| `OUTDIR` | `.local-runs/profiling/pprof-<target>-<mode>-<ts>` | Output directory |

## Results

Each run produces `<OUTDIR>.tgz`. Start with `summary.txt`:

```
phase: steady   (600s, 900 samples)
  BINARY       CPU%   SHARE%  PEAK_CPU%  AVG_RSS  PEAK_RSS
  ptp(daemon)  0.97%  74.7%   1.50%      56.5 MB  59.0 MB
  ptp4l        0.33%  25.3%   1.00%      5.2 MB   5.2 MB
```

`CPU%` is the average share of one core over the capture window.

Then open the merged profiles:

```bash
go tool pprof -http=: pprof-*/profiles/daemon.cpu.merged.pprof
go tool pprof -http=: pprof-*/profiles/cep.cpu.merged.pprof
```

Use the `.merged.pprof` files. The daemon uses about 1% CPU, so a single round
holds only a few dozen samples.

## How much to trust it

On netdevsim, real `ptp4l`/`phc2sys` run over virtual NICs, and nothing in the
daemon is stubbed. Per-path costs and gross regressions (memory growth, process
restarts) are meaningful. However, the mock PHC flips between LOCKED and FREERUN
several times a second, so event handling, and all of CEP's work, is heavily
over-weighted compared to a stable real clock. Kernel, driver and hardware
timestamping costs are not captured.

## Not covered yet

- Disruption scenarios (holdover, reacquire). netdevsim doesn't reproduce them
  reliably.
- Many downstream followers per GM/BC.
- Baseline comparisons between runs.
