#!/usr/bin/env bash
# Pipe Ginkgo -v output through this script to bracket each spec's streamed
# output with accurate START and DONE banners.
#
# Raw -v grammar (ginkgo CLI, serial run) that this script is built against,
# verified on the vendored ginkgo v2.28.1 and against live suite captures:
#
#   passing/failing spec:
#     ------ delimiter
#     <title "name [Serial]">          <- at spec START (WillRun)
#     </path/to/file.go:line>          <- source location, still at spec START
#     <streamed By()/GinkgoWriter>     <- live, while the spec runs
#     <bullet "• [d seconds]">         <- at spec END (DidRun)
#     ------ delimiter
#   pending spec (and skipped specs when not silenced):
#     <bullet "P [PENDING]"/"S [SKIPPED] [d seconds]">   <- chunk begins at END
#     <title>
#     </path/to/file.go:line>
#   silently skipped specs (SilenceSkips=true) emit nothing at all.
#
# The previous version of this script printed the START banner at the title of
# the PREVIOUS spec's still-open block whenever the current spec's status was
# not yet known, which - because silently skipped specs never produce a status
# bullet - made every banner after the first skip land one whole spec late,
# with each spec's duration bullet ending up on the previous spec's DONE
# banner. Banners and verdicts drifted exactly one spec after any run
# containing skips, i.e. virtually every run. This version emits banners
# strictly on chunk arrival, so they are always adjacent to the right output:
#
#   ━━━ block
#   🟢 START  <name> — file:loc
#   <streamed output of exactly this spec>
#   ✅ DONE   <STATUS> [— duration]
#   ━━━ block ...
#
# Skipped/pending end-chunks become a single one-line DONE banner (there is no
# streamed output to bracket). Failure markers streamed by the spec itself
# escalate its verdict; the end bullet confirms it.
#
# Assumes the reporter's SilenceSkips=true (run-tests.sh default): the live
# "[SKIPPED] in [It|BeforeEach] ..." emits are suppressed from the output here
# but count towards... nothing, since the skipped specs produce no banners.
# Ginkgo --- delimiters are suppressed; ━━━ blocks separate specs instead.
# End-of-suite summary lines ("name [Serial] PASSED") are not titles and pass
# through untouched.

set -euo pipefail

SPEC_SEP='━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━'

strip_ansi() {
	LC_ALL=C printf '%s' "$1" | LC_ALL=C sed -E $'s/\033\[[0-9;]*[A-Za-z]//g'
}

to_lower() {
	LC_ALL=C tr '[:upper:]' '[:lower:]' <<<"$1"
}

is_delimiter_line() {
	local p="$1"
	p="${p//$'\r'/}"
	p="${p#"${p%%[![:space:]]*}"}"
	p="${p%"${p##*[![:space:]]}"}"
	[[ ${#p} -ge 20 ]] || return 1
	[[ "$p" == *---* ]] || return 1
	[[ "$p" =~ ^[-[:space:]]+$ ]]
}

# Spec titles: contain "[serial]"/"[parallel]" and do not end with a status
# word (the end-of-suite summary lists do, e.g. "name [Serial] PASSED").
is_headline_line() {
	local plain="$1"
	local pl
	pl="$(to_lower "$plain")"
	if [[ "$pl" =~ \[serial\][[:space:]]+(passed|skipped|failed|pending)[[:space:]]*$ ]]; then
		return 1
	fi
	if [[ "$pl" =~ \[parallel\][[:space:]]+(passed|skipped|failed|pending)[[:space:]]*$ ]]; then
		return 1
	fi
	[[ "$pl" == *"[serial]"* || "$pl" == *"[parallel]"* ]] || return 1
	if [[ "$plain" =~ ^[[:space:]] ]]; then
		return 0
	fi
	case "$plain" in
	\[*) return 0 ;;
	esac
	return 1
}

# Live-streamed skip/pending emitters (suppressed from output).
is_ginkgo_emit_skip_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*\[SKIPPED\][[:space:]]+in[[:space:]]+\[[^]]+\][[:space:]]*- ]]
}

is_ginkgo_emit_pending_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*P[[:space:]]+\[PENDING\] ]]
}

# Verdict markers streamed while a spec runs (failure dumps). The end-of-spec
# bullet later confirms or escalates these.
infer_status_update() {
	local plain="$1"
	if [[ "$plain" == *'[FAILED]'* || "$plain" == *'FAIL!'* || "$plain" == *'--- FAIL:'* || "$plain" == *[Pp][Aa][Nn][Ii][Cc]:* ]]; then
		echo FAILED
		return
	fi
	echo ""
}

