package ptphelper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	. "github.com/onsi/gomega"
	"github.com/openshift/library-go/pkg/config/clusterstatus"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	v1core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/pointer"

	ptpv1 "github.com/k8snetworkplumbingwg/ptp-operator/api/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/pods"

	configv1 "github.com/openshift/api/config/v1"
	l2lib "github.com/redhat-cne/l2discovery-lib"
	l2exports "github.com/redhat-cne/l2discovery-lib/exports"
	solver "github.com/redhat-cne/l2discovery-lib/pkg/graphsolver"
	ctrl "sigs.k8s.io/controller-runtime"
)

func GetPodWithLabel(label *string, nodeName *string) ([]*corev1.Pod, error) {
	res := make([]*corev1.Pod, 0)
	ptpPods, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
	if err != nil {
		return res, err
	}
	for i := range ptpPods.Items {
		pod := &ptpPods.Items[i]
		isPodFound, err := pods.HasPodLabelOrNodeName(pod, label, nodeName)
		if err != nil {
			return res, fmt.Errorf("could not check pod role (label=%q, node=%q): %w", pkg.PtrStringOrDefault(label, "<nil>"), pkg.PtrStringOrDefault(nodeName, "<nil>"), err)
		}
		if !isPodFound {
			continue
		}
		res = append(res, pod)
	}
	return res, nil
}

func findMatchingPod(label *string, nodeName *string) (*corev1.Pod, error) {
	var lastErr error
	deadline := time.Now().Add(pkg.TimeoutIn3Minutes)
	for attempt := 1; ; attempt++ {
		foundPods, err := GetPodWithLabel(label, nodeName)
		if err != nil {
			lastErr = err
		} else if len(foundPods) == 0 {
			lastErr = fmt.Errorf("no PTP pods found for label=%q node=%q", pkg.PtrStringOrDefault(label, "<nil>"), pkg.PtrStringOrDefault(nodeName, "<nil>"))
		} else {
			return foundPods[0], nil
		}

		if time.Now().After(deadline) {
			return nil, lastErr
		}
		logrus.Infof("findMatchingPod attempt %d failed: %v, retrying...", attempt, lastErr)
		time.Sleep(pkg.Timeout10Seconds)
	}
}

func GetProfileLogID(ptpConfigName string, profileName string, label *string, nodeName *string) (string, error) {
	const logIDRegex = `(?m).*?Ptp4lConf: #profile: %s(.|\n)*?message_tag \[(.*)\]`
	const logIDIndex = 2

	if ptpConfigName == "" {
		return "", fmt.Errorf("ptp config name is required")
	}
	if profileName == "" {
		return "", fmt.Errorf("profile name is required")
	}

	renderedRegex := fmt.Sprintf(logIDRegex, ProfileNameMatchPattern(ptpConfigName, profileName))
	var lastErr error
	deadline := time.Now().Add(pkg.TimeoutIn3Minutes)
	for attempt := 1; ; attempt++ {
		pod, err := findMatchingPod(label, nodeName)
		if err != nil {
			lastErr = fmt.Errorf("finding pod for profile %s: %w", profileName, err)
		} else {
			matches, err := pods.GetPodLogsRegex(pod.Namespace,
				pod.Name, pkg.PtpContainerName,
				renderedRegex, false, pkg.TimeoutIn1Minute)
			if err != nil {
				lastErr = fmt.Errorf("could not get any profile line, err=%s", err)
			} else if len(matches) == 0 || len(matches[len(matches)-1]) <= logIDIndex {
				lastErr = fmt.Errorf("profile log id not found for %s in pod %s/%s", profileName, pod.Namespace, pod.Name)
			} else {
				id := matches[len(matches)-1][logIDIndex]
				if id == "" {
					lastErr = fmt.Errorf("empty profile log id for %s in pod %s/%s", profileName, pod.Namespace, pod.Name)
				} else {
					return id, nil
				}
			}
		}

		if time.Now().After(deadline) {
			pod, podErr := findMatchingPod(label, nodeName)
			if podErr == nil {
				configPath, err := GetConfigForProfileFromVarRun(ProfileNameMatchPattern(ptpConfigName, profileName), pod, pkg.PtpContainerName)
				if err == nil {
					return filepath.Base(configPath), nil
				}
			}
			return "", lastErr
		}
		logrus.Infof("GetProfileLogID attempt %d failed for profile=%s ptpConfig=%s: %v, retrying...", attempt, profileName, ptpConfigName, lastErr)
		time.Sleep(pkg.Timeout10Seconds)
	}
}

// configFileFromLogID derives the ptp4l config file path from a profile log ID.
// The log ID may contain a level suffix (e.g. "ptp4l.0.config:{level}"); only
// the part before the colon is used as the filename.
func configFileFromLogID(logID string) string {
	if idx := strings.Index(logID, ":"); idx != -1 {
		logID = logID[:idx]
	}
	return "/var/run/" + logID
}

// getClockIDViaPMC runs "pmc GET PARENT_DATA_SET" against the given ptp4l config
// file inside the linuxptp-daemon pod and returns the value of the requested
// field (e.g. "grandmasterIdentity" or "parentPortIdentity").
func getClockIDViaPMC(pod *corev1.Pod, configFile, field string) (string, error) {
	// Handle special case for extracting clock ID from port identity.
	// PMC output shows "parentPortIdentity" as "clockIdentity-portNumber"
	// When field is "parentPortIdentity.clockIdentity", we need to:
	// 1. Query for "parentPortIdentity"
	// 2. Extract the clock ID portion (everything before the hyphen)
	queryField := field
	var needsClockIDExtraction bool
	if field == "parentPortIdentity.clockIdentity" {
		queryField = "parentPortIdentity"
		needsClockIDExtraction = true
	}

	re := regexp.MustCompile(`(?m)` + regexp.QuoteMeta(queryField) + `\s+(\S+)`)
	// pmc treats each positional arg after options as a separate command.
	// "GET" and "PARENT_DATA_SET" must be a single argv entry.
	buf, _, err := pods.ExecCommand(client.Client, true, pod,
		pkg.PtpContainerName, []string{"pmc", "-b", "0", "-u", "-f", configFile, "GET PARENT_DATA_SET"})
	if err != nil {
		return "", fmt.Errorf("pmc GET PARENT_DATA_SET on %s: %v", configFile, err)
	}
	matches := re.FindStringSubmatch(buf.String())
	if len(matches) < 2 {
		return "", fmt.Errorf("%s not found in pmc output for %s: %s", field, configFile, buf.String())
	}
	result := matches[1]

	// Extract clock ID from port identity if needed.
	// Port identity format: clockIdentity-portNumber (e.g., "507c6f.fffe.836aa0-0")
	if needsClockIDExtraction {
		parts := strings.Split(result, "-")
		if len(parts) > 0 {
			result = parts[0]
		}
	}

	return result, nil
}

// ptp4lLogTagPattern matches the bracketed ptp4l message tag.
// Parsed logs use "ptp4l.0.config:{level}". The /var/run fallback returns
// "ptp4l.0.config", while ptp4l prints "[ptp4l.0.config:5]".
func ptp4lLogTagPattern(logID string) string {
	if strings.Contains(logID, "{level}") {
		return strings.Replace(logID, "{level}", `\d+`, 1)
	}
	if strings.Contains(logID, ":") {
		return logID
	}
	return regexp.QuoteMeta(logID) + `(?::\d+)?`
}

func GetClockIDMaster(ptpConfigName string, profileName string, label *string, nodeName *string, isGM bool) (string, error) {
	const clockIDGMRegex = `(?m)\[%s\] selected local clock (.*) as best master`
	const clockIDBCRegex = `(?m)\[%s\] selected best master clock (.*)`
	const clockIDIndex = 1
	clockIDRegex := clockIDBCRegex
	if isGM {
		clockIDRegex = clockIDGMRegex
	}
	logID, err := GetProfileLogID(ptpConfigName, profileName, label, nodeName)
	if err != nil {
		return "", err
	}
	configFile := configFileFromLogID(logID)
	logID = ptp4lLogTagPattern(logID)
	pod, err := findMatchingPod(label, nodeName)
	if err != nil {
		return "", err
	}
	renderedRegex := fmt.Sprintf(clockIDRegex, logID)
	matches, err := pods.GetPodLogsRegex(pod.Namespace,
		pod.Name, pkg.PtpContainerName,
		renderedRegex, false, pkg.TimeoutIn1Minute)
	if err == nil && len(matches) > 0 && len(matches[len(matches)-1]) > clockIDIndex {
		return matches[len(matches)-1][clockIDIndex], nil
	}
	logrus.Infof("GetClockIDMaster: log parsing failed for %s (isGM=%v), falling back to pmc: %v", profileName, isGM, err)
	return getClockIDViaPMC(pod, configFile, "grandmasterIdentity")
}

