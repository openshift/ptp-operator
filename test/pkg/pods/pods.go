package pods

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	testclient "github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/onsi/gomega"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/images"

	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/utils/pointer"
)

// ExecCommand runs command in the pod and returns buffer output.
// If mergeOutput is true, stderr will be merged into stdout, otherwise they are separate.
// Uses an unbounded context; prefer ExecCommandCtx when a deadline is needed.
func ExecCommand(cs *testclient.ClientSet, mergeOutput bool, pod *corev1.Pod, containerName string, command []string) (stdoutBuf, stderrBuf bytes.Buffer, err error) {
	return ExecCommandCtx(context.Background(), cs, mergeOutput, pod, containerName, command)
}

// lockedWriter wraps an io.Writer with a mutex so concurrent writes
// from StreamWithContext are serialized.
type lockedWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// snapshot returns an independent copy of the buffer contents.
func (w *lockedWriter) snapshot() bytes.Buffer {
	w.mu.Lock()
	defer w.mu.Unlock()
	var cp bytes.Buffer
	cp.Write(w.buf.Bytes())
	return cp
}

// ExecCommandCtx is like ExecCommand but accepts a context for deadline/cancellation control.
// Output buffers are mutex-synchronized and returned as independent copies.
func ExecCommandCtx(ctx context.Context, cs *testclient.ClientSet, mergeOutput bool, pod *corev1.Pod, containerName string, command []string) (stdoutBuf, stderrBuf bytes.Buffer, err error) {
	req := testclient.Client.CoreV1().RESTClient().
		Post().
		Namespace(pod.Namespace).
		Resource("pods").
		Name(pod.Name).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   command,
			Stdin:     false,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(cs.Config, "POST", req.URL())
	if err != nil {
		return stdoutBuf, stderrBuf, err
	}

	outW := &lockedWriter{}
	errW := &lockedWriter{}
	streamErr := exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:  nil,
		Stdout: outW,
		Stderr: errW,
		Tty:    false,
	})

	// Return independent snapshots so callers never share buffer state.
	stdoutBuf = outW.snapshot()
	stderrBuf = errW.snapshot()
	if mergeOutput {
		stdoutBuf.Write(stderrBuf.Bytes())
	}

	logrus.Tracef("ExecCommand podName=%s containerName=%s command=%v stdout=%s stderr=%s err=%s",
		pod.Name, containerName, command, stdoutBuf.String(), stderrBuf.String(), streamErr)
	if streamErr != nil {
		// Preserve the context error when the deadline/cancellation fired.
		if ctx.Err() != nil {
			streamErr = fmt.Errorf("%w: %w", ctx.Err(), streamErr)
		}
		return stdoutBuf, stderrBuf, fmt.Errorf("exec.StreamWithContext failure. Stdout: %s, Stderr: %s, Err: %w",
			stdoutBuf.String(), stderrBuf.String(), streamErr)
	}

	return stdoutBuf, stderrBuf, nil
}

// GetNodeTime reads the node's wall clock from the specified pod container.
func GetNodeTime(cs *testclient.ClientSet, pod *corev1.Pod, containerName string) (time.Time, error) {
	stdout, _, err := ExecCommand(cs, false, pod, containerName, []string{"date", "-u", "+%Y-%m-%dT%H:%M:%S.%NZ"})
	if err != nil {
		return time.Time{}, fmt.Errorf("read node time: %w", err)
	}
	nodeTime, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(stdout.String()))
	if err != nil {
		return time.Time{}, fmt.Errorf("parse node time: %w", err)
	}
	return nodeTime, nil
}

// returns true if the pod passed as paremeter is running on the node selected by the label passed as a parameter.
// the label represent a ptp conformance test role such as: grandmaster, clock under test, slave1, slave2
func PodRole(runningPod *corev1.Pod, label string) (bool, error) {
	nodeList, err := testclient.Client.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{
		LabelSelector: label,
	})
	if err != nil {
		return false, fmt.Errorf("error getting node list")
	}
	for NodeNumber := range nodeList.Items {
		if runningPod.Spec.NodeName == nodeList.Items[NodeNumber].Name {
			return true, nil
		}
	}
	return false, nil
}