# Ginkgo By() lines look like: "  STEP: <content> @ <timestamp>"
is_step_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*STEP:[[:space:]] ]]
}

is_location_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*[^[:space:]]+\.[-[:alnum:]_]+:[0-9]+[[:space:]]*$ ]]
}

# Suite-summary lines at the end of the run.
is_suite_summary_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*(Ran[[:space:]][0-9]+[[:space:]]of|SUCCESS!|FAIL!|Summarizing|Test[[:space:]]Suite|Ginkgo[[:space:]]ran) ]]
}

is_after_suite_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*\[(AfterSuite|SynchronizedAfterSuite)\]([[:space:]]|$) ]]
}

# --- terminal colors ---------------------------------------------------------------

bold_text() {
	local text="$1"
	if [[ -n "${NO_COLOR:-}" ]]; then
		printf '%s' "$text"
		return
	fi
	printf '\033[1;97m%s\033[0m' "$text"
}

dim_text() {
	local text="$1"
	if [[ -n "${NO_COLOR:-}" ]]; then
		printf '%s' "$text"
		return
	fi
	printf '\033[90m%s\033[0m' "$text"
}

name_colored() {
	local text="$1"
	if [[ -n "${NO_COLOR:-}" ]]; then
		printf '%s' "$text"
		return
	fi
	printf '\033[1;38;5;166m%s\033[0m' "$text"
}

status_colored() {
	local word="$1"
	if [[ -n "${NO_COLOR:-}" ]]; then
		printf '%s' "$word"
		return
	fi
	case "$word" in
	PASSED) printf '\033[1;32m%s\033[0m' "$word" ;;
	FAILED) printf '\033[1;31m%s\033[0m' "$word" ;;
	PENDING) printf '\033[1;33m%s\033[0m' "$word" ;;
	SKIPPED) printf '\033[1;34m%s\033[0m' "$word" ;;
	*) printf '\033[1m%s\033[0m' "$word" ;;
	esac
}

print_step_line() {
	local plain="$1"
	if [[ -n "${NO_COLOR:-}" ]]; then
		printf '%s\n' "$plain"
		return
	fi
	# Keep indent, color "STEP:" magenta bold, bold the step content, dim timestamp.
	local indent content rest
	indent="${plain%%STEP:*}"
	rest="${plain#"${indent}STEP:"}"
	rest="${rest#"${rest%%[![:space:]]*}"}"
	if [[ "$rest" =~ ^(.*)[[:space:]]+@[[:space:]]+(.+)$ ]]; then
		content="${BASH_REMATCH[1]}"
		printf '%s\033[1;35mSTEP:\033[0m \033[1;97m%s\033[0m \033[90m@ %s\033[0m\n' \
			"$indent" "$content" "${BASH_REMATCH[2]}"
	else
		printf '%s\033[1;35mSTEP:\033[0m \033[1;97m%s\033[0m\n' "$indent" "$rest"
	fi
}

# Print the collected source location, shrunk to basename:line for readability.
print_location() {
	local loc="$1"
	loc="$(strip_ansi "$loc")"
	loc="${loc#"${loc%%[![:space:]]*}"}"
	loc="${loc%"${loc##*[![:space:]]}"}"
	local base="${loc##*/}"
	printf ' '
	dim_text "—"
	printf ' '
	dim_text "$base"
}

# --- spec block state machine -------------------------------------------------------
#
# 0 IDLE      between spec blocks (suite prelude, summary)
# 1 TITLE_SEEN  spec just started; the location line is expected next
# 2 IN_SPEC   spec running; streamed lines pass through; the end bullet closes
#              (a skip-while-running bullet is held so the redundant end-chunk
#              title+location can be consumed into the same block)
# 3 BULLET_HELD  a skip/pending end-chunk began; expecting its title
# 4 SKIP_LOC  skip/pending title seen; expecting the location to complete it
# 5 SKIP_CHUNK_IN_SPEC  held skip/pending bullet of a running block; expecting
#              the redundant end-chunk title, then its location
chunk_state=0
spec_name=""      # title of the spec currently in the block
spec_status=""    # rolling verdict escalated by streamed failure markers
bullet_status=""  # verdict carried by a chunk bullet
bullet_duration=""
need_leading_seps=true # the first banner opens the first ━━━ block; later
                       # blocks are closed by each DONE banner's trailing one
summary_mode=false     # once the end-of-suite summary starts, banner logic is
                       # disabled and everything passes through untouched

# Recognized chunk bullets (ginkgo CLI):
#   • [12.345 seconds]             -> PASSED
#   • [FAILED] [0.552 seconds]     -> FAILED
#   • [TIMEDOUT]/[PANICKED]/[INTERRUPTED]/[ABORTED] ... -> FAILED
#   ✓ [FLAKEY] [13.8 seconds]      -> PASSED (passed on a flake retry)
#   ↺ [FLAKEY TEST - TOOK 2 ATTEMPTS TO PASS] [0.0 seconds] -> PASSED
#   ↺ ... TO FAIL                  -> FAILED
#   S [SKIPPED] [0.000 seconds]    -> SKIPPED
#   P [PENDING]                    -> PENDING
parse_bullet_line() {
	local plain="$1"
	[[ "$plain" =~ ^[[:space:]]*(•|✓|↺|S|P|✗)[[:space:]]*\[ ]] || return 1
	bullet_duration=""
	case "$plain" in
	*'[FAILED]'*)            bullet_status=FAILED ;;
	*'[TIMEDOUT]'*)          bullet_status=FAILED ;;
	*'[PANICKED'*)           bullet_status=FAILED ;;
	*'[INTERRUPTED]'*)       bullet_status=FAILED ;;
	*'[ABORTED]'*)           bullet_status=FAILED ;;
	*'ATTEMPTS TO FAIL'*)    bullet_status=FAILED ;;
	*'[SKIPPED]'*)           bullet_status=SKIPPED ;;
	*'[PENDING]'*)           bullet_status=PENDING ;;
	*'[FLAKEY]'*|*'FLAKEY'*)  bullet_status=PASSED ;;
	*)                       bullet_status=PASSED ;;
	esac
	if [[ "$plain" =~ \[[0-9.]+[[:space:]]seconds\] ]]; then
		bullet_duration="${BASH_REMATCH[0]}"
		bullet_duration="${bullet_duration#[}"
		bullet_duration="${bullet_duration%]}"
	fi
	return 0
}

