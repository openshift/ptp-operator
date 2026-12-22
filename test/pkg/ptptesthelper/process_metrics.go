package ptptesthelper

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/metrics"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/pods"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/testconfig"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	v1core "k8s.io/api/core/v1"
)

// processMetricsCurl scrapes the daemon metrics endpoint; -f fails HTTP
// errors and --max-time bounds each attempt.
const processMetricsCurl = "curl -fsS --max-time 10 " + pkg.MetricsEndPoint

// processMetricKey identifies a process metric series by its exact
// {node, config, process} labels.
type processMetricKey struct {
	node, config, process string
}

func (k processMetricKey) String() string {
	return fmt.Sprintf("process=%q config=%q node=%q", k.process, k.config, k.node)
}

// ProcessMetricsSnapshot holds one scrape's process_status gauges and
// process_restart_count counters. Map presence distinguishes a missing series
// from a valid 0, and deleting the last configured process can legitimately
// leave only retained counters.
type ProcessMetricsSnapshot struct {
	status   map[processMetricKey]float64
	restarts map[processMetricKey]float64
}

// parseProcessMetrics parses a Prometheus text exposition scrape into
// per-tuple status and restart-count maps. Unparsable, mistyped, duplicated
// or label-less process series and empty scrapes are explicit errors; a
// scrape with only retained counters is valid.
func parseProcessMetrics(metricsText string) (ProcessMetricsSnapshot, error) {
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(metricsText))
	if err != nil {
		return ProcessMetricsSnapshot{}, fmt.Errorf("parsing metrics exposition: %w", err)
	}
	if len(families) == 0 {
		return ProcessMetricsSnapshot{}, fmt.Errorf("empty metrics exposition")
	}
	snapshot := ProcessMetricsSnapshot{
		status:   map[processMetricKey]float64{},
		restarts: map[processMetricKey]float64{},
	}
	for _, family := range families {
		name := family.GetName()
		isCounter := name == metrics.OpenshiftPtpProcessRestartCount
		if !isCounter && name != metrics.OpenshiftPtpProcessStatus {
			continue
		}
		for _, m := range family.GetMetric() {
			var key processMetricKey
			for _, label := range m.GetLabel() {
				switch label.GetName() {
				case "node":
					key.node = label.GetValue()
				case "config":
					key.config = label.GetValue()
				case "process":
					key.process = label.GetValue()
				}
			}
			if key.node == "" || key.config == "" || key.process == "" {
				return ProcessMetricsSnapshot{}, fmt.Errorf("%s: missing node/config/process labels", name)
			}
			var value float64
			if isCounter {
				if m.GetCounter() == nil {
					return ProcessMetricsSnapshot{}, fmt.Errorf("%s%s is not a counter", name, key)
				}
				value = m.GetCounter().GetValue()
			} else {
				if m.GetGauge() == nil {
					return ProcessMetricsSnapshot{}, fmt.Errorf("%s%s is not a gauge", name, key)
				}
				value = m.GetGauge().GetValue()
			}
			series := snapshot.status
			if isCounter {
				series = snapshot.restarts
			}
			if _, dup := series[key]; dup {
				return ProcessMetricsSnapshot{}, fmt.Errorf("duplicate %s series for %s", name, key)
			}
			series[key] = value
		}
	}
	return snapshot, nil
}

// ScrapeProcessMetrics fetches one scrape of the daemon process metrics. A
// failed exec, failed curl or unparsable body is an explicit error, never an
// empty result.
func ScrapeProcessMetrics(pod *v1core.Pod) (ProcessMetricsSnapshot, error) {
	return scrapeProcessMetricsWithCommand(pod, processMetricsCurl)
}

func scrapeProcessMetricsWithCommand(pod *v1core.Pod, command string) (ProcessMetricsSnapshot, error) {
	stdout, _, err := pods.ExecCommand(client.Client, false, pod, pkg.PtpContainerName,
		[]string{"sh", "-c", command})
	if err != nil {
		return ProcessMetricsSnapshot{}, fmt.Errorf("scraping process metrics in pod %s: %w", pod.Name, err)
	}
	snapshot, err := parseProcessMetrics(stdout.String())
	if err != nil {
		return ProcessMetricsSnapshot{}, fmt.Errorf("parsing process metrics scrape from pod %s: %w", pod.Name, err)
	}
	return snapshot, nil
}

