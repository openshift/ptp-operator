package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadPhasesAndRows(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "phases.csv", "phase,start_epoch_ms,end_epoch_ms\nlocked,1000,11000\n\nflap,11000,21000\n")
	writeFile(t, dir, "proc-usage.csv", "epoch_ms,pid,comm,cpu_pct,cpu_seconds,rss_bytes,threads\n"+
		"1000,10,ptp4l,,1.000,1048576,1\n"+
		"3000,10,ptp4l,5.00,1.100,1048576,1\n"+
		"short,line\n")

	phases, err := readPhases(filepath.Join(dir, "phases.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(phases) != 2 || phases[0] != (phase{"locked", 1000, 11000}) || phases[1].name != "flap" {
		t.Fatalf("unexpected phases: %+v", phases)
	}

	rows, err := readRows(filepath.Join(dir, "proc-usage.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows (malformed line skipped), got %d", len(rows))
	}
	if rows[0].hasCPU || !rows[1].hasCPU || rows[1].cpuPct != 5 {
		t.Fatalf("cpu_pct parsing wrong: %+v", rows)
	}
}

func TestWritePhaseAttribution(t *testing.T) {
	ph := phase{name: "locked", start: 10_000, end: 20_000} // 10s
	rows := []row{
		// Long-lived daemon, already running before the phase: only CPU inside
		// the phase counts (5.0 at the start, 5.5 at the end = 0.5s).
		{epoch: 9_000, pid: 1, comm: "ptp", cpuSec: 5.0},
		{epoch: 10_000, pid: 1, comm: "ptp", cpuSec: 5.0, rss: 2 << 20},
		{epoch: 19_000, pid: 1, comm: "ptp", cpuSec: 5.4, rss: 2 << 20, cpuPct: 8, hasCPU: true},
		// Short-lived pmc born inside the phase: baseline is 0, so its whole
		// 0.1s counts even though only one sample was seen.
		{epoch: 15_000, pid: 2, comm: "pmc", cpuSec: 0.1, rss: 1 << 20},
		// First sample after the phase: bounds the last interval.
		{epoch: 20_000, pid: 1, comm: "ptp", cpuSec: 5.5},
	}

	var b strings.Builder
	writePhase(&b, ph, rows)
	out := b.String()

	for _, want := range []string{
		"phase: locked   (10s, 3 samples)",
		"ptp(daemon)  5.00%  83.3%",
		"pmc          1.00%  16.7%",
		"TOTAL        6.00%  100.0%",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q; got:\n%s", want, out)
		}
	}
}

func TestPhaseCPUBoundaries(t *testing.T) {
	// Samples every 2s straddling both boundaries; the daemon burns 0.1s/s, so
	// the 10s phase should get exactly 1.0s, apportioning the partial intervals
	// (9.0-11.0 and 19.0-21.0) at each end.
	ph := phase{start: 10_000, end: 20_000}
	var rows []row
	for t := int64(9_000); t <= 21_000; t += 2_000 {
		rows = append(rows, row{epoch: t, pid: 1, comm: "ptp", cpuSec: 5 + 0.1*float64(t-9_000)/1000})
	}
	got := phaseCPU(ph, rows)[1].cpuSec
	if got < 0.999 || got > 1.001 {
		t.Fatalf("want 1.0s inside the phase, got %v", got)
	}
}

func TestPhaseCPUSamplerStartedLate(t *testing.T) {
	// The sampler's first sample lands after the phase starts. The daemon was
	// already running (it has 100s of CPU from before), so only its growth
	// after it was first observed counts; a process first seen in a later
	// sample was born then and counts in full.
	ph := phase{start: 10_000, end: 20_000}
	rows := []row{
		{epoch: 11_000, pid: 1, comm: "ptp", cpuSec: 100.0},
		{epoch: 13_000, pid: 1, comm: "ptp", cpuSec: 100.2},
		{epoch: 13_000, pid: 2, comm: "pmc", cpuSec: 0.05},
	}
	got := phaseCPU(ph, rows)
	if d := got[1].cpuSec; d < 0.199 || d > 0.201 {
		t.Errorf("pre-existing daemon: want 0.2s, got %v (earlier CPU attributed to the phase?)", d)
	}
	if d := got[2].cpuSec; d < 0.049 || d > 0.051 {
		t.Errorf("pmc born in phase: want 0.05s, got %v", d)
	}
}

func TestWritePhaseCPUOnlyFromBracketingSamples(t *testing.T) {
	// A 1s phase between two 2s samples: no in-phase rows, but the bracketing
	// samples still attribute CPU, so the binary must be listed (without
	// memory figures) rather than silently counted in TOTAL only.
	ph := phase{name: "short", start: 10_500, end: 11_500}
	rows := []row{
		{epoch: 10_000, pid: 1, comm: "ptp", cpuSec: 1.0},
		{epoch: 12_000, pid: 1, comm: "ptp", cpuSec: 1.2},
	}
	var b strings.Builder
	writePhase(&b, ph, rows)
	out := b.String()
	for _, want := range []string{"ptp(daemon)  10.00%  100.0%  -", "TOTAL        10.00%  100.0%"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q; got:\n%s", want, out)
		}
	}
}

func TestWritePhaseZeroCPUKeepsMemory(t *testing.T) {
	ph := phase{name: "idle", start: 0, end: 10_000}
	rows := []row{
		{epoch: 1_000, pid: 1, comm: "ptp4l", cpuSec: 2.0, rss: 4 << 20},
		{epoch: 9_000, pid: 1, comm: "ptp4l", cpuSec: 2.0, rss: 4 << 20},
	}
	var b strings.Builder
	writePhase(&b, ph, rows)
	out := b.String()
	for _, want := range []string{"(no CPU attributed in this phase)", "ptp4l   0.00%  0.0%", "4.0 MB"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q; got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "NaN") {
		t.Errorf("division by zero in output:\n%s", out)
	}
}

func TestWritePhaseNoCPU(t *testing.T) {
	var b strings.Builder
	writePhase(&b, phase{name: "idle", start: 0, end: 1000}, nil)
	if !strings.Contains(b.String(), "(no CPU attributed in this phase)") {
		t.Fatalf("unexpected output:\n%s", b.String())
	}
}