func GetClockIDForeign(ptpConfigName string, profileName string, label *string, nodeName *string) (string, error) {
	const clockIDForeignRegex = `(?m)\[%s\].* selected best master clock (.*)`
	const clockIDForeignIndex = 1
	logID, err := GetProfileLogID(ptpConfigName, profileName, label, nodeName)
	if err != nil {
		return "", err
	}
	configFile := configFileFromLogID(logID)
	logID = ptp4lLogTagPattern(logID)
	pod, err := findMatchingPod(label, nodeName)
	if err != nil {
		return "", err
	}
	renderedRegex := fmt.Sprintf(clockIDForeignRegex, logID)
	matches, err := pods.GetPodLogsRegex(pod.Namespace,
		pod.Name, pkg.PtpContainerName,
		renderedRegex, false, pkg.TimeoutIn1Minute)
	if err == nil && len(matches) > 0 && len(matches[len(matches)-1]) > clockIDForeignIndex {
		return matches[len(matches)-1][clockIDForeignIndex], nil
	}
	logrus.Infof("GetClockIDForeign: log parsing failed for %s, falling back to pmc: %v", profileName, err)
	// "selected best master clock" is the grandmaster identity. Behind a
	// boundary clock, parentPortIdentity is the BC port and does not match.
	return getClockIDViaPMC(pod, configFile, "grandmasterIdentity")
}

// WaitForClockIDForeign searches the slave's log stream for a specific expected
// GM clock ID. Unlike GetClockIDForeign (which returns whatever master is in
// the logs), this waits for the expected master to appear — handling the case
// where the GM restarted and the slave hasn't re-synced yet.
func WaitForClockIDForeign(ptpConfigName string, profileName string, label *string, nodeName *string, expectedGMID string) error {
	logID, err := GetProfileLogID(ptpConfigName, profileName, label, nodeName)
	if err != nil {
		return fmt.Errorf("could not get profile log ID: %w", err)
	}
	logID = ptp4lLogTagPattern(logID)
	pod, err := findMatchingPod(label, nodeName)
	if err != nil {
		return fmt.Errorf("no matching pod found for profile %s: %w", profileName, err)
	}
	expectedMasterRegex := fmt.Sprintf(`(?m)\[%s\].* selected best master clock %s`, logID, expectedGMID)
	// The selection line can be much older than the bounded log tail while the
	// same GM remains selected, so search the full snapshot for it.
	_, err = pods.GetPodLogsRegexUnbounded(pod.Namespace, pod.Name, pkg.PtpContainerName,
		expectedMasterRegex, false, pkg.TimeoutIn10Minutes)
	if err != nil {
		return fmt.Errorf("expected master %s not found in logs: %w", expectedGMID, err)
	}
	logrus.Infof("slave's Master=%s (matched expected GM)", expectedGMID)
	return nil
}

// returns true if the pod is running a grandmaster
func IsGrandMasterPod(aPod *v1core.Pod) (result bool, err error) {
	result, err = pods.PodRole(aPod, pkg.PtpGrandmasterNodeLabel)
	if err != nil {
		return false, fmt.Errorf("could not check Grandmaster pod role, err: %s", err)
	}
	return result, nil
}

// returns true if the pod is running the clock under test
func IsClockUnderTestPod(aPod *v1core.Pod) (result bool, err error) {
	result, err = pods.PodRole(aPod, pkg.PtpClockUnderTestNodeLabel)
	if err != nil {
		return false, fmt.Errorf("could not check Clock under test pod role, err: %s", err)
	}
	return result, nil
}

// errPtpPodNotOnNode is returned when daemon pods exist but none are on the node.
// List and empty-cluster failures are different errors so callers can assert
// on those without treating a missing node pod as a hard failure.
var errPtpPodNotOnNode = errors.New("pod not found")

// FindPtpPodOnNode returns the linuxptp-daemon pod scheduled on nodeName.
// It does not assert: a cleanup that still has to restore a PtpConfig must
// get an error instead of a Gomega abort.
func FindPtpPodOnNode(nodeName string) (v1core.Pod, error) {
	runningPod, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
	if err != nil {
		return v1core.Pod{}, fmt.Errorf("listing pods by label app=linuxptp-daemon: %w", err)
	}
	if len(runningPod.Items) == 0 {
		return v1core.Pod{}, errors.New("PTP pods are not deployed on cluster")
	}
	for podIndex := range runningPod.Items {
		if runningPod.Items[podIndex].Spec.NodeName == nodeName {
			return runningPod.Items[podIndex], nil
		}
	}
	return v1core.Pod{}, errPtpPodNotOnNode
}

func GetPtpPodOnNode(nodeName string) (v1core.Pod, error) {
	WaitForPtpDaemonToExist()
	pod, err := FindPtpPodOnNode(nodeName)
	if err != nil && !errors.Is(err, errPtpPodNotOnNode) {
		Expect(err).NotTo(HaveOccurred(), "Error to get list of pods by label: app=linuxptp-daemon")
	}
	return pod, err
}

// This function parses ethtool command output and detect interfaces which supports ptp protocol
func IsPTPEnabled(ethToolOutput *bytes.Buffer) bool {
	var RxEnabled bool
	var TxEnabled bool
	var RawEnabled bool

	scanner := bufio.NewScanner(ethToolOutput)
	for scanner.Scan() {
		line := strings.TrimPrefix(scanner.Text(), "\t")
		parts := strings.Fields(line)
		if parts[0] == pkg.ETHTOOL_HARDWARE_RECEIVE_CAP {
			RxEnabled = true
		}
		if parts[0] == pkg.ETHTOOL_HARDWARE_TRANSMIT_CAP {
			TxEnabled = true
		}
		if parts[0] == pkg.ETHTOOL_HARDWARE_RAW_CLOCK_CAP {
			RawEnabled = true
		}
	}
	return RxEnabled && TxEnabled && RawEnabled
}

func PtpDiscoveredInterfaceList(nodeName string) []string {
	var ptpInterfaces []string
	var nodePtpDevice ptpv1.NodePtpDevice
	fg, err := client.Client.PtpV1Interface.NodePtpDevices(nodePtpDevice.Namespace).List(context.Background(), metav1.ListOptions{})
	Expect(err).ToNot(HaveOccurred())
	for _, aNodePtpDevice := range fg.Items {
		if aNodePtpDevice.Name == nodeName {
			for _, aIfName := range aNodePtpDevice.Status.Devices {
				ptpInterfaces = append(ptpInterfaces, aIfName.Name)
			}
		}
	}
	return ptpInterfaces
}

// WaitForConfigMapProfile polls the ptp-configmap until the given node's entry
// contains the expected profile name (qualified or unqualified substring).
// This ensures the operator has reconciled and the daemon will see the new
// config when it starts or detects the change.
func WaitForConfigMapProfile(nodeName, profileSubstring string, timeout time.Duration) error {
	var lastErr error
	Eventually(func() error {
		cm, err := client.Client.CoreV1().ConfigMaps(pkg.PtpLinuxDaemonNamespace).Get(
			context.Background(), "ptp-configmap", metav1.GetOptions{})
		if err != nil {
			lastErr = fmt.Errorf("could not get configmap: %v", err)
			return lastErr
		}
		data, ok := cm.Data[nodeName]
		if !ok {
			lastErr = fmt.Errorf("node %s not found in configmap", nodeName)
			return lastErr
		}
		if !strings.Contains(data, profileSubstring) {
			lastErr = fmt.Errorf("profile %q not found in configmap for node %s", profileSubstring, nodeName)
			return lastErr
		}
		return nil
	}, timeout, 2*time.Second).Should(BeNil(),
		fmt.Sprintf("timed out waiting for profile %q in configmap for node %s: %v",
			profileSubstring, nodeName, lastErr))
	return nil
}

func MutateProfile(profile *ptpv1.PtpConfig, profileName, nodeName string) *ptpv1.PtpConfig {
	mutatedConfig := profile.DeepCopy()
	priority := int64(0)
	mutatedConfig.ObjectMeta.Reset()
	mutatedConfig.ObjectMeta.Name = pkg.PtpTempPolicyName
	mutatedConfig.ObjectMeta.Namespace = pkg.PtpLinuxDaemonNamespace
	mutatedConfig.Spec.Profile[0].Name = &profileName
	mutatedConfig.Spec.Recommend[0].Priority = &priority
	mutatedConfig.Spec.Recommend[0].Match[0].NodeLabel = nil
	mutatedConfig.Spec.Recommend[0].Match[0].NodeName = &nodeName
	mutatedConfig.Spec.Recommend[0].Profile = &profileName
	return mutatedConfig
}

