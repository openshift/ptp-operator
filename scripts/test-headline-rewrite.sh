#!/usr/bin/env bash
# Self-test for ginkgo-headline-rewrite.sh.
#
# Feeds synthetic Ginkgo -v (serial CLI) streams - mirroring the verified raw
# grammar:
#   passing/failing spec: [title][location] at spec START, streamed output,
#                         bullet ("• [d seconds]" / "• [FAILED] ...") at END
#   pending/silenced-skip: [bullet][title][location] chunk at spec END
# and asserts that banners bracket the right output with the right verdicts.
#
# Run: ./scripts/test-headline-rewrite.sh

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REWRITE="${SCRIPT_DIR}/ginkgo-headline-rewrite.sh"

pass=0
fail=0
SEP='━'

note_fail() {
	fail=$((fail + 1))
	echo "FAIL: $1"
}
note_pass() {
	pass=$((pass + 1))
}

# order_ok "label" "regex1" "regex2" ... : first matches appear in file
# order, and each regex must match AFTER the previous one's match line.
order_ok() {
	local what="$1"; shift
	local prev=0 idx re
	for re in "$@"; do
		idx="$(awk -v re="$re" -v start="$((prev + 1))" 'NR >= start && $0 ~ re { print NR; exit }' <<<"$out" 2>/dev/null)"
		if [[ -z "$idx" ]]; then
			note_fail "$what — /$re/ has no match after line $prev"
			return
		fi
		prev=$idx
	done
	note_pass
}

count_is() {
	local what="$1" want="$2" re="$3"
	local got
	got="$(grep -cE -- "$re" <<<"$out" || true)"
	if [[ "$got" == "$want" ]]; then
		note_pass
	else
		note_fail "$what — expected $want matches of /$re/, got $got"
	fi
}

run_fixture() {
	NO_COLOR=1 bash "$REWRITE" <<<"$1"
}

DELIM='------ginkgo-sample-delimiter-20161215164161-world------'

# --- fixture 1: prelude, passing spec, pending chunk, passing spec, summary ---
FIXTURE1="Running Suite: PTP e2e integration tests
=====================================================================
Random Seed: 1234

Will run 3 of 91 specs
[BeforeSuite]
/root/ptp-operator/test/conformance/serial/serial_suite_test.go:46
INFO   prelude line one
${DELIM}
[tgm-serial] Alpha Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:111
  STEP: alpha step one @ 12/10/26 10:00:00.000
INFO   [Dec 10 10:00:01][ptp.go: 1] alpha info line
• [13.500 seconds]
${DELIM}
P [PENDING]
[tgm-serial] Beta Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:222
${DELIM}
[tgm-serial] Gamma Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:333
  STEP: gamma step one @ 12/10/26 10:00:15.000
INFO   [Dec 10 10:00:16][ptp.go: 1] gamma info line
• [2.500 seconds]
${DELIM}

Ran 3 of 91 Specs in 15.000 seconds
SUCCESS! -- 2 Passed | 0 Failed | 0 Pending | 1 Skipped
"

out="$(run_fixture "$FIXTURE1")"
order_ok "fix1: alpha block brackets its own output" \
	"INFO   prelude line one" \
	"START.*Alpha Spec.*ptp\.go:111" \
	"STEP: alpha step one" \
	"alpha info line" \
	"DONE.*Alpha Spec.*PASSED.*13\.500 seconds"
order_ok "fix1: pending is a one-line banner between blocks" \
	"DONE.*Alpha Spec" \
	"DONE.*Beta Spec.*PENDING" \
	"START.*Gamma Spec.*ptp\.go:333" \
	"STEP: gamma step one" \
	"gamma info line" \
	"DONE.*Gamma Spec.*PASSED.*2\.500 seconds" \
	"Ran 3 of 91"
count_is "fix1: exactly 2 START banners" 2 "START"
count_is "fix1: bullet lines are consumed into banners" 0 "• \[[0-9]"
count_is "fix1: location lines are consumed into banners" 0 "^[[:space:]]*/.*ptp\.go:[0-9]+[[:space:]]*$"
count_is "fix1: no pending-chunk pass-through leftovers" 0 "^\[tgm-serial\] (Alpha|Beta|Gamma)"
order_ok "fix1: summary not preceded by a banner after last DONE" \
	"DONE.*Gamma Spec" \
	"SUCCESS! -- 2 Passed"
count_is "fix1: suite summary passes through" 1 "SUCCESS! -- 2 Passed"