emit_start_banner() {
	if [[ "$need_leading_seps" == true ]]; then
		printf '%s\n%s\n%s\n' "${SPEC_SEP}" "${SPEC_SEP}" "${SPEC_SEP}"
		need_leading_seps=false
	fi
	printf '🟢 '
	bold_text "START"
	printf '  '
	name_colored "$spec_name"
	if [[ -n "${1:-}" ]]; then
		print_location "$1"
	fi
	printf '\n'
}

finish_done_status() {
	local status="$bullet_status"
	# The end-of-spec bullet is authoritative: a flake-retried spec streams
	# failure markers for its failed attempt but its final bullet reports the
	# real outcome. Streamed markers only fill a verdict in when the stream
	# is truncated before the bullet arrives.
	if [[ -z "$status" ]]; then
		status="$spec_status"
	fi
	if [[ -z "$status" ]]; then
		status="PASSED"
	fi

	# A skip/pending end-chunk that became a one-line banner still needs the
	# block separator normally opened by a START banner.
	if [[ "$need_leading_seps" == true ]]; then
		printf '%s\n%s\n%s\n' "${SPEC_SEP}" "${SPEC_SEP}" "${SPEC_SEP}"
	fi
	need_leading_seps=false

	local done_icon='✅'
	case "$status" in
	FAILED)  done_icon='❌' ;;
	SKIPPED) done_icon='⏭️ ' ;;
	PENDING) done_icon='⏸️ ' ;;
	esac
	printf '%s ' "$done_icon"
	bold_text "DONE"
	printf '   '
	name_colored "$spec_name"
	printf '  '
	status_colored "$status"
	if [[ -n "$bullet_duration" ]]; then
		printf ' '
		dim_text "—"
		printf ' '
		dim_text "$bullet_duration"
	fi
	if [[ -n "${1:-}" ]]; then
		print_location "$1"
	fi
	printf '\n'
	printf '%s\n%s\n%s\n' "${SPEC_SEP}" "${SPEC_SEP}" "${SPEC_SEP}"

	chunk_state=0
	spec_name=""
	spec_status=""
	bullet_status=""
	bullet_duration=""
}

