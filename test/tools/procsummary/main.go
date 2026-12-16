// Command procsummary turns the raw per-process sampler output (proc-usage.csv)
// and phase boundaries (phases.csv) from a profiling bundle into a human-readable
// summary.txt: for each phase, how the PTP binaries (ptp4l/phc2sys/ts2phc/pmc/
// gpsd/… and the daemon) split the CPU, as both an absolute average CPU% and a
// share% of the phase's total PTP CPU, plus memory.
//
// Metric: CPU is attributed from the cumulative cpu_seconds column (per-pid delta
// over the phase, summed per binary) rather than averaging the instantaneous
// cpu_pct column — this correctly handles short-lived processes like pmc that only
// exist for part of a phase. Each pid's counter is linearly interpolated at the
// phase start and end from the samples bracketing them, so the partial sample
// intervals at the boundaries are apportioned rather than dropped or overcounted.
// A pid first seen after the sampler's first sample was born then (baseline 0);
// a pid present in the first sample already existed, so its first observed value
// is the baseline even if the sampler started after the phase did.
//
//	avg CPU% = binary_cpu_seconds / phase_duration_s * 100   (fraction of one core)
//	share%   = binary_cpu_seconds / total_cpu_seconds * 100   (sums to 100% per phase)
//
// Usage: procsummary <bundle-dir>   (reads <dir>/proc-usage.csv + <dir>/phases.csv,
// writes <dir>/summary.txt and prints it). Runnable off-box on any extracted bundle.
package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

type phase struct {
	name       string
	start, end int64 // epoch ms
}