# --- fixture 2: silently-skipped spec (no chunk at all) -------------------------
FIXTURE2="${DELIM}
[tgm-serial] Alpha Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:111
  STEP: alpha step one @ 12/10/26 10:01:00.000
• [1.000 seconds]
${DELIM}
  [SKIPPED] in [BeforeEach] - /root/ptp-operator/test/conformance/serial/ptp.go:200 @ 12/10/26 10:01:01.000
${DELIM}
[tgm-serial] Gamma Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:333
  STEP: gamma step one @ 12/10/26 10:01:02.000
• [2.000 seconds]
${DELIM}
Ran 3 of 91 Specs in 3.5 seconds
"

out="$(run_fixture "$FIXTURE2")"
order_ok "fix2: silent skip does not shift the next START" \
	"DONE.*Alpha Spec.*PASSED" \
	"START.*Gamma Spec" \
	"STEP: gamma step one" \
	"DONE.*Gamma Spec.*PASSED.*2\.000 seconds"
count_is "fix2: skip emitter suppressed" 0 "\[SKIPPED\] in \[BeforeEach\]"
count_is "fix2: still exactly 2 START banners" 2 "START"

# --- fixture 3: flake-retry spec (whole chunk: attempt failure, retry, flake bullet) ---
FIXTURE3="${DELIM}
[tgm-serial] Bad Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:300
  STEP: failing step @ 12/10/26 10:02:00.000
  [FAILED] in [It] - /root/ptp-operator/test/conformance/serial/ptp.go:301 @ 12/10/26 10:02:02.000

  Attempt #1 Failed.  Retrying ↺ @ 12/10/26 10:02:02.000

  STEP: retry passes now @ 12/10/26 10:02:03.000
↺ [FLAKEY TEST - TOOK 2 ATTEMPTS TO PASS] [1.000 seconds]
${DELIM}
Ran 1 of 91 Specs in 3.5 seconds
"

out="$(run_fixture "$FIXTURE3")"
order_ok "fix3: flake retry stays one block" \
	"START.*Bad Spec" \
	"STEP: failing step" \
	"FAILED. in .It." \
	"Attempt #1 Failed" \
	"STEP: retry passes now" \
	"DONE.*Bad Spec.*PASSED.*1\.000 seconds"
count_is "fix3: one block only for the flaky spec" 2 "START|DONE.*Bad Spec"

# --- fixture 4: truncated stream with failure markers reports FAILED ------------
FIXTURE4="${DELIM}
[tgm-serial] Odd Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:400
  [FAILED] in [It] - /root/ptp-operator/test/conformance/serial/ptp.go:401 @ 12/10/26 10:03:00.000
"

out="$(run_fixture "$FIXTURE4")"
count_is "fix4: truncated failure falls back to streamed markers" 1 \
	"DONE.*Odd Spec.*FAILED"

# --- fixture 5: end-of-suite summary lines are not titles -----------------------
FIXTURE5="${DELIM}
[tgm-serial] Alpha Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:111
  STEP: alpha step one @ 12/10/26 10:04:00.000
• [1.000 seconds]
${DELIM}
Summarizing 1 Failures:
[FAIL] [tgm-serial] Some Other Spec [Serial] FAILED [0.552 seconds]
/root/ptp-operator/test/conformance/serial/ptp.go:999
[tgm-serial] Another Spec [Serial] PASSED [x]

FAIL! -- 1 Passed | 1 Failed
"

out="$(run_fixture "$FIXTURE5")"
count_is "fix5: summary spec-list lines do not become banners" 1 "DONE"
count_is "fix5: summary lines pass through" 1 "Another Spec \[Serial\] PASSED \[x\]"

# --- fixture 7: spec skipped while running (redundant end-chunk same spec) ------
FIXTURE7="${DELIM}
[tgm-serial] Alpha Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:111
  STEP: alpha step one @ 12/10/26 10:06:00.000
