//go:build unittests

package test

import "testing"

// The holdover cleanup used to accept a FREERUN-to-LOCKED line from the T-BC
// that was still running while the restored profile sat unapplied. This log
// is that sequence: the old clock is LOCKED, the restore registers a new
// clock, and that clock stays uninitialized.
const restoredTBCLog = `
AddClock: registered T-BC clock for config ptp4l.1.config
T-BC[1797692422]:[ptp4l.1.config] ens1f0 offset 0 T-BC-STATUS s2
BC FSM: FREERUN to LOCKED
AddClock: registered T-BC clock for config ptp4l.1.config
T-BC[0]:[ptp4l.1.config] ens1f0 offset 99999999999 T-BC-STATUS -2
T-BC[1797692484]:[ptp4l.1.config] ens1f0 offset 3 T-BC-STATUS -2
T-BC[1797692422]:[ptp4l.0.config] ens3f0 offset 0 T-BC-STATUS s2
`

func TestTBCLockedAfterAddClockIgnoresThePreviousClock(t *testing.T) {
	if tbcLockedAfterAddClock(restoredTBCLog, "ptp4l.1.config", 1) {
		t.Fatal("LOCKED status from the previous T-BC satisfied the restored-clock wait")
	}
}

func TestTBCLockedAfterAddClockAcceptsTheNewClock(t *testing.T) {
	log := restoredTBCLog + "T-BC[1797692600]:[ptp4l.1.config] ens1f0 offset 4 T-BC-STATUS s2\n"
	if !tbcLockedAfterAddClock(log, "ptp4l.1.config", 1) {
		t.Fatal("LOCKED status after the new registration was not accepted")
	}
}

func TestTBCLockedAfterAddClockBaselineIncludesTheOldClock(t *testing.T) {
	if !tbcLockedAfterAddClock(restoredTBCLog, "ptp4l.1.config", 0) {
		t.Fatal("a zero baseline should still see the previous clock's LOCKED status")
	}
}

func TestLatestTBCStatusIsTheUninitializedClock(t *testing.T) {
	status, ok := latestTBCStatus(restoredTBCLog, "ptp4l.1.config")
	if !ok || status != "-2" {
		t.Fatalf("latest status = %q, ok=%v", status, ok)
	}
}

func TestLatestTBCStatusLocked(t *testing.T) {
	log := restoredTBCLog + "T-BC[1797692600]:[ptp4l.1.config] ens1f0 offset 4 T-BC-STATUS s2\n"
	status, ok := latestTBCStatus(log, "ptp4l.1.config")
	if !ok || status != tbcStatusLocked {
		t.Fatalf("latest status = %q, ok=%v", status, ok)
	}
}