// transientRestoreErr reports whether another attempt to write the original
// PtpConfig can succeed. Not-found and client errors are permanent.
func transientRestoreErr(err error) bool {
	if err == nil {
		return false
	}
	return !apierrors.IsNotFound(err) &&
		!apierrors.IsInvalid(err) &&
		!apierrors.IsBadRequest(err) &&
		!apierrors.IsForbidden(err) &&
		!apierrors.IsUnauthorized(err)
}

// ApplyE810PluginMutation fetches the latest PtpConfig, mutates the e810 plugin
// holdover settings, applies the update, and restarts the daemon pod. It returns
// a cleanup function that restores the original spec.
//
// Cleanup is returned whenever the mutated spec was stored, including when the
// pod restart or the holdover-log wait fails. ReplaceTestPod reports a missing
// replacement as an error so this return is reached; a Gomega abort there would
// skip the caller registering the cleanup. The function itself retries a
// transient API error a bounded number of times. The caller samples ptp4l and
// then invokes it; restoring before that sample restarts ptp4l too early.
// Discarding the function leaves the mutated PtpConfig in place when
// KEEP_PTPCONFIG skips suite teardown.
func ApplyE810PluginMutation(
	pod *v1core.Pod,
	ptpConfig *ptpv1.PtpConfig,
	profileName, nodeName string,
	l2Config l2exports.L2Info,
	localMaxHoldoverOffset, localHoldoverTimeout, maxInSpecOffset int,
) (cleanup func() error, err error) {
	originalSpec := ptpConfig.Spec.DeepCopy()
	restore := func() error {
		cur, getErr := client.Client.PtpV1Interface.PtpConfigs(pkg.PtpLinuxDaemonNamespace).Get(
			context.Background(), ptpConfig.Name, metav1.GetOptions{})
		if getErr != nil {
			return fmt.Errorf("getting latest PtpConfig for restore: %w", getErr)
		}
		cur.Spec = *originalSpec
		if _, updateErr := client.Client.PtpV1Interface.PtpConfigs(pkg.PtpLinuxDaemonNamespace).Update(
			context.Background(), cur, metav1.UpdateOptions{}); updateErr != nil {
			return fmt.Errorf("restoring original PtpConfig: %w", updateErr)
		}
		return nil
	}
	// Retry conflicts and apiserver blips. The caller invokes this once, after
	// it has sampled ptp4l, so the attempts stay here rather than in a second
	// restore that would restart the process again.
	restoreWithRetry := func() error {
		const attempts = 5
		var last error
		for attempt := 1; attempt <= attempts; attempt++ {
			last = restore()
			if last == nil || !transientRestoreErr(last) {
				return last
			}
			if attempt < attempts {
				time.Sleep(2 * time.Second)
			}
		}
		return last
	}

	latest, err := client.Client.PtpV1Interface.PtpConfigs(pkg.PtpLinuxDaemonNamespace).Get(
		context.Background(), ptpConfig.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("fetching latest PtpConfig: %w", err)
	}

	mutateE810PluginSettings(latest, profileName, nodeName, l2Config,
		localMaxHoldoverOffset, localHoldoverTimeout, maxInSpecOffset)

	_, err = client.Client.PtpV1Interface.PtpConfigs(pkg.PtpLinuxDaemonNamespace).Update(
		context.Background(), latest, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("updating PtpConfig: %w", err)
	}

	newPod, err := ReplaceTestPod(pod, 5*time.Minute)
	if err != nil {
		return restoreWithRetry, fmt.Errorf("restarting daemon pod: %w", err)
	}
	*pod = newPod

	if err := WaitForAppliedHoldoverSettings(&newPod, localMaxHoldoverOffset,
		localHoldoverTimeout, maxInSpecOffset, 3*time.Minute); err != nil {
		// The mutated spec is already stored. Hand the restore back so the
		// caller can run it after sampling ptp4l.
		return restoreWithRetry, fmt.Errorf("waiting for daemon to apply E810 holdover settings: %w", err)
	}
	return restoreWithRetry, nil
}

// WaitForAppliedHoldoverSettings waits until the daemon logs that it applied
// the E810 plugin holdover settings from the mutated PtpConfig.
//
// A PtpConfig update reaches the daemon through the ptp-configmap volume, and
// kubelet may propagate it well after the replacement pod is Ready. Tests that
// start an upstream outage right after the mutation would otherwise race the
// profile apply; the daemon would re-apply the profile mid-holdover and reset
// the DPLL to FREERUN.
func WaitForAppliedHoldoverSettings(pod *v1core.Pod, localMaxHoldoverOffset, localHoldoverTimeout, maxInSpecOffset int, timeout time.Duration) error {
	pattern := fmt.Sprintf(
		`(?m)Using holdover parameters from profile/plugin .*MaxInSpec=%dns, LocalMaxOffset=%dns, Timeout=%ds`,
		maxInSpecOffset, localMaxHoldoverOffset, localHoldoverTimeout)
	_, err := pods.GetPodLogsRegex(pod.Namespace, pod.Name, pkg.PtpContainerName, pattern, false, timeout)
	if err != nil {
		return fmt.Errorf("timed out waiting for daemon to apply holdover settings (MaxInSpec=%dns, LocalMaxOffset=%dns, Timeout=%ds): %w",
			maxInSpecOffset, localMaxHoldoverOffset, localHoldoverTimeout, err)
	}
	return nil
}

func mutateE810PluginSettings(config *ptpv1.PtpConfig, profileName, nodeName string, l2Config l2exports.L2Info, localMaxHoldoverOffset, localHoldoverTimeout, maxInSpecOffset int) {
	index := -1
	for i, p := range config.Spec.Profile {
		if p.Name != nil && *p.Name == profileName {
			index = i
			break
		}
	}
	if index < 0 {
		logrus.Warnf("Profile %s not found in PtpConfig; skipping e810 mutation", profileName)
		return
	}

	if config.Spec.Profile[index].Plugins == nil {
		return
	}

	var pluginData map[string]interface{}
	rawPlugin := config.Spec.Profile[index].Plugins["e810"]
	if rawPlugin != nil && len(rawPlugin.Raw) > 0 {
		if err := json.Unmarshal(rawPlugin.Raw, &pluginData); err != nil {
			if err := yaml.Unmarshal(rawPlugin.Raw, &pluginData); err != nil {
				logrus.Warnf("Failed to parse e810 plugin config, err=%v", err)
				pluginData = map[string]interface{}{}
			}
		}
	}
	if pluginData == nil {
		pluginData = map[string]interface{}{}
	}

	settings, ok := pluginData["settings"].(map[string]interface{})
	if !ok || settings == nil {
		settings = map[string]interface{}{}
	}
	settings["LocalMaxHoldoverOffSet"] = localMaxHoldoverOffset
	settings["LocalHoldoverTimeout"] = localHoldoverTimeout
	settings["MaxInSpecOffset"] = maxInSpecOffset
	pluginData["settings"] = settings

	if _, hasPins := pluginData["pins"]; !hasPins {
		ifaceMaster := ""
		ifList, _ := wpcInterfacesOnNode(l2Config, nodeName)
		if len(ifList) > 0 {
			ifaceMaster = ifList[0]
		} else if config.Spec.Profile[0].Interface != nil {
			ifaceMaster = *config.Spec.Profile[0].Interface
		} else {
			masterIfs := ptpv1.GetInterfaces(*config, ptpv1.Master)
			if len(masterIfs) > 0 {
				ifaceMaster = masterIfs[0]
			} else {
				slaveIfs := ptpv1.GetInterfaces(*config, ptpv1.Slave)
				if len(slaveIfs) > 0 {
					ifaceMaster = slaveIfs[0]
				}
			}
		}

		if ifaceMaster != "" {
			pluginData["pins"] = map[string]interface{}{
				ifaceMaster: map[string]interface{}{
					"U.FL2": "0 2",
					"U.FL1": "0 1",
					"SMA2":  "2 2",
					"SMA1":  "0 1",
				},
			}
		} else {
			logrus.Warn("No interface found for e810 pins; leaving pins unset")
		}
	}

	jsonData, err := json.Marshal(pluginData)
	if err != nil {
		logrus.Warnf("Failed to marshal e810 plugin config, err=%v", err)
		return
	}
	rawJSON := apiextensions.JSON{Raw: jsonData}
	config.Spec.Profile[index].Plugins["e810"] = &rawJSON
}