type row struct {
	epoch  int64
	pid    int
	comm   string
	cpuPct float64
	hasCPU bool
	cpuSec float64
	rss    float64
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: procsummary <bundle-dir>")
		os.Exit(2)
	}
	dir := os.Args[1]
	phases, err := readPhases(filepath.Join(dir, "phases.csv"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR reading phases.csv: %v\n", err)
		os.Exit(1)
	}
	rows, err := readRows(filepath.Join(dir, "proc-usage.csv"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR reading proc-usage.csv: %v\n", err)
		os.Exit(1)
	}

	var b strings.Builder
	fmt.Fprintln(&b, "PTP per-binary resource usage by phase")
	if pod, node := clockUnderTest(dir); pod != "" {
		fmt.Fprintf(&b, "  clock-under-test: %s (%s)\n", pod, node)
	}
	fmt.Fprintln(&b, "  source: proc-usage.csv  |  CPU% = avg fraction of one core over the phase;")
	fmt.Fprintln(&b, "          SHARE% = that binary's portion of total PTP CPU in the phase")
	fmt.Fprintln(&b)

	for _, ph := range phases {
		writePhase(&b, ph, rows)
	}

	out := b.String()
	fmt.Print(out)
	if err := os.WriteFile(filepath.Join(dir, "summary.txt"), []byte(out), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR writing summary.txt: %v\n", err)
		os.Exit(1)
	}
}

func writePhase(b *strings.Builder, ph phase, rows []row) {
	durS := float64(ph.end-ph.start) / 1000
	if durS <= 0 {
		durS = 1
	}
	type commAgg struct {
		peakCPU        float64
		rssSum, rssMax float64
		rssN           int
	}
	comms := map[string]*commAgg{}
	samples := 0
	for _, r := range rows {
		if r.epoch < ph.start || r.epoch >= ph.end {
			continue
		}
		samples++
		ca := comms[r.comm]
		if ca == nil {
			ca = &commAgg{}
			comms[r.comm] = ca
		}
		if r.hasCPU && r.cpuPct > ca.peakCPU {
			ca.peakCPU = r.cpuPct
		}
		ca.rssSum += r.rss
		ca.rssMax = max(ca.rssMax, r.rss)
		ca.rssN++
	}

	cpuSecByComm := map[string]float64{}
	for _, pa := range phaseCPU(ph, rows) {
		if pa.cpuSec > 0 {
			cpuSecByComm[pa.comm] += pa.cpuSec
		}
	}
	var total float64
	for _, v := range cpuSecByComm {
		total += v
	}

	fmt.Fprintf(b, "phase: %-8s (%.0fs, %d samples)\n", ph.name, durS, samples)
	if total <= 0 {
		fmt.Fprintln(b, "  (no CPU attributed in this phase)")
		if len(comms) == 0 {
			fmt.Fprintln(b)
			return
		}
	}
	// Every binary with memory samples or CPU in the phase (CPU can come from
	// samples bracketing the phase alone), ordered by CPU desc, then name.
	names := make([]string, 0, len(comms))
	for c := range comms {
		names = append(names, c)
	}
	for c := range cpuSecByComm {
		if comms[c] == nil {
			names = append(names, c)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		if cpuSecByComm[names[i]] != cpuSecByComm[names[j]] {
			return cpuSecByComm[names[i]] > cpuSecByComm[names[j]]
		}
		return names[i] < names[j]
	})
	// share of total PTP CPU; zero when nothing was attributed
	share := func(cpuSec float64) float64 {
		if total <= 0 {
			return 0
		}
		return cpuSec / total * 100
	}

	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  BINARY\tCPU%\tSHARE%\tPEAK_CPU%\tAVG_RSS\tPEAK_RSS")
	for _, c := range names {
		cpuSec := cpuSecByComm[c]
		ca := comms[c]
		if ca == nil || ca.rssN == 0 { // CPU only from bracketing samples: no in-phase measurements
			fmt.Fprintf(tw, "  %s\t%.2f%%\t%.1f%%\t-\t-\t-\n", label(c), cpuSec/durS*100, share(cpuSec))
			continue
		}
		fmt.Fprintf(tw, "  %s\t%.2f%%\t%.1f%%\t%.2f%%\t%s\t%s\n",
			label(c), cpuSec/durS*100, share(cpuSec), ca.peakCPU,
			mb(ca.rssSum/float64(ca.rssN)), mb(ca.rssMax))
	}
	fmt.Fprintf(tw, "  %s\t%.2f%%\t%.1f%%\t\t\t\n", "TOTAL", total/durS*100, share(total))
	tw.Flush()
	fmt.Fprintln(b)
}

type pidCPU struct {
	comm   string
	cpuSec float64
}

// phaseCPU returns the CPU seconds each pid used within the phase (see the
// package doc for the boundary and baseline rules). rows must be in time order.
func phaseCPU(ph phase, rows []row) map[int]pidCPU {
	if len(rows) == 0 {
		return nil
	}
	samplerStart := rows[0].epoch
	type window struct {
		before, first, last, after *row // last before / first, last in / first after the phase
		preexisting                bool // present in the sampler's first sample
	}
	ws := map[int]*window{}
	for i := range rows {
		r := &rows[i]
		w := ws[r.pid]
		if w == nil {
			w = &window{preexisting: r.epoch == samplerStart}
			ws[r.pid] = w
		}
		switch {
		case r.epoch < ph.start:
			w.before = r
		case r.epoch < ph.end:
			if w.first == nil {
				w.first = r
			}
			w.last = r
		case w.after == nil:
			w.after = r
		}
	}

	// interp is the counter value at time t on the line through a and b.
	interp := func(a, b *row, t int64) float64 {
		if b.epoch == a.epoch {
			return b.cpuSec
		}
		return a.cpuSec + (b.cpuSec-a.cpuSec)*float64(t-a.epoch)/float64(b.epoch-a.epoch)
	}
	out := map[int]pidCPU{}
	for pid, w := range ws {
		// Nearest samples on each side of each boundary.
		startNext, endPrev := w.first, w.last
		if startNext == nil {
			startNext, endPrev = w.after, w.before // phase falls between two samples
		}
		if startNext == nil || endPrev == nil {
			continue // pid not alive during the phase
		}
		var startVal float64
		switch {
		case w.before != nil:
			startVal = interp(w.before, startNext, ph.start)
		case w.preexisting:
			startVal = startNext.cpuSec // sampler started late: earliest known value
		default:
			startVal = 0 // born during the phase
		}
		endVal := endPrev.cpuSec
		if w.after != nil {
			endVal = interp(endPrev, w.after, ph.end)
		}
		out[pid] = pidCPU{comm: startNext.comm, cpuSec: endVal - startVal}
	}
	return out
}

func label(comm string) string {
	if comm == "ptp" {
		return "ptp(daemon)"
	}
	return comm
}

func mb(bytes float64) string { return fmt.Sprintf("%.1f MB", bytes/(1024*1024)) }

func readPhases(path string) ([]phase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []phase
	sc := bufio.NewScanner(f)
	for i := 0; sc.Scan(); i++ {
		line := strings.TrimSpace(sc.Text())
		if i == 0 || line == "" {
			continue // header / blank
		}
		f := strings.Split(line, ",")
		if len(f) < 3 {
			continue
		}
		s, _ := strconv.ParseInt(f[1], 10, 64)
		e, _ := strconv.ParseInt(f[2], 10, 64)
		out = append(out, phase{name: f[0], start: s, end: e})
	}
	return out, sc.Err()
}

func readRows(path string) ([]row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []row
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for i := 0; sc.Scan(); i++ {
		line := sc.Text()
		if i == 0 || line == "" {
			continue // header: epoch_ms,pid,comm,cpu_pct,cpu_seconds,rss_bytes,threads
		}
		fs := strings.Split(line, ",")
		if len(fs) < 6 {
			continue
		}
		var r row
		r.epoch, _ = strconv.ParseInt(fs[0], 10, 64)
		r.pid, _ = strconv.Atoi(fs[1])
		r.comm = fs[2]
		if fs[3] != "" {
			r.cpuPct, _ = strconv.ParseFloat(fs[3], 64)
			r.hasCPU = true
		}
		r.cpuSec, _ = strconv.ParseFloat(fs[4], 64)
		r.rss, _ = strconv.ParseFloat(fs[5], 64)
		out = append(out, r)
	}
	return out, sc.Err()
}

// clockUnderTest best-effort reads CLOCK_UNDER_TEST_POD/NODE from ptp-configure.out.
func clockUnderTest(dir string) (pod, node string) {
	b, err := os.ReadFile(filepath.Join(dir, "ptp-configure.out"))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "CLOCK_UNDER_TEST_POD="); ok {
			pod = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "CLOCK_UNDER_TEST_NODE="); ok {
			node = strings.TrimSpace(v)
		}
	}
	return pod, node
}