// returns true if a pod has a given label or node name
func HasPodLabelOrNodeName(pod *corev1.Pod, label *string, nodeName *string) (result bool, err error) {
	if label == nil && nodeName == nil {
		return result, fmt.Errorf("label and nodeName are nil")
	}
	// node name might be present and will be superseded by label
	/*if label != nil && nodeName != nil {
		return result, fmt.Errorf("label or nodeName must be nil")
	}*/
	if label != nil {
		result, err = PodRole(pod, *label)
		if err != nil {
			return result, fmt.Errorf("could not check %q pod role, err: %s", pkg.PtrStringOrDefault(label, "<nil>"), err)
		}
	}
	if nodeName != nil {
		result = pod.Spec.NodeName == *nodeName
	}
	return result, nil
}

// WaitForCondition waits until the pod will have specified condition type with the expected status
func WaitForCondition(cs *testclient.ClientSet, pod *corev1.Pod, conditionType corev1.PodConditionType, conditionStatus corev1.ConditionStatus, timeout time.Duration) error {
	return wait.PollImmediate(time.Second, timeout, func() (bool, error) {
		updatePod, err := cs.Pods(pod.Namespace).Get(context.Background(), pod.Name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}

		for _, c := range updatePod.Status.Conditions {
			if c.Type == conditionType && c.Status == conditionStatus {
				return true, nil
			}
		}
		return false, nil
	})
}

func findRegexInStream(stream io.ReadCloser, r *regexp.Regexp, timeout time.Duration) (matches [][]string, err error) {
	logContent := ""
	buf := make([]byte, 2000)

	for start := time.Now(); time.Since(start) <= timeout && len(matches) == 0; {
		numBytes, err := stream.Read(buf)
		if err != nil {
			if err == io.EOF {
				logContent += string(buf[:numBytes])
				matches = r.FindAllStringSubmatch(logContent, -1)
				break
			} else {
				return nil, fmt.Errorf("error reading from stream: %s", err)
			}
		}

		if numBytes == 0 {
			time.Sleep(100 * time.Millisecond)
			continue
		}

		logContent += string(buf[:numBytes])
		matches = r.FindAllStringSubmatch(logContent, -1)
	}

	if len(matches) == 0 {
		return matches, errors.New("timedout waiting for matches")
	}

	return matches, nil
}

// CountPodLogMatchesSince returns the number of regex matches in the pod's
// current logs, optionally limited to entries at/after `since` (pass the zero
// time to read the whole log). Unlike GetPodLogsRegex[Since], it neither follows
// the stream nor waits: it reads the current snapshot once and returns the count
// (0 with a nil error when there are no matches). This makes it suitable for
// before/after delta comparisons where a count of zero is a valid baseline.
func CountPodLogMatchesSince(namespace string, podName string, containerName, regex string, isLiteralText bool, since time.Time) (int, error) {
	if isLiteralText {
		regex = regexp.QuoteMeta(regex)
	}
	r := regexp.MustCompile(regex)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	opts := corev1.PodLogOptions{
		Container: containerName,
		Follow:    false,
	}
	if !since.IsZero() {
		opts.SinceTime = &metav1.Time{Time: since}
	}

	stream, err := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &opts).Stream(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to open log snapshot for %s/%s container=%s: %w", namespace, podName, containerName, err)
	}
	defer stream.Close()

	content, err := io.ReadAll(stream)
	if err != nil {
		return 0, fmt.Errorf("failed to read log snapshot for %s/%s container=%s: %w", namespace, podName, containerName, err)
	}

	return len(r.FindAllStringSubmatch(string(content), -1)), nil
}

// GetPodLogSnapshot reads the current pod log once. A zero since reads the
// whole log. The snapshot is ordered, so a later line was written after an
// earlier one.
func GetPodLogSnapshot(namespace string, podName string, containerName string, since time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	opts := corev1.PodLogOptions{
		Container: containerName,
		Follow:    false,
	}
	if !since.IsZero() {
		opts.SinceTime = &metav1.Time{Time: since}
	}

	stream, err := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &opts).Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to open log snapshot for %s/%s container=%s: %w", namespace, podName, containerName, err)
	}
	defer stream.Close()

	content, err := io.ReadAll(stream)
	if err != nil {
		return "", fmt.Errorf("failed to read log snapshot for %s/%s container=%s: %w", namespace, podName, containerName, err)
	}
	return string(content), nil
}

