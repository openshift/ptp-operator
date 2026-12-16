// Command procmon samples per-process CPU and memory from /proc at a fixed
// interval and writes CSV to stdout. It is meant to run INSIDE the linuxptp-daemon
// container (injected like event-consumer) so it sees the PTP subprocesses the
// daemon forks — ptp4l, phc2sys, ts2phc, pmc, gpsd, … — which cgroup/cAdvisor
// metrics (kubelet, `kubectl top`) only ever report as one lumped container total.
//
// Why /proc and not Prometheus/cAdvisor: the PTP binaries are child processes of
// the daemon in the SAME container/PID namespace, not separate containers, so
// there is no per-binary cgroup to scrape. /proc/<pid>/{comm,stat,statm} is the
// only place the per-process split exists.
//
// Output CSV (one row per matched process per interval):
//
//	epoch_ms,pid,comm,cpu_pct,cpu_seconds,rss_bytes,threads
//
// cpu_seconds is cumulative (utime+stime / USER_HZ); cpu_pct is the busy fraction
// since this process's previous sample (blank on first sighting). Analyse per
// phase by correlating epoch_ms with phases.csv in the bundle.
//
// No external deps; build static: CGO_ENABLED=0 go build ./test/tools/procmon
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// USER_HZ. getconf CLK_TCK is 100 on the netdevsim runners (and essentially all
// Linux); reading it needs cgo/sysconf, so it is fixed here. Override with -hz.
const defaultUserHz = 100

type prev struct {
	cpuSec  float64
	wallSec float64
}

func main() {
	interval := flag.Duration("interval", 2*time.Second, "sampling interval")
	matchRe := flag.String("match", `^(ptp|ptp4l|phc2sys|ts2phc|pmc|gpsd|synce4l|gpspipe|ubxtool)$`,
		"regexp of /proc comm names to sample")
	userHz := flag.Float64("hz", defaultUserHz, "USER_HZ (getconf CLK_TCK)")
	flag.Parse()

	re := regexp.MustCompile(*matchRe)
	pageSize := float64(os.Getpagesize())
	last := map[int]prev{}

	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	fmt.Fprintln(w, "epoch_ms,pid,comm,cpu_pct,cpu_seconds,rss_bytes,threads")
	w.Flush()

	for {
		now := time.Now()
		wallSec := float64(now.UnixNano()) / 1e9
		seen := map[int]bool{}
		for _, pid := range listPids() {
			comm := readComm(pid)
			if comm == "" || !re.MatchString(comm) {
				continue
			}
			cpuSec, threads, ok := readStat(pid, *userHz)
			if !ok {
				continue
			}
			rss := readRSS(pid) * pageSize
			seen[pid] = true
			cpuPct := ""
			if p, ok := last[pid]; ok {
				if dt := wallSec - p.wallSec; dt > 0 {
					cpuPct = strconv.FormatFloat((cpuSec-p.cpuSec)/dt*100, 'f', 2, 64)
				}
			}
			fmt.Fprintf(w, "%d,%d,%s,%s,%.3f,%.0f,%d\n",
				now.UnixMilli(), pid, comm, cpuPct, cpuSec, rss, threads)
			last[pid] = prev{cpuSec: cpuSec, wallSec: wallSec}
		}
		// drop exited pids so a recycled pid doesn't inherit a stale baseline
		for pid := range last {
			if !seen[pid] {
				delete(last, pid)
			}
		}
		w.Flush()
		time.Sleep(*interval)
	}
}

func listPids() []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	pids := make([]int, 0, len(entries))
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func readComm(pid int) string {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// readStat returns cumulative CPU seconds (utime+stime) and thread count.
func readStat(pid int, userHz float64) (cpuSec float64, threads int, ok bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, false
	}
	s := string(b)
	// comm (field 2) is parenthesised and may contain spaces/parens; fields after
	// the last ')' start at field 3 (state). field N -> rest[N-3].
	rp := strings.LastIndexByte(s, ')')
	if rp < 0 || rp+2 >= len(s) {
		return 0, 0, false
	}
	rest := strings.Fields(s[rp+2:])
	if len(rest) < 18 {
		return 0, 0, false
	}
	utime, e1 := strconv.ParseFloat(rest[11], 64) // field 14
	stime, e2 := strconv.ParseFloat(rest[12], 64) // field 15
	nthr, e3 := strconv.Atoi(rest[17])            // field 20
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, false
	}
	return (utime + stime) / userHz, nthr, true
}

// readRSS returns resident set size in pages (statm field 2).
func readRSS(pid int) float64 {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "statm"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[1], 64)
	return v
}