// ScrapeProcessMetricsAfterGMRemoval scrapes only once the standalone T-GM
// reports an applied empty config and no ts2phc child of the daemon remains.
func ScrapeProcessMetricsAfterGMRemoval(pod *v1core.Pod) (ProcessMetricsSnapshot, error) {
	const checkRemoval = `ready=$(curl -sS --max-time 5 http://127.0.0.1:8081/ready) || exit $?
if [ "$ready" != '503: No processes have started' ]; then
  printf 'expected applied empty T-GM config; /ready returned %s\n' "$ready" >&2
  exit 1
fi
`
	checkChildren := fmt.Sprintf(`pids=$(%s)
if [ -n "$pids" ]; then
  printf 'expected no ts2phc child of the daemon; found %%s\n' "$pids" >&2
  exit 1
fi
exec `, daemonChildPIDsCmd("ts2phc"))
	return scrapeProcessMetricsWithCommand(pod, checkRemoval+checkChildren+processMetricsCurl)
}

// ProcessRestartState is a baseline tuple with its restart count at capture.
type ProcessRestartState struct {
	key      processMetricKey
	Restarts float64
}

// baselineFromSnapshot selects every live (status UP) tuple of the named
// processes with its restart count; retained counters without a live status
// are never selected.
func baselineFromSnapshot(processes []string, snapshot ProcessMetricsSnapshot) ([]ProcessRestartState, error) {
	var baseline []ProcessRestartState
	for _, process := range processes {
		var keys []processMetricKey
		for key, status := range snapshot.status {
			if key.process == process && status == 1 {
				keys = append(keys, key)
			}
		}
		if len(keys) == 0 {
			return nil, fmt.Errorf("no live process_status tuple for %s", process)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].node != keys[j].node {
				return keys[i].node < keys[j].node
			}
			return keys[i].config < keys[j].config
		})
		for _, key := range keys {
			count, ok := snapshot.restarts[key]
			if !ok {
				return nil, fmt.Errorf("restart count missing for live tuple %s", key)
			}
			baseline = append(baseline, ProcessRestartState{key: key, Restarts: count})
		}
	}
	return baseline, nil
}

// CaptureProcessRestartBaselines returns every live (status UP) tuple of the
// named processes with its restart count. The first scrape settles
// immediately on the ready path; a not-yet-ready process retries against a
// bounded 10-minute deadline.
func CaptureProcessRestartBaselines(fullConfig testconfig.TestConfig, processes ...string) []ProcessRestartState {
	sample := func() ([]ProcessRestartState, error) {
		snapshot, err := ScrapeProcessMetrics(fullConfig.DiscoveredClockUnderTestPod)
		if err != nil {
			return nil, err
		}
		return baselineFromSnapshot(processes, snapshot)
	}
	if baseline, err := sample(); err == nil {
		return baseline
	}
	var baseline []ProcessRestartState
	Eventually(func() error {
		var err error
		baseline, err = sample()
		return err
	}, 10*time.Minute, 1*time.Second).Should(Succeed(),
		fmt.Sprintf("failed to capture a live process restart baseline for %s", strings.Join(processes, ", ")))
	return baseline
}

// RestartCountsAllZero reports whether every baseline tuple still counts
// zero recoveries.
func RestartCountsAllZero(baseline []ProcessRestartState) bool {
	for _, state := range baseline {
		if state.Restarts != 0 {
			return false
		}
	}
	return true
}

// CheckProcessesUp verifies every baseline tuple reports status UP.
func CheckProcessesUp(baseline []ProcessRestartState, snapshot ProcessMetricsSnapshot) error {
	for _, state := range baseline {
		status, ok := snapshot.status[state.key]
		if !ok {
			return fmt.Errorf("process status series for %s is missing", state.key)
		}
		if status != 1 {
			return fmt.Errorf("process status for %s is %g, not UP", state.key, status)
		}
	}
	return nil
}

// CheckProcessesNotUp verifies no baseline tuple still reports UP; the gauge
// may be absent or DOWN once the process stopped.
func CheckProcessesNotUp(baseline []ProcessRestartState, snapshot ProcessMetricsSnapshot) error {
	for _, state := range baseline {
		if status, ok := snapshot.status[state.key]; ok && status == 1 {
			return fmt.Errorf("process status for %s is still UP", state.key)
		}
	}
	return nil
}