// returns last Regex match in the logs for a given pod
func GetPodLogsRegexSince(namespace string, podName string, containerName, regex string, isLiteralText bool, timeout time.Duration, since time.Time) (matches [][]string, err error) {
	const matchOnlyFullLines = `\s*^`
	if isLiteralText {
		regex = regexp.QuoteMeta(regex)
	} else {
		regex += matchOnlyFullLines
	}

	r := regexp.MustCompile(regex)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Pass 1: read all existing log content since `since` without following.
	// A followed stream stops at the first chunk that contains a match, which
	// can miss later lines that were already written (for example the second
	// interface selection of a failover). Drain the snapshot first so every
	// existing match is returned.
	noFollowOpts := corev1.PodLogOptions{
		Container: containerName,
		Follow:    false,
		SinceTime: &metav1.Time{Time: since},
	}
	snapStream, err := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &noFollowOpts).Stream(ctx)
	if err != nil {
		logrus.Warnf("failed to open log stream for initial snapshot for %s/%s container=%s: %s", namespace, podName, containerName, err)
	} else {
		logContent, readErr := io.ReadAll(snapStream)
		snapStream.Close()
		if readErr == nil && len(logContent) > 0 {
			matches = r.FindAllStringSubmatch(string(logContent), -1)
			if len(matches) > 0 {
				return matches, nil
			}
		}
	}

	// Pass 2: no match in existing logs — follow the stream for new content.
	podLogOptions := corev1.PodLogOptions{
		Container: containerName,
		Follow:    true,
		SinceTime: &metav1.Time{Time: since},
	}

	podLogRequest := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &podLogOptions)

	stream, err := podLogRequest.Stream(ctx)
	if err != nil {
		return matches, fmt.Errorf("failed to open log streamn for %s/%s container=%s, err=%s", namespace, podName, containerName, err)
	}
	defer stream.Close()

	matches, err = findRegexInStream(stream, r, timeout)
	if err != nil {
		return matches, fmt.Errorf("could not find regex in log stream for %s/%s container=%s, err=%s", namespace, podName, containerName, err)
	}

	return matches, nil
}

// returns last Regex match in the logs for a given pod.
// It first reads a bounded recent snapshot without following, then falls back
// to following the stream and waiting for new content up to the given timeout.
func GetPodLogsRegex(namespace string, podName string, containerName, regex string, isLiteralText bool, timeout time.Duration) (matches [][]string, err error) {
	logTailLines := int64(20000)
	return getPodLogsRegex(namespace, podName, containerName, regex, isLiteralText, &logTailLines, timeout)
}

// GetPodLogsRegexUnbounded is like GetPodLogsRegex, but the initial snapshot
// reads the whole existing log instead of a bounded tail. Use it for rare
// selection lines that may be older than the bounded window.
func GetPodLogsRegexUnbounded(namespace string, podName string, containerName, regex string, isLiteralText bool, timeout time.Duration) (matches [][]string, err error) {
	return getPodLogsRegex(namespace, podName, containerName, regex, isLiteralText, nil, timeout)
}