// GetConfigForProfile returns the config file path for a given profile name,
// using the provided label and/or nodeName to locate the target pod.
func GetConfigForProfile(ptpConfigName string, profileName string, label *string, nodeName *string) (string, error) {
	deadline := time.Now().Add(pkg.TimeoutIn3Minutes)
	var lastErr error
	for {
		runId, err := GetProfileLogID(ptpConfigName, profileName, label, nodeName)
		if err == nil && runId != "" {
			// Normalize message_tag runId like "ptp4l.0.config:{level}"
			runId = strings.TrimSpace(runId)
			runId = strings.TrimPrefix(runId, "ptp4l.")
			if idx := strings.Index(runId, ".config"); idx >= 0 {
				runId = runId[:idx]
			}
			runId = strings.ReplaceAll(runId, "{level}", "")
			runId = strings.Trim(runId, ":")
			if runId == "" {
				return "", fmt.Errorf("empty normalized profile log id for %s", profileName)
			}
			return fmt.Sprintf("/var/run/ptp4l.%s.config", runId), nil
		}
		if err != nil {
			lastErr = err
			pod, podErr := findMatchingPod(label, nodeName)
			if podErr != nil {
				return "", podErr
			}
			configName, fallbackErr := GetConfigForProfileFromVarRun(ProfileNameMatchPattern(ptpConfigName, profileName), pod, pkg.PtpContainerName)
			if fallbackErr == nil {
				return configName, nil
			}
		}
		if time.Now().After(deadline) {
			return "", lastErr
		}
		time.Sleep(2 * time.Second)
	}
}

// GetConfigForProfileFromVarRun scans /var/run for ptp4l.*.config files and
// returns the first config path that contains a matching "#profile: <regex>" line.
// This is intended as an opt-in fallback when log parsing fails.
func GetConfigForProfileFromVarRun(profileRegex string, pod *v1core.Pod, containerName string) (string, error) {
	if pod == nil {
		return "", fmt.Errorf("pod is nil")
	}
	if containerName == "" {
		containerName = pkg.PtpContainerName
	}

	stdout, _, err := pods.ExecCommand(client.Client, true, pod, containerName, []string{"ls", "-1", "/var/run"})
	if err != nil {
		return "", fmt.Errorf("listing /var/run failed: %w", err)
	}

	configPattern := regexp.MustCompile(`^ptp4l\..*\.config$`)
	profilePattern, err := regexp.Compile(fmt.Sprintf(`#profile:\s*%s`, profileRegex))
	if err != nil {
		return "", fmt.Errorf("invalid profile regex %q: %w", profileRegex, err)
	}

	var scanned []string
	for _, entry := range strings.Split(stdout.String(), "\n") {
		entry = strings.TrimSpace(entry)
		if entry == "" || !configPattern.MatchString(entry) {
			continue
		}
		path := "/var/run/" + entry
		scanned = append(scanned, path)

		cfgOut, _, cfgErr := pods.ExecCommand(client.Client, true, pod, containerName, []string{"cat", path})
		if cfgErr != nil {
			continue
		}
		if profilePattern.MatchString(cfgOut.String()) {
			return path, nil
		}
	}

	if len(scanned) == 0 {
		return "", fmt.Errorf("no ptp4l config files found under /var/run")
	}
	return "", fmt.Errorf("profile regex %q not found in configs: %s", profileRegex, strings.Join(scanned, ", "))
}

func ReplaceTestPod(pod *v1core.Pod, timeout time.Duration) (v1core.Pod, error) {
	var newPod v1core.Pod

	err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).Delete(context.Background(), pod.Name, metav1.DeleteOptions{
		GracePeriodSeconds: pointer.Int64Ptr(0)})
	if err != nil && !apierrors.IsNotFound(err) {
		return newPod, fmt.Errorf("failed to delete pod %s: %w", pod.Name, err)
	}
	if apierrors.IsNotFound(err) {
		logrus.Infof("Pod %s already gone (likely replaced by DaemonSet rolling update), waiting for new pod", pod.Name)
	}

	// Poll without Gomega. Should() aborts the spec, and ApplyE810PluginMutation
	// would never return the restore for a mutation that is already stored.
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		found, findErr := FindPtpPodOnNode(pod.Spec.NodeName)
		if findErr == nil && found.Name != pod.Name && found.Status.Phase == v1core.PodRunning {
			return found, nil
		}
		if findErr != nil {
			lastErr = findErr
		} else {
			lastErr = fmt.Errorf("pod %s phase %s is not a running replacement for %s", found.Name, found.Status.Phase, pod.Name)
		}
		if time.Now().After(deadline) {
			return v1core.Pod{}, fmt.Errorf("timed out replacing pod %s: %w", pod.Name, lastErr)
		}
		time.Sleep(time.Second)
	}
}

func RestartPTPDaemon() {
	err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).DeleteCollection(
		context.Background(),
		metav1.DeleteOptions{GracePeriodSeconds: pointer.Int64Ptr(0)},
		metav1.ListOptions{LabelSelector: pkg.PtpLinuxDaemonPodsLabel},
	)
	Expect(err).ToNot(HaveOccurred())

	WaitForPtpDaemonToExist()
}

func CheckLeaseDuration(namespace string, leaseDurationDefault int32, leaseDurationSNO int32) int {
	expectedLeaseDurationSeconds := leaseDurationDefault
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	if infra, err := clusterstatus.GetClusterInfraStatus(ctx, ctrl.GetConfigOrDie()); err == nil && infra != nil {
		if infra.ControlPlaneTopology == configv1.SingleReplicaTopologyMode {
			expectedLeaseDurationSeconds = leaseDurationSNO
		}
	}

	le, err := client.Client.CoordinationV1().Leases(namespace).Get(context.Background(), "ptp.openshift.io", metav1.GetOptions{})
	Expect(err).ToNot(HaveOccurred())
	Expect(*le.Spec.LeaseDurationSeconds).To(Equal(expectedLeaseDurationSeconds))
	return 0
}

func WaitForPtpDaemonToExist() int {
	var expectedNumber int32
	Eventually(func() error {
		daemonset, err := client.Client.DaemonSets(pkg.PtpLinuxDaemonNamespace).Get(context.Background(), pkg.PtpDaemonsetName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("linuxptp-daemon DaemonSet not created yet: %w", err)
			}
			return err
		}
		expectedNumber = daemonset.Status.DesiredNumberScheduled
		return nil
	}, pkg.TimeoutIn5Minutes, 2*time.Second).Should(Succeed(), "linuxptp-daemon DaemonSet must exist before readiness wait")

	Eventually(func() (int32, error) {
		daemonset, err := client.Client.DaemonSets(pkg.PtpLinuxDaemonNamespace).Get(context.Background(), pkg.PtpDaemonsetName, metav1.GetOptions{})
		if err != nil {
			return 0, err
		}
		return daemonset.Status.NumberReady, nil
	}, pkg.TimeoutIn5Minutes, 2*time.Second).Should(Equal(expectedNumber),
		daemonsetNotReadyMessage(expectedNumber))

	Eventually(func() (int, error) {
		ptpPods, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
		if err != nil {
			return 0, err
		}
		return len(ptpPods.Items), nil
	}, pkg.TimeoutIn5Minutes, 2*time.Second).Should(Equal(int(expectedNumber)),
		fmt.Sprintf("expected %d linuxptp-daemon pods, check DaemonSet status", expectedNumber))

	return 0
}