process_line() {
	local line="$1"
	local plain upd
	plain="$(strip_ansi "$line")"
	plain="${plain%$'\r'}"

	# Once the end-of-suite summary begins ("Ran N of M", "Summarizing", …)
	# there are no more spec chunks: echo the rest verbatim so failure lists
	# and their code locations cannot be mistaken for spec titles.
	if [[ "$summary_mode" == true ]]; then
		printf '%s\n' "$line"
		return
	fi
	if is_suite_summary_line "$plain"; then
		summary_mode=true
		printf '%s\n' "$line"
		return
	fi
	if is_delimiter_line "$plain"; then
		# Ginkgo --- delimiters decorate every chunk; a ━━━ block is printed
		# before each START and after each DONE instead.
		return
	fi

	case "$chunk_state" in
	1)
		# Spec just started: its title block ends with the source location.
		if is_location_line "$plain"; then
			emit_start_banner "$plain"
			chunk_state=2
			spec_status=""
			return
		fi
		# Unexpected: emit the START without a location and reprocess the line.
		emit_start_banner ""
		chunk_state=2
		spec_status=""
		process_line "$line"
		return
		;;
	2)
		# A running spec that called Skip() has no DidRun bullet when skips are
		# silenced. Normally the next spec headline closes it; if this was the
		# last visible spec, Ginkgo proceeds directly to AfterSuite instead.
		# Close it before passing the suite hook through, rather than leaving
		# the stale spec open until EOF (and printing its DONE after AfterSuite).
		if is_after_suite_line "$plain"; then
			finish_done_status
			process_line "$line"
			return
		fi
		if parse_bullet_line "$plain"; then
			if [[ "$bullet_status" == SKIPPED || "$bullet_status" == PENDING ]]; then
				# A spec skipped while running still gets a redundant end-chunk
				# (title + location + reason). Consume it before closing the block
				# so its title cannot open a spurious second block.
				chunk_state=5
				return
			fi
			finish_done_status
			return
		fi
		if is_headline_line "$plain"; then
			# Defensive: a title while a block is open (missing bullet, e.g. a
			# truncated attempt). Close the block and open the new one.
			finish_done_status
			process_line "$line"
			return
		fi
		upd="$(infer_status_update "$plain")"
		if [[ -n "$upd" ]]; then
			spec_status="$upd"
		fi
		if is_ginkgo_emit_skip_line "$plain"; then
			# A skip taken while the spec was running (e.g. Skip() inside
			# It/BeforeEach) emits the live marker, and with SilenceSkips the
			# end-of-spec bullet is suppressed, so keep the verdict here or
			# the open block would close as PASSED. A streamed FAILED marker
			# stays authoritative.
			[[ "$spec_status" == FAILED ]] || spec_status=SKIPPED
			return
		fi
		if is_ginkgo_emit_pending_line "$plain"; then
			[[ "$spec_status" == FAILED ]] || spec_status=PENDING
			return
		fi
		if is_step_line "$plain"; then
			print_step_line "$plain"
			return
		fi
		printf '%s\n' "$line"
		return
		;;
	3)
		# A skip/pending bullet arrived with no open block: the chunk's
		# title comes next.
		if is_headline_line "$plain"; then
			spec_name="$plain"
			chunk_state=4
			return
		fi
		# Not a title after all: replay the held bullet, pass the line.
		printf '%s\n' "$line"
		chunk_state=0
		return
		;;
	4)
		# Skip/pending chunk ends with the source location: fold it into the
		# combined banner. Anything else closes the banner without one.
		if is_location_line "$plain"; then
			finish_done_status "$plain"
		else
			finish_done_status
			process_line "$line"
		fi
		return
		;;
	5)
		# The redundant end-chunk of a spec skipped while its block was open:
		# first its title, then its location. Consume both, close the block.
		if is_headline_line "$plain"; then
			chunk_state=6
			return
		fi
		# No end-chunk (silenced): close on the held bullet, reprocess the line.
		finish_done_status
		process_line "$line"
		return
		;;
	6)
		if is_location_line "$plain"; then
			finish_done_status
		else
			finish_done_status
			process_line "$line"
		fi
		return
		;;
	esac

	# chunk_state == 0: IDLE. Suite prelude, summary, or the start of a chunk.
	if is_headline_line "$plain"; then
		spec_name="$plain"
		chunk_state=1
		return
	fi
	if parse_bullet_line "$plain"; then
		if [[ "$bullet_status" == SKIPPED || "$bullet_status" == PENDING ]]; then
			chunk_state=3
			return
		fi
		# A pass/fail bullet with no open block (e.g. a stream we failed to
		# recognize): pass it through raw rather than invent a banner.
		printf '%s\n' "$line"
		bullet_status=""
		bullet_duration=""
		return
	fi
	if is_suite_summary_line "$plain"; then
		printf '%s\n' "$line"
		return
	fi
	if is_ginkgo_emit_skip_line "$plain" || is_ginkgo_emit_pending_line "$plain"; then
		return
	fi
	if is_step_line "$plain"; then
		print_step_line "$plain"
		return
	fi
	printf '%s\n' "$line"
}

while IFS= read -r line || [[ -n "${line}" ]]; do
	process_line "$line"
done

# Flush anything still open (e.g. a truncated stream).
case "$chunk_state" in
2 | 3 | 4 | 5 | 6) finish_done_status ;;
1)
	emit_start_banner ""
	;;
esac