func getPodLogsRegex(namespace string, podName string, containerName, regex string, isLiteralText bool, snapshotTailLines *int64, timeout time.Duration) (matches [][]string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	const matchOnlyFullLines = `\s*^`
	if isLiteralText {
		regex = regexp.QuoteMeta(regex)
	} else {
		regex += matchOnlyFullLines
	}

	r := regexp.MustCompile(regex)

	// Pass 1: read a snapshot without following. Most callers use a bounded
	// tail because the PTP daemon logs are high-volume (phc2sys at 16 Hz) and
	// reading the whole log can exceed the caller's timeout. Callers that need
	// a rare, possibly old line can request the unbounded snapshot instead.
	noFollowOpts := corev1.PodLogOptions{
		Container: containerName,
		Follow:    false,
		TailLines: snapshotTailLines,
	}
	noFollowReq := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &noFollowOpts)
	snapStream, err := noFollowReq.Stream(ctx)
	if err != nil {
		logrus.Warnf("failed to open log stream for initial snapshot for %s/%s container=%s: %s", namespace, podName, containerName, err)
	} else {
		logContent, readErr := io.ReadAll(snapStream)
		snapStream.Close()
		if readErr == nil && len(logContent) > 0 {
			matches = r.FindAllStringSubmatch(string(logContent), -1)
			if len(matches) > 0 {
				return matches, nil
			}
		}
	}

	// Pass 2: no match in existing logs — follow the stream for new content.
	followTailLines := int64(20000)
	followOpts := corev1.PodLogOptions{
		Container: containerName,
		Follow:    true,
		TailLines: &followTailLines,
	}
	followReq := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &followOpts)
	stream, err := followReq.Stream(ctx)
	if err != nil {
		return matches, fmt.Errorf("failed to open log streamn for %s/%s container=%s, err=%s", namespace, podName, containerName, err)
	}
	defer stream.Close()

	matches, err = findRegexInStream(stream, r, timeout)
	if err != nil {
		return matches, fmt.Errorf("could not find regex in log stream for %s/%s container=%s, err=%s", namespace, podName, containerName, err)
	}

	return matches, nil
}

func ExecutePtpInterfaceCommand(pod corev1.Pod, interfaceName string, command string) {
	const (
		pollingInterval = 3 * time.Second
	)
	gomega.Eventually(func() error {
		_, _, err := ExecCommand(client.Client, true, &pod, "container-00", []string{"sh", "-c", command})
		return err
	}, pkg.TimeoutIn10Minutes, pollingInterval).Should(gomega.BeNil())
}

func CheckRestart(pod corev1.Pod) {
	logrus.Printf("Restarting the node %s that pod %s is running on", pod.Spec.NodeName, pod.Name)

	const (
		pollingInterval = 3 * time.Second
	)

	gomega.Eventually(func() error {
		_, _, err := ExecCommand(client.Client, true, &pod, "container-00", []string{"chroot", "/host", "shutdown", "-r"})
		return err
	}, pkg.TimeoutIn10Minutes, pollingInterval).Should(gomega.BeNil())
}

func GetRebootDaemonsetPodsAt(node string) *corev1.PodList {

	rebootDaemonsetPodList, err := client.Client.CoreV1().Pods(pkg.RebootDaemonSetNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "name=" + pkg.RebootDaemonSetName, FieldSelector: fmt.Sprintf("spec.nodeName=%s", node)})
	gomega.Expect(err).ToNot(gomega.HaveOccurred())

	return rebootDaemonsetPodList
}

func getDefinition(namespace string) *corev1.Pod {
	podObject := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "testpod-",
			Namespace:    namespace},
		Spec: corev1.PodSpec{
			TerminationGracePeriodSeconds: pointer.Int64Ptr(0),
			Containers: []corev1.Container{{Name: "test",
				Image:   images.For(images.TestUtils),
				Command: []string{"/bin/bash", "-c", "sleep INF"}}}}}

	return podObject
}

// DefinePodOnNode creates the pod defintion with a node selector
func DefinePodOnNode(namespace string, nodeName string) *corev1.Pod {
	pod := getDefinition(namespace)
	pod.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": nodeName}
	return pod
}

// RedefineAsPrivileged updates the pod definition to be privileged
func RedefineAsPrivileged(pod *corev1.Pod, containerName string) (*corev1.Pod, error) {
	c := containerByName(pod, containerName)
	if c == nil {
		return pod, fmt.Errorf("container with name: %s not found in pod", containerName)
	}
	if c.SecurityContext == nil {
		c.SecurityContext = &corev1.SecurityContext{}
	}
	c.SecurityContext.Privileged = pointer.BoolPtr(true)

	return pod, nil
}

func containerByName(pod *corev1.Pod, containerName string) *corev1.Container {
	if containerName == "" {
		return &pod.Spec.Containers[0]
	}

	for _, c := range pod.Spec.Containers {
		if c.Name == containerName {
			return &c
		}
	}

	return nil
}