func daemonsetNotReadyMessage(expectedNumber int32) string {
	pods, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(
		context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
	if err != nil {
		return fmt.Sprintf("linuxptp-daemon NumberReady != %d (failed to list pods: %v)", expectedNumber, err)
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("linuxptp-daemon DaemonSet: expected %d ready pods, found %d pods total", expectedNumber, len(pods.Items)))
	for i := range pods.Items {
		pod := &pods.Items[i]
		phase := string(pod.Status.Phase)
		var containerIssues []string
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Ready {
				continue
			}
			issue := fmt.Sprintf("%s: ready=false", cs.Name)
			if cs.State.Waiting != nil {
				issue += fmt.Sprintf(" (%s: %s)", cs.State.Waiting.Reason, cs.State.Waiting.Message)
			}
			if cs.State.Terminated != nil {
				issue += fmt.Sprintf(" (terminated: %s exit=%d)", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
			}
			containerIssues = append(containerIssues, issue)
		}
		detail := fmt.Sprintf("  pod %s on %s: phase=%s", pod.Name, pod.Spec.NodeName, phase)
		if len(containerIssues) > 0 {
			detail += " | " + strings.Join(containerIssues, "; ")
		}
		lines = append(lines, detail)
	}
	return strings.Join(lines, "\n")
}

func WaitForPtpDaemonToBeReady(podList []*v1core.Pod) int {
	Eventually(func() error {
		ptpVersion, err := GetPtpOperatorVersionFromDeployment()
		if err != nil {
			logrus.Infof("Unable to get PTP operator version, skipping readiness check: %v", err)
			return nil
		}

		ptpVer, err := semver.NewVersion(ptpVersion)
		if err != nil {
			logrus.Infof("Unable to parse PTP operator version %s, skipping readiness check: %v", ptpVersion, err)
			return nil
		}

		ptp419, _ := semver.NewVersion("4.19")
		if ptpVer.LessThan(ptp419) {
			return nil
		}

		for _, pod := range podList {
			err = CheckReadiness(pod)
			if err != nil {
				return fmt.Errorf("Not Ready: %v", err)
			}
		}
		return nil
	}, 5*time.Minute, 2*time.Second).Should(Not(HaveOccurred())) // CEP :9043 then ReadyServer :8081; T-GM GNSS startup can exceed 3m

	return 0
}

// Returns the slave node label to be used in the test
func DiscoveryPTPConfiguration(namespace string) (masters, slaves []*ptpv1.PtpConfig) {
	configList, err := client.Client.PtpConfigs(namespace).List(context.Background(), metav1.ListOptions{})
	Expect(err).ToNot(HaveOccurred())
	for configIndex := range configList.Items {
		for _, profile := range configList.Items[configIndex].Spec.Profile {
			if IsPtpMaster(profile.Ptp4lOpts, profile.Phc2sysOpts) {
				masters = append(masters, &configList.Items[configIndex])
			}
			if IsPtpSlave(profile.Ptp4lOpts, profile.Phc2sysOpts) {
				slaves = append(slaves, &configList.Items[configIndex])
			} else {
				slaves = append(slaves, &configList.Items[configIndex])

			}
		}
	}

	return masters, slaves
}

// EnablePTPEvent: if configMapName is passed, clean up the configMap when version changed
func EnablePTPEvent(apiVersion, configMapName string) error {
	var ptpConfig *ptpv1.PtpOperatorConfig
	Eventually(func() error {
		var e error
		ptpConfig, e = client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Get(
			context.Background(), pkg.PtpConfigOperatorName, metav1.GetOptions{})
		return e
	}, pkg.TimeoutIn5Minutes, 3*time.Second).Should(Succeed(), "PtpOperatorConfig must exist to enable events")

	var currentApiVersion string
	if ptpConfig.Spec.EventConfig == nil {
		ptpConfig.Spec.EventConfig = &ptpv1.PtpEventConfig{
			EnableEventPublisher: true,
		}
	} else {
		currentApiVersion = ptpConfig.Spec.EventConfig.ApiVersion
	}

	ptpConfig.Spec.EventConfig.EnableEventPublisher = true
	ptpConfig.Spec.EventConfig.ApiVersion = apiVersion

	// clean up configMap for subscription if update to a different version
	var err error
	if currentApiVersion != "" && currentApiVersion != apiVersion && configMapName != "" {
		// Check if the ConfigMap exists
		configMap, getErr := client.Client.CoreV1().ConfigMaps(pkg.PtpLinuxDaemonNamespace).Get(context.Background(), configMapName, metav1.GetOptions{})
		if getErr != nil {
			logrus.Infof("ConfigMap %s does not exist: %v", configMapName, getErr)
		} else {
			// Empty the ConfigMap
			configMap.Data = map[string]string{}
			configMap.BinaryData = map[string][]byte{}

			// Update the ConfigMap
			_, err = client.Client.CoreV1().ConfigMaps(pkg.PtpLinuxDaemonNamespace).Update(context.Background(), configMap, metav1.UpdateOptions{})
			if err != nil {
				logrus.Errorf("Error updating ConfigMap: %v", err)
			}

			logrus.Infof("ConfigMap %s emptied successfully\n", configMapName)
		}
	}
	_, err = client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Update(context.Background(), ptpConfig, metav1.UpdateOptions{})
	return err
}

// PtpEventEnabled returns 0 if event is not enabled, 1 for v1 API, 2 for v2 O-RAN Compliant API
func PtpEventEnabled() int {
	ptpVersion, err := GetPtpOperatorVersionFromDeployment()
	eventsVersionDefault := 0

	if err == nil {
		ptpVer, err := semver.NewVersion(ptpVersion)
		if err == nil {
			ptp418, _ := semver.NewVersion("4.18")
			if ptpVer.LessThan(ptp418) {
				eventsVersionDefault = 1
			} else {
				eventsVersionDefault = 2
			}
		}
	}

	var ptpConfig *ptpv1.PtpOperatorConfig
	Eventually(func() error {
		var e error
		ptpConfig, e = client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Get(
			context.Background(), pkg.PtpConfigOperatorName, metav1.GetOptions{})
		return e
	}, pkg.TimeoutIn5Minutes, 3*time.Second).Should(Succeed(), "PtpOperatorConfig must exist for PtpEventEnabled check")
	if ptpConfig.Spec.EventConfig == nil {
		return 0
	}
	if !ptpConfig.Spec.EventConfig.EnableEventPublisher {
		return 0
	}

	if ptpConfig.Spec.EventConfig.ApiVersion == "" {
		return eventsVersionDefault
	}

	if IsV1Api(ptpConfig.Spec.EventConfig.ApiVersion) {
		return 1
	}
	return 2
}

func EnablePTPReferencePlugin() error {
	ptpOperatorConfig, err := client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Get(context.Background(), pkg.PtpConfigOperatorName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())

	var plugindata apiextensions.JSON
	plugindata.Raw = []byte("1")
	if ptpOperatorConfig.Spec.EnabledPlugins != nil {
		(*ptpOperatorConfig.Spec.EnabledPlugins)["reference"] = &plugindata
	}

	_, err = client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Update(context.Background(), ptpOperatorConfig, metav1.UpdateOptions{})
	return err
}

func DisablePTPReferencePlugin() error {
	ptpOperatorConfig, err := client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Get(context.Background(), pkg.PtpConfigOperatorName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())

	(*ptpOperatorConfig.Spec.EnabledPlugins)["reference"] = nil

	_, err = client.Client.PtpV1Interface.PtpOperatorConfigs(pkg.PtpLinuxDaemonNamespace).Update(context.Background(), ptpOperatorConfig, metav1.UpdateOptions{})
	return err
}

func GetPtpOperatorVersion() (string, error) {
	const releaseVersionStr = "RELEASE_VERSION"

	var ptpOperatorVersion string

	deploy, err := client.Client.AppsV1Interface.Deployments(pkg.PtpLinuxDaemonNamespace).Get(context.TODO(), pkg.PtpOperatorDeploymentName, metav1.GetOptions{})

	if err != nil {
		logrus.Infof("PTP Operator version is not found: %v", err)
		return "", err
	}

	envs := deploy.Spec.Template.Spec.Containers[0].Env
	for _, env := range envs {
		if env.Name == releaseVersionStr {
			ptpOperatorVersion = env.Value
			ptpOperatorVersion = ptpOperatorVersion[1:]
		}
	}

	logrus.Infof("PTP operator version is %v", ptpOperatorVersion)

	return ptpOperatorVersion, err
}

func GetPtpOperatorVersionFromDeployment() (string, error) {
	const releaseVersionStr = "RELEASE_VERSION"

	// Return cached if available to avoid repeated logs and API calls
	if cachedReleaseVersion != "" {
		return cachedReleaseVersion, nil
	}

	deploy, err := client.Client.AppsV1Interface.Deployments(pkg.PtpLinuxDaemonNamespace).Get(context.TODO(), pkg.PtpOperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		logrus.Infof("PTP Operator deployment not found: %v", err)
		return "", err
	}

	// Get the RELEASE_VERSION from the first container's environment variables
	if len(deploy.Spec.Template.Spec.Containers) == 0 {
		return "", fmt.Errorf("no containers found in PTP operator deployment")
	}

	envs := deploy.Spec.Template.Spec.Containers[0].Env
	for _, env := range envs {
		if env.Name == releaseVersionStr {
			ptpOperatorVersion := strings.TrimPrefix(env.Value, "v")
			cachedReleaseVersion = ptpOperatorVersion
			if !releaseVersionLogged {
				logrus.Infof("PTP operator version from RELEASE_VERSION: %s", ptpOperatorVersion)
				releaseVersionLogged = true
			}
			return cachedReleaseVersion, nil
		}
	}

	return "", fmt.Errorf("RELEASE_VERSION environment variable not found in PTP operator deployment")
}

// Checks for DualNIC BC
func IsSecondaryBc(config *ptpv1.PtpConfig) bool {
	for _, profile := range config.Spec.Profile {
		if profile.Phc2sysOpts != nil {
			return false
		}
	}
	return true
}

// Checks if the ptpSettings has more than one HA profile
func hasHaProfiles(ptpSettings map[string]string) bool {
	logrus.Infof("Checking if ptpSettings %v has more than one HA profile", ptpSettings)
	return ptpSettings != nil && ptpSettings["haProfiles"] != "" && len(strings.Split(ptpSettings["haProfiles"], ",")) > 1
}

// Checks for DualNIC BC HA
func ConfigIsPhc2SysHa(config *ptpv1.PtpConfig) bool {
	logrus.Infof("Checking if config %s is Phc2Sys HA", config.Name)
	for _, profile := range config.Spec.Profile {
		if profile.Phc2sysOpts != nil && profile.Ptp4lOpts != nil && *profile.Ptp4lOpts == "" && hasHaProfiles(profile.PtpSettings) {
			logrus.Infof("Config %s is Phc2Sys HA", config.Name)
			return true
		}
	}
	return false
}

// Checks for OC
func IsPtpSlave(ptp4lOpts, phc2sysOpts *string) bool {
	return /*strings.Contains(*ptp4lOpts, "-s") &&*/ ((phc2sysOpts != nil && (strings.Count(*phc2sysOpts, "-a") == 1 && strings.Count(*phc2sysOpts, "-r") == 1)) ||
		phc2sysOpts == nil)
}

// Checks for Grand master
func IsPtpMaster(ptp4lOpts, phc2sysOpts *string) bool {
	return ptp4lOpts != nil && phc2sysOpts != nil && !strings.Contains(*ptp4lOpts, "-s ") && strings.Count(*phc2sysOpts, "-a") == 1 && strings.Count(*phc2sysOpts, "-r") == 2
}

// QualifyProfileName returns the daemon-qualified profile name
// (<crName>_<profileName>). If profileName already carries the prefix
// it is returned unchanged.
func QualifyProfileName(crName, profileName string) string {
	prefix := crName + "_"
	if strings.HasPrefix(profileName, prefix) {
		return profileName
	}
	return prefix + profileName
}

// ProfileNameMatchPattern matches both the CR profile name and the daemon-qualified
// form (<ptpConfigName>_<profileName>) used in some operator versions.
func ProfileNameMatchPattern(ptpConfigName, profileName string) string {
	return fmt.Sprintf("(?:%s_)?%s", regexp.QuoteMeta(ptpConfigName), regexp.QuoteMeta(profileName))
}

// ProfileNameLogPattern is a daemon log regex for profile identification.
// It accepts both the legacy "Profile Name:" line and the upstream daemon's
// "Processing profile:" / hardware configuration reconciliation lines. It
// includes (?m) because GetPodLogsRegex appends \s*^ when isLiteralText is false.
func ProfileNameLogPattern(ptpConfigName, profileName string) string {
	return ProfileNameLogPatternAny(ptpConfigName, profileName)
}

// ProfileNameLogPatternAny matches any of the supplied profile names in either
// the legacy or the upstream daemon log format.
func ProfileNameLogPatternAny(ptpConfigName string, profileNames ...string) string {
	patterns := make([]string, 0, len(profileNames))
	for _, profileName := range profileNames {
		patterns = append(patterns, ProfileNameMatchPattern(ptpConfigName, profileName))
	}
	return `(?m)(?:Profile Name: |Processing profile: |Applying [0-9]+ hardware configurations for PTP profile )(?:` +
		strings.Join(patterns, "|") + `)`
}

// GetProfileName returns the profile name from a PtpConfig, matching against
// the known set of test policy names. This whitelist prevents accidentally
// selecting unrelated profiles (e.g. operator-internal ones).
func GetProfileName(config *ptpv1.PtpConfig, receiverOnly bool) (string, error) {
	if config == nil {
		return "", fmt.Errorf("ptp config is nil")
	}
	for _, profile := range config.Spec.Profile {
		if profile.Name == nil {
			continue
		}
		switch *profile.Name {
		case pkg.PtpGrandMasterPolicyName,
			pkg.PtpWPCGrandMasterPolicyName,
			pkg.PtpBcMaster1PolicyName,
			pkg.PtpBcMaster2PolicyName,
			pkg.PtpSlave1PolicyName,
			pkg.PtpSlave2PolicyName,
			pkg.PTPWPCTBCPolicyName,
			pkg.PtpTempPolicyName,
			"tbc-tr",
			"tbc-tt":

			if receiverOnly && *profile.Name == "tbc-tt" {
				continue
			}
			return *profile.Name, nil
		}
	}
	return "", fmt.Errorf("cannot find valid test profile name")
}

func GetPTPPodWithPTPConfig(ptpConfig *ptpv1.PtpConfig) (aPtpPod *v1core.Pod, err error) {
	ptpPods, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
	if err != nil {
		return aPtpPod, err
	}

	label, err := GetLabel(ptpConfig)
	if err != nil {
		logrus.Debugf("GetLabel %s", err)
	}

	nodeName, err := GetFirstNode(ptpConfig)
	if err != nil {
		logrus.Debugf("GetFirstNode %s", err)
	}

	for _, pod := range ptpPods.Items {

		isPodFound, err := pods.HasPodLabelOrNodeName(&pod, label, nodeName)
		if err != nil {
			logrus.Errorf("could not check %q pod role, err: %s", pkg.PtrStringOrDefault(label, "<nil>"), err)
		}

		if isPodFound {
			aPtpPod = &pod
			break
		}
	}
	if aPtpPod == nil {
		return nil, fmt.Errorf("no linuxptp-daemon pod found matching ptpconfig %s (label=%q, nodeName=%q)",
			ptpConfig.Name, pkg.PtrStringOrDefault(label, "<nil>"), pkg.PtrStringOrDefault(nodeName, "<nil>"))
	}
	return aPtpPod, nil
}

// Gets the first label configured in the ptpconfig->spec->recommend
func GetLabel(ptpConfig *ptpv1.PtpConfig) (*string, error) {
	for _, r := range ptpConfig.Spec.Recommend {
		for _, m := range r.Match {
			if m.NodeLabel == nil {
				continue
			}
			aLabel := ""
			switch *m.NodeLabel {
			case pkg.PtpClockUnderTestNodeLabel:
				aLabel = pkg.PtpClockUnderTestNodeLabel
			case pkg.PtpGrandmasterNodeLabel:
				aLabel = pkg.PtpGrandmasterNodeLabel
			case pkg.PtpSlave1NodeLabel:
				aLabel = pkg.PtpSlave1NodeLabel
			case pkg.PtpSlave2NodeLabel:
				aLabel = pkg.PtpSlave2NodeLabel
			}
			return &aLabel, nil
		}
	}
	return nil, fmt.Errorf("label not found")
}

// gets the first nodename configured in the ptpconfig->spec->recommend
func GetFirstNode(ptpConfig *ptpv1.PtpConfig) (*string, error) {
	for _, r := range ptpConfig.Spec.Recommend {
		for _, m := range r.Match {
			if m.NodeName == nil {
				continue
			}
			return m.NodeName, nil
		}
	}
	return nil, fmt.Errorf("nodeName not found")
}

func GetPtpInterfacePerNode(nodeName string, ifList map[string]*l2exports.PtpIf) (out []string) {
	for _, aIf := range ifList {
		if aIf.NodeName == nodeName {
			out = append(out, aIf.IfName)
		}
	}
	return out
}

var mu sync.RWMutex

// cache for operator version logging
var cachedReleaseVersion string
var releaseVersionLogged bool

// saves events to file
func SaveStoreEventsToFile(allEvents, filename string) {
	mu.Lock()
	err := os.WriteFile(filename, []byte(allEvents), 0644)
	if err != nil {
		logrus.Errorf("could not write events to file, err: %s", err)
	}
	mu.Unlock()
}

func IsExternalGM() (out bool) {
	value, isSet := os.LookupEnv("EXTERNAL_GM")
	value = strings.ToLower(value)
	out = isSet && !strings.Contains(value, "false")
	logrus.Infof("EXTERNAL_GM=%t", out)
	return out
}

// wpcInterfacesOnNode returns WPC interfaces on the first PHC group that has pin support,
// using PTP capabilities collected by l2discovery-lib.
func wpcInterfacesOnNode(l2Config l2exports.L2Info, nodeName string) ([]string, error) {
	if l2Config == nil {
		return nil, nil
	}
	names := wpcInterfaceNamesOnNode(l2Config, nodeName)
	if len(names) == 0 {
		return nil, nil
	}
	group, _, _, err := InterfacesByPHCAndPins(l2Config, nodeName, names[0])
	return group, err
}

// gnssSimNmeaActive is set when Telco GM uses a kernel virtual GNSS device (netdevsim) or
// gnss-sim PTY NMEA instead of physical E810 hardware. It enables the "Simulated T-GM" test
// contexts and skips hardware-only tests (e.g. ubxtool direct GNSS reboot).
// Note: the e810 plugin is always applied regardless of this flag; the kernel virtual GNSS
// device responds to UBX protocol commands, so gpsd/ubxtool initialisation succeeds.
var gnssSimNmeaActive atomic.Bool

// ResetGnssSimNmeaMode clears GNSS source state before a new CreatePtpConfigurations / Telco GM setup.
func ResetGnssSimNmeaMode() {
	gnssSimNmeaActive.Store(false)
}

// wpcInterfaceNamesOnNode returns WPC-capable interface names on a node.
func wpcInterfaceNamesOnNode(l2Config l2exports.L2Info, nodeName string) []string {
	if l2Config == nil {
		return nil
	}
	var names []string
	for i, iface := range l2Config.GetPtpIfList() {
		if iface.NodeName == nodeName && solver.IsWPCNicWrapper(l2Config, i) {
			names = append(names, iface.IfName)
		}
	}
	sort.Strings(names)
	return names
}

// InterfacesByPHCAndPins groups interfaces sharing the anchor's PHC on the given node.
// Returns interface names, the leading interface (with PTP pins), and the GNSS device name if present.
func InterfacesByPHCAndPins(l2Config l2exports.L2Info, nodeName, anchorIface string) ([]string, string, string, error) {
	if l2Config == nil {
		return nil, "", "", fmt.Errorf("L2 discovery config is nil")
	}
	var anchor *l2exports.PtpIf
	for _, iface := range l2Config.GetPtpIfList() {
		if iface.NodeName == nodeName && iface.IfName == anchorIface {
			anchor = iface
			break
		}
	}
	if anchor == nil {
		return nil, "", "", fmt.Errorf("interface %s not found on node %s", anchorIface, nodeName)
	}
	phc := anchor.IfPTPCaps.PhcIndex
	if phc < 0 {
		return nil, "", "", fmt.Errorf("no PTP hardware clock for %s on node %s", anchorIface, nodeName)
	}

	var group []string
	leadingIface := ""
	gnssDevice := ""
	for _, iface := range l2Config.GetPtpIfList() {
		if iface.NodeName != nodeName || iface.IfPTPCaps.PhcIndex != phc {
			continue
		}
		group = append(group, iface.IfName)
		if leadingIface == "" && iface.IfPTPCaps.HasPtpPins {
			leadingIface = iface.IfName
		}
		if gnssDevice == "" && iface.IfPTPCaps.GnssDevice != "" {
			gnssDevice = iface.IfPTPCaps.GnssDevice
		}
	}
	sort.Strings(group)
	if len(group) == 0 {
		return nil, "", "", fmt.Errorf("no interfaces found for phc index %d (anchor %s)", phc, anchorIface)
	}
	if leadingIface == "" {
		return group, "", gnssDevice, fmt.Errorf("no interface with PTP pins found for phc index %d (anchor %s)", phc, anchorIface)
	}
	return group, leadingIface, gnssDevice, nil
}

// GetMajorVersion returns major version
func GetMajorVersion(version string) (int, error) {
	if version == "" {
		return 1, nil
	}
	version = strings.TrimPrefix(version, "v")
	version = strings.TrimPrefix(version, "V")
	v := strings.Split(version, ".")
	majorVersion, err := strconv.Atoi(v[0])
	if err != nil {
		logrus.Errorf("Error parsing major version from %s, %v", version, err)
		return 1, err
	}
	return majorVersion, nil
}

// IsV1Api ...
func IsV1Api(version string) bool {
	if majorVersion, err := GetMajorVersion(version); err == nil {
		if majorVersion >= 2 {
			return false
		}
	}
	// by default use V1
	return true
}

func CheckReadiness(pod *corev1.Pod) (err error) {
	// ReadyServer is served by the linuxptp-daemon process on 0.0.0.0:8081.
	// Always exec into that container (Containers[0] is cloud-event-proxy when
	// events are enabled) and prefer IPv4 — the daemon does not bind ::1.
	stdout, _, err := pods.ExecCommand(
		client.Client,
		false,
		pod,
		pkg.PtpContainerName,
		[]string{"curl", "-s", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", "5", "http://127.0.0.1:8081/ready"},
	)
	if err != nil {
		return fmt.Errorf("error getting readiness on %s/%s: %v", pod.Namespace, pod.Name, err)
	}
	code := strings.TrimSpace(stdout.String())
	if code != "200" {
		return fmt.Errorf("pod %s not ready: /ready returned HTTP %s", pod.Name, code)
	}

	return nil
}

func GetOCPVersion() (ocpVersion string, err error) {
	const OpenShiftAPIServer = "openshift-apiserver"

	ocpClient := client.Client.OcpClient
	var clusterOperator *configv1.ClusterOperator
	clusterOperator, err = ocpClient.ClusterOperators().Get(context.TODO(), OpenShiftAPIServer, metav1.GetOptions{})

	if err != nil {
		return ocpVersion, fmt.Errorf("This cluster is not an openshift cluster or the user does not have admin rights, err: %v", err)
	}

	for _, ver := range clusterOperator.Status.Versions {
		if ver.Name == OpenShiftAPIServer {
			ocpVersion = ver.Version
			break
		}
	}
	return ocpVersion, err
}

// IsPTPOperatorVersionAtLeast checks if the PTP Operator version is >= the specified minimum version
// Returns true if version cannot be determined (to allow tests to run)
func IsPTPOperatorVersionAtLeast(minVersion string) bool {
	foundVersion, err := GetPtpOperatorVersionFromDeployment()
	if err != nil {
		logrus.Infof("Could not get PTP Operator version, assuming version check passes: %v", err)
		return true
	}
	logrus.Infof("Found version %s; checking %s < %s", foundVersion, foundVersion, minVersion)
	ver, err := semver.NewVersion(foundVersion)
	if err != nil {
		logrus.Infof("Could not parse PTP Operator version %s, assuming version check passes: %v", foundVersion, err)
		return true
	}

	minVer, err := semver.NewVersion(minVersion)
	if err != nil {
		logrus.Infof("Could not parse min version %s, assuming version check passes: %v", minVersion, err)
		return true
	}

	return !ver.LessThan(minVer)
}

// GetLocalClockID calculates the PTP clock identity for a node by finding the
// leading interface (the one with PTP pins) from the named profile's e810 plugin
// config, looking up its MAC address in L2 discovery data, and performing the
// standard EUI-48 → EUI-64 conversion (inserting fffe in the middle of the MAC).
// This mirrors how the linuxptp-daemon's getPTPClockID() derives the identity.
func GetLocalClockID(ptpConfig *ptpv1.PtpConfig, profileName string, l2Config l2exports.L2Info, nodeName string) (string, error) {
	// Find the leading interface from the profile's e810 plugin "pins" key
	var leadingIface string
	for _, profile := range ptpConfig.Spec.Profile {
		if profile.Name != nil && QualifyProfileName(ptpConfig.Name, *profile.Name) == QualifyProfileName(ptpConfig.Name, profileName) && profile.Plugins != nil {
			if e810JSON, ok := profile.Plugins["e810"]; ok && e810JSON != nil {
				var e810Config map[string]interface{}
				if err := json.Unmarshal(e810JSON.Raw, &e810Config); err != nil {
					return "", fmt.Errorf("failed to parse e810 plugin config for profile %s: %v", profileName, err)
				}
				if pins, ok := e810Config["pins"].(map[string]interface{}); ok {
					for ifaceName := range pins {
						leadingIface = ifaceName
						break
					}
				}
			}
			break
		}
	}
	if leadingIface == "" {
		return "", fmt.Errorf("could not find leading interface from profile %s e810 plugin config", profileName)
	}

	// Look up the interface MAC in L2 discovery data
	for _, ptpIf := range l2Config.GetPtpIfList() {
		if ptpIf.NodeName == nodeName && ptpIf.IfName == leadingIface {
			mac := strings.ToLower(strings.ReplaceAll(ptpIf.IfMac.Data, ":", ""))
			clockID := fmt.Sprintf("%s.fffe.%s", mac[:6], mac[6:])
			logrus.Infof("GetLocalClockID: profile=%s leadingIface=%s mac=%s clockID=%s", profileName, leadingIface, mac, clockID)
			return clockID, nil
		}
	}
	return "", fmt.Errorf("could not find MAC for leading interface %s on node %s", leadingIface, nodeName)
}

// GetFirstWorkerNodeName returns the name of the first Kubernetes worker node.
func GetFirstWorkerNodeName() (string, error) {
	nodeList, err := client.Client.CoreV1().Nodes().List(
		context.Background(),
		metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/worker"},
	)
	if err != nil {
		return "", fmt.Errorf("failed to list worker nodes: %v", err)
	}
	if len(nodeList.Items) == 0 {
		return "", fmt.Errorf("no worker nodes found in the cluster")
	}
	return nodeList.Items[0].Name, nil
}

var gnssSimClient = &http.Client{Timeout: 10 * time.Second}

func gnssSimRequest(method, path string) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gnssSimClient.Timeout)
	req, err := http.NewRequestWithContext(ctx, method, GNSSSimAPIBase()+path, nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := gnssSimClient.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return resp, cancel, nil
}

// GNSSSimAPIBase returns the base URL for the gnss-sim HTTP API.
// Reads GNSS_SIM_API_HOST (default "localhost") and GNSS_SIM_API_PORT (default "9200").
func GNSSSimAPIBase() string {
	host := os.Getenv("GNSS_SIM_API_HOST")
	if host == "" {
		host = "localhost"
	}
	port := os.Getenv("GNSS_SIM_API_PORT")
	if port == "" {
		port = "9200"
	}
	return fmt.Sprintf("http://%s:%s", host, port)
}

// GNSSSimSignalLoss calls POST /api/signal/loss on the gnss-sim, equivalent
// to ubxtool CFG-NAVSPG-INFIL_NCNOTHRS,50,1 on real hardware.
func GNSSSimSignalLoss() error {
	resp, cancel, err := gnssSimRequest(http.MethodPost, "/api/signal/loss")
	if err != nil {
		return fmt.Errorf("gnss-sim signal loss request failed: %v", err)
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("gnss-sim signal loss returned %d: %s", resp.StatusCode, string(body))
	}
	logrus.Info("gnss-sim: signal loss triggered")
	return nil
}

// GNSSSimSignalRestore calls POST /api/signal/restore on the gnss-sim, equivalent
// to ubxtool CFG-NAVSPG-INFIL_NCNOTHRS,0,1 on real hardware.
func GNSSSimSignalRestore() error {
	resp, cancel, err := gnssSimRequest(http.MethodPost, "/api/signal/restore")
	if err != nil {
		return fmt.Errorf("gnss-sim signal restore request failed: %v", err)
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("gnss-sim signal restore returned %d: %s", resp.StatusCode, string(body))
	}
	logrus.Info("gnss-sim: signal restored")
	return nil
}

// GNSSSimDPLLState represents the DPLL state returned by gnss-sim.
type GNSSSimDPLLState struct {
	State           string `json:"state"`
	FrequencyStatus int    `json:"frequencyStatus"`
	PhaseStatus     int    `json:"phaseStatus"`
	ClockClass      int    `json:"clockClass"`
	PPSStatus       int    `json:"ppsStatus"`
}

// GNSSSimGetDPLLState retrieves the current DPLL state from the gnss-sim API.
func GNSSSimGetDPLLState() (*GNSSSimDPLLState, error) {
	resp, cancel, err := gnssSimRequest(http.MethodGet, "/api/dpll")
	if err != nil {
		return nil, fmt.Errorf("gnss-sim DPLL status request failed: %v", err)
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("gnss-sim DPLL status returned %d: %s", resp.StatusCode, string(body))
	}
	var state GNSSSimDPLLState
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return nil, fmt.Errorf("gnss-sim DPLL status decode failed: %v", err)
	}
	return &state, nil
}