// CheckProcessRestartCounts verifies every baseline tuple still exports a
// restart counter with exactly restartDelta more restarts than at baseline.
func CheckProcessRestartCounts(baseline []ProcessRestartState, snapshot ProcessMetricsSnapshot, restartDelta float64) error {
	for _, state := range baseline {
		count, ok := snapshot.restarts[state.key]
		if !ok {
			return fmt.Errorf("restart count series for %s is missing", state.key)
		}
		if count != state.Restarts+restartDelta {
			return fmt.Errorf("restart count for %s is %g, want exactly %g", state.key, count, state.Restarts+restartDelta)
		}
	}
	return nil
}

// WaitProcessRestartRecovery checks an exact +1 for the targeted processes.
// Optional dependencies must be UP but may have restarted independently.
func WaitProcessRestartRecovery(pod *v1core.Pod, baseline []ProcessRestartState, timeout time.Duration, alsoUp ...ProcessRestartState) {
	Eventually(func() error {
		snapshot, err := ScrapeProcessMetrics(pod)
		if err != nil {
			return err
		}
		if err := CheckProcessesUp(baseline, snapshot); err != nil {
			return err
		}
		if err := CheckProcessesUp(alsoUp, snapshot); err != nil {
			return err
		}
		return CheckProcessRestartCounts(baseline, snapshot, 1)
	}, timeout, 1*time.Second).Should(Succeed(),
		"processes did not recover UP with exactly one more counted restart")
}

// daemonChildPIDsCmd lists PIDs of the named process that are direct children
// of the daemon, so hostPID sharing cannot match unrelated node processes.
func daemonChildPIDsCmd(pattern string) string {
	return fmt.Sprintf(`daemon=$(pgrep -x ptp)
for p in $(pgrep -x '%s'); do [ -n "$daemon" ] && [ "$(awk '/^PPid:/{print $2}' /proc/$p/status)" = "$daemon" ] && echo $p; done; true`,
		pattern)
}

// daemonChildPIDs lists the named process's PIDs among the daemon's children.
func daemonChildPIDs(pod *v1core.Pod, process string) ([]string, error) {
	stdout, _, err := pods.ExecCommand(client.Client, false, pod, pkg.PtpContainerName,
		[]string{"sh", "-c", daemonChildPIDsCmd(processSignalPattern(process))})
	if err != nil {
		return nil, fmt.Errorf("listing %s processes in pod %s: %w", process, pod.Name, err)
	}
	return strings.Fields(stdout.String()), nil
}

func terminatePIDs(pod *v1core.Pod, pids []string) {
	// The lookup/kill exec gap is an accepted residual: PID reuse in that
	// window is not realistic on a single-daemon test node.
	args := append([]string{"kill", "-TERM"}, pids...)
	_, _, err := pods.ExecCommand(client.Client, true, pod, pkg.PtpContainerName, args)
	Expect(err).To(Succeed(), "signaling PIDs %v in pod %s", pids, pod.Name)
}

// TerminateProcess SIGTERMs every instance of the named process in the
// daemon container; a process that cannot be signaled fails the test.
func TerminateProcess(pod *v1core.Pod, process string) {
	pids, err := daemonChildPIDs(pod, process)
	Expect(err).To(BeNil(), fmt.Sprintf("finding %s processes in pod %s", process, pod.Name))
	Expect(pids).NotTo(BeEmpty(),
		"no %s process found among the daemon's children in pod %s", process, pod.Name)
	terminatePIDs(pod, pids)
}

// TerminateSingleProcessByPID signals the observed child, not a replacement.
func TerminateSingleProcessByPID(pod *v1core.Pod, process string) {
	pids, err := daemonChildPIDs(pod, process)
	Expect(err).To(Succeed(), "finding %s processes in pod %s", process, pod.Name)
	Expect(pids).To(HaveLen(1),
		"expected exactly one %s process among the daemon's children in pod %s, got %v",
		process, pod.Name, pids)
	terminatePIDs(pod, pids)
}

func processSignalPattern(process string) string {
	if process == "phc2sys" {
		// Netdevsim's wrapper changes argv[0], but pkill -x matches comm.
		return `phc2sys(\.real)?`
	}
	return regexp.QuoteMeta(process)
}

// PtpContainerID returns the container ID of the linuxptp container in the
// daemon pod; a replaced pod or container resets process_restart_count.
func PtpContainerID(pod *v1core.Pod) string {
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		if status.Name == pkg.PtpContainerName {
			Expect(status.ContainerID).NotTo(BeEmpty(),
				"no container ID reported for %s in pod %s", pkg.PtpContainerName, pod.Name)
			return status.ContainerID
		}
	}
	Fail(fmt.Sprintf("no container status for %s in pod %s", pkg.PtpContainerName, pod.Name))
	return ""
}