• [1.000 seconds]
${DELIM}
[tgm-serial] Skip Me Not [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:200
  [SKIPPED] in [BeforeEach] - /root/ptp-operator/test/conformance/serial/ptp.go:201 @ 12/10/26 10:06:01.000
S [SKIPPED] [0.000 seconds]
[tgm-serial] [It] Skip Me Not [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:200

  [SKIPPED] skip reason text
  In [BeforeEach] at: /root/ptp-operator/test/conformance/serial/ptp.go:201 @ 12/10/26 10:06:01.000
${DELIM}
[tgm-serial] Gamma Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:333
  STEP: gamma step one @ 12/10/26 10:06:02.000
• [2.000 seconds]
${DELIM}
Ran 3 of 91 Specs in 3.5 seconds
"

out="$(run_fixture "$FIXTURE7")"
order_ok "fix7: skip end-chunk folds into its own block" \
	"DONE.*Alpha Spec.*PASSED" \
	"START.*Skip Me Not.*ptp\.go:200" \
	"DONE.*Skip Me Not.*SKIPPED" \
	"START.*Gamma Spec" \
	"STEP: gamma step one" \
	"DONE.*Gamma Spec.*PASSED"
count_is "fix7: no spurious block from the skip end-title" 3 "START"
count_is "fix7: skip reason text still visible" 1 "skip reason text"

# --- fixture 6: truncated stream flushes open blocks -----------------------------
FIXTURE6="${DELIM}
[tgm-serial] Cut Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:500
  STEP: cut short @ 12/10/26 10:05:00.000
"

out="$(run_fixture "$FIXTURE6")"
count_is "fix6: EOF flushes DONE for an open block" 1 "DONE.*Cut Spec"

# --- fixture 8: non-FAILED failure bullets classify as FAILED --------------------
FIXTURE8="${DELIM}
[tgm-serial] Slow Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:600
  STEP: slow step @ 12/10/26 10:07:00.000
• [TIMEDOUT] [1.000 minute]
${DELIM}
Ran 1 of 91 Specs in 60.5 seconds
"

out="$(run_fixture "$FIXTURE8")"
count_is "fix8: [TIMEDOUT] bullet classifies as FAILED" 1 "DONE.*Slow Spec.*FAILED"
count_is "fix8: [TIMEDOUT] bullet is not reported as PASSED" 0 "DONE.*Slow Spec.*PASSED"

# --- fixture 9: silenced skip while running leaves no end bullet -------------------
FIXTURE9="${DELIM}
[tgm-serial] Skip Run [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:700
  STEP: starting @ 12/10/26 10:08:00.000
  [SKIPPED] in [It] - /root/ptp-operator/test/conformance/serial/ptp.go:701 @ 12/10/26 10:08:01.000
${DELIM}
[tgm-serial] Alpha Spec [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:111
  STEP: alpha step one @ 12/10/26 10:08:02.000
• [1.000 seconds]
${DELIM}
Ran 2 of 91 Specs in 2.5 seconds
"

out="$(run_fixture "$FIXTURE9")"
order_ok "fix9: silenced skip-while-running closes as SKIPPED before next spec" \
	"START.*Skip Run.*ptp\.go:700" \
	"DONE.*Skip Run.*SKIPPED" \
	"START.*Alpha Spec"
count_is "fix9: silenced skip is not reported as PASSED" 0 "DONE.*Skip Run.*PASSED"
count_is "fix9: live skip marker is suppressed" 0 "\[SKIPPED\] in \[It\]"

# --- fixture 10: final silenced skip closes before AfterSuite -------------------
# There is no following spec headline to close the skipped spec. The suite hook
# is the next visible boundary, so its output must not appear inside that block
# or before a delayed DONE banner.
FIXTURE10="${DELIM}
[tgm-serial] Final Skip [Serial]
/root/ptp-operator/test/conformance/serial/ptp.go:800
  STEP: checking support @ 12/10/26 10:09:00.000
  [SKIPPED] in [It] - /root/ptp-operator/test/conformance/serial/ptp.go:801 @ 12/10/26 10:09:01.000
${DELIM}
[AfterSuite]
/root/ptp-operator/test/conformance/serial/serial_suite_test.go:66
INFO   AfterSuite cleanup
Ran 1 of 91 Specs in 2.5 seconds
"

out="$(run_fixture "$FIXTURE10")"
order_ok "fix10: final skipped spec closes before AfterSuite" \
	"START.*Final Skip" \
	"DONE.*Final Skip.*SKIPPED" \
	"\\[AfterSuite\\]" \
	"AfterSuite cleanup" \
	"Ran 1 of 91"
count_is "fix10: final skip DONE is emitted exactly once" 1 "DONE.*Final Skip"
count_is "fix10: AfterSuite location is passed through" 1 "serial_suite_test\\.go:66"

echo
echo "ginkgo-headline-rewrite.sh self-test: PASS=$pass FAIL=$fail"
[[ $fail -eq 0 ]]