// GNSSSimIsHealthy returns true if the gnss-sim /health endpoint responds with 200 OK.
func GNSSSimIsHealthy() bool {
	resp, cancel, err := gnssSimRequest(http.MethodGet, "/health")
	if err != nil {
		return false
	}
	defer cancel()
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// UseGnssSimulation is true when a kernel virtual GNSS device or gnss-sim PTY is in use
// (i.e. not a physical E810 with real external GNSS hardware), or when CI exported
// GNSS_SIM_* env vars (tgm/tgmoc/tgmbc). The env check matters because Telco GM
// setup may discover /dev/gnss0 via InterfacesByPHCAndPins; MarkGnssSimNmeaActive
// is then called from the WPC GM config path when simulation is configured.
func UseGnssSimulation() bool {
	return gnssSimNmeaActive.Load() || IsGnssSimConfigured()
}

// IsGnssSimulatedCI is true for conformance paths that target a virtual/simulated GNSS source.
func IsGnssSimulatedCI() bool {
	return UseGnssSimulation()
}

// IsGnssSimConfigured returns true when GNSS simulation env vars are set,
// indicating the CI environment has a gnss-sim instance available.
// run-tests.sh exports those vars only for tgm/tgmoc/tgmbc.
func IsGnssSimConfigured() bool {
	_, hasDevice := os.LookupEnv("GNSS_SIM_NMEA_DEVICE")
	_, hasIface := os.LookupEnv("GNSS_SIM_IFACE1")
	return hasDevice || hasIface
}

// MarkGnssSimNmeaActive records that the Telco GM path is using simulated/virtual GNSS
// (kernel netdevsim GNSS or gnss-sim), so hardware-only specs Skip and Simulated T-GM runs.
func MarkGnssSimNmeaActive() {
	gnssSimNmeaActive.Store(true)
}

// L2ConfigReportsIntelWPC returns true if L2 discovery reports an Intel WPC subsystem (E810-XXV-4T).
// Call NormalizeL2IntegratedGnssNICsForTelcoGM first so integrated-GNSS (GNRD) ports are included.
func L2ConfigReportsIntelWPC(config l2lib.L2Info) bool {
	if config == nil {
		return false
	}
	for _, p := range config.GetPtpIfList() {
		if p != nil && strings.Contains(p.IfPci.Subsystem, solver.WPCNICSubsystemID) {
			return true
		}
	}
	return false
}

// l2PtpIfPCIIndicatesIntegratedGnss matches NICs that expose Intel integrated GNSS (e.g. GNRD in PCI
// description/subsystem from L2) so Telco GM can be solved without patching netdevsim-only overlays.
func l2PtpIfPCIIndicatesIntegratedGnss(p *l2exports.PtpIf) bool {
	if p == nil {
		return false
	}
	joined := strings.ToUpper(p.IfPci.Subsystem + " " + p.IfPci.Description)
	return strings.Contains(joined, "GNRD")
}

// NormalizeL2IntegratedGnssNICsForTelcoGM patches L2 PtpIf PCI Subsystem so the graph solver's StepIsWPCNic
// matches integrated-GNSS NICs (GNRD) the same as E810 Westport Channel WPC.
func NormalizeL2IntegratedGnssNICsForTelcoGM() {
	const tag = solver.WPCNICSubsystemID + " (integrated GNSS)"
	patch := func(p *l2exports.PtpIf) {
		if p == nil {
			return
		}
		if strings.Contains(p.IfPci.Subsystem, solver.WPCNICSubsystemID) {
			return
		}
		if !l2PtpIfPCIIndicatesIntegratedGnss(p) {
			return
		}
		p.IfPci.Subsystem = tag
		logrus.Infof("L2 Telco GM: normalized integrated GNSS PCI identity for interface %s (%s)",
			p.InterfaceName, p.IfPci.Description)
	}
	for _, p := range l2lib.GlobalL2DiscoveryConfig.PtpIfList {
		patch(p)
	}
	for _, p := range l2lib.GlobalL2DiscoveryConfig.PtpIfListUnfiltered {
		patch(p)
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// ApplyIntegratedGnssSimWPCPCIOverlay sets IfPci.Subsystem and GnssDevice on selected
// interfaces so the L2 graph solver treats them as Intel WPC with GNSS
// (StepIsWPCNic / StepHasGNSSDevice) on netdevsim CI where real E810 PCI identity
// is absent. Always applied when simulation is configured — including when L2 already
// reports WPC — so GnssDevice is filled for InterfacesByPHCAndPins.
func ApplyIntegratedGnssSimWPCPCIOverlay() {
	list := strings.TrimSpace(os.Getenv("GNSS_SIM_WPC_IFACES"))
	if list == "" {
		list = envOrDefault("GNSS_SIM_IFACE1", "ens1f0") + "," + envOrDefault("GNSS_SIM_IFACE2", "ens1f1")
	}
	want := make(map[string]struct{})
	for _, name := range strings.Split(list, ",") {
		n := strings.TrimSpace(name)
		if n != "" {
			want[n] = struct{}{}
		}
	}
	if len(want) == 0 {
		return
	}
	gnssDev := envOrDefault("GNSS_SIM_NMEA_DEVICE", "gnss0")
	// Kernel GNSS devices are short names (gnss0); PTY paths stay absolute for ts2phc.
	if !strings.HasPrefix(gnssDev, "/") && !strings.HasPrefix(gnssDev, "gnss") {
		gnssDev = "gnss0"
	}
	const wpcSubsystem = "E810-XXV-4T"
	patch := func(p *l2exports.PtpIf) {
		if p == nil {
			return
		}
		if _, ok := want[p.InterfaceName]; !ok {
			return
		}
		if !strings.Contains(p.IfPci.Subsystem, wpcSubsystem) {
			p.IfPci.Subsystem = wpcSubsystem + " (gnss-sim CI)"
		}
		p.IfPTPCaps.HasPtpPins = true
		if p.IfPTPCaps.GnssDevice == "" {
			p.IfPTPCaps.GnssDevice = gnssDev
		}
	}
	for _, p := range l2lib.GlobalL2DiscoveryConfig.PtpIfList {
		patch(p)
	}
	for _, p := range l2lib.GlobalL2DiscoveryConfig.PtpIfListUnfiltered {
		patch(p)
	}
	logrus.Infof("Applied L2 WPC PCI overlay for netdevsim Telco GM: interfaces %v gnss=%s", want, gnssDev)
}
