package event

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	ptpEvent "github.com/redhat-cne/sdk-go/pkg/event/ptp"

	ce "github.com/cloudevents/sdk-go/v2/event"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	testclient "github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/namespaces"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/pods"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/ptphelper"
	chanpubsub "github.com/redhat-cne/channel-pubsub"
	exports "github.com/redhat-cne/ptp-listener-exports"
	cneevent "github.com/redhat-cne/sdk-go/pkg/event"
	sdktypes "github.com/redhat-cne/sdk-go/pkg/types"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/pointer"
)

var ProducerNamespace = pkg.PtpNamespace

// plaintextCreatedNsUID holds the UID of the namespace created by the
// plaintext CreateConsumerApp. Used by DeployConsumer for UID-preconditioned
// rollback. Empty if the namespace was not created by this call (AlreadyExists).
var plaintextCreatedNsUID types.UID

const (
	// ConsumerNamespacePlaintext is the consumer namespace for plaintext mode.
	ConsumerNamespacePlaintext    = "ptp-event-framework-test"
	ConsumerPodName               = "consumer"
	ConsumerSidecarContainerName  = "sidecar"
	ConsumerSaName                = "consumer-sa"
	ConsumerServiceName           = "consumer-events-subscription-service"
	TestSidecarSuccessLogString   = "rest service returned healthy status"
	ConsumerReadyLogString        = "waiting for events"
	ConsumerContainerName         = "consumer"
	sidecarNamespaceDeleteTimeout = time.Minute * 2
	consumerReadyTimeout          = time.Minute * 2
	ApiBaseV1                     = "127.0.0.1:9085/api/ocloudNotifications/v1/"
	ApiBaseV2                     = "127.0.0.1:9043/api/ocloudNotifications/v2"
)

// ConsumerNamespace returns the namespace for the event consumer. In
// secured mode it uses SecuredConsumerNamespace ("cloud-events") to
// match the publisher's allowedCallbackHosts; in plaintext mode it
// uses ConsumerNamespacePlaintext ("ptp-event-framework-test").
var ConsumerNamespace = ConsumerNamespacePlaintext

var (
	PubSub *chanpubsub.Pubsub
)

func InitPubSub() {
	PubSub = chanpubsub.NewPubsub()
}

// CepLocalURL returns the localhost URL for a cloud-event-proxy endpoint
// path (e.g. "/health", "/publishers") inside a daemon pod. In secured
// mode the proxy listens on HTTPS; in plain mode it listens on HTTP.
func CepLocalURL(path string) string {
	scheme := "http"
	if Secured() {
		scheme = "https"
	}
	return scheme + "://" + ApiBaseV2 + path
}

// CepLocalCurlArgs returns a curl command-line suitable for exec'ing
// inside the cloud-event-proxy container to reach a localhost endpoint.
// In secured mode it uses HTTPS with -k (the serving cert is for the
// Service DNS name, not 127.0.0.1, so strict hostname verification
// cannot pass on loopback — -k is acceptable because we are inside the
// same pod and there is no MITM risk). The /health path is auth-exempt
// per the auth-config template (bindata/linuxptp/auth-config.yaml:
// "Only exact GET health is exempt"); every other path requires the
// daemon's mounted mTLS client cert and ServiceAccount bearer token.
func CepLocalCurlArgs(path string) []string {
	if Secured() && path != "/health" {
		// Non-health endpoints require mTLS + bearer token. The token
		// file must be read at runtime via shell expansion, so wrap the
		// entire curl in sh -c.
		return []string{"sh", "-c",
			"curl -s --max-time 5 -k" +
				" --cert /etc/cloud-event-proxy/client-certs/tls.crt" +
				" --key /etc/cloud-event-proxy/client-certs/tls.key" +
				" -H \"Authorization: Bearer $(cat /var/run/event-api-token/token)\"" +
				" " + CepLocalURL(path)}
	}
	args := []string{"curl", "-s", "--max-time", "5"}
	if Secured() {
		args = append(args, "-k")
	}
	args = append(args, CepLocalURL(path))
	return args
}

// checkConsumerNamespace prevents the consumer cleanup from deleting the operator namespace.
func checkConsumerNamespace() error {
	if ConsumerNamespace == ProducerNamespace {
		return fmt.Errorf("consumer namespace %q is the PTP operator namespace, refusing to delete it", ConsumerNamespace)
	}
	return nil
}

// Enable reports whether PTP cloud events must be exercised by the tests.
// Events are required on PTP operator 5.1+ (CEPv2); on older releases they are
// opt-in via the ENABLE_PTP_EVENT env var.
func Enable() bool {
	if eventMode, _ := strconv.ParseBool(os.Getenv("ENABLE_PTP_EVENT")); eventMode {
		return true
	}
	return ptphelper.IsPTPOperatorVersionAtLeast(cepV2MinOperatorVersion)
}

// cepV2MinOperatorVersion is the first PTP operator version that ships CEPv2
const cepV2MinOperatorVersion = "5.1"

// IsCEPV2 reports whether the running cloud-event-proxy is CEPv2, not CEPv1.
func IsCEPV2() bool {
	return ptphelper.IsPTPOperatorVersionAtLeast(cepV2MinOperatorVersion)
}

// IsV1RegressionNeeded returns true when we need to test both v1 and v2 event API
func IsV1EventRegressionNeeded() bool {
	value, _ := strconv.ParseBool(os.Getenv("ENABLE_V1_REGRESSION"))
	return value
}

// returns 2.0 if EVENT_API_VERSION is invalid or not set
func GetDefaultApiVersion() string {
	value, isSet := os.LookupEnv("EVENT_API_VERSION")
	if isSet {
		if _, err := strconv.ParseFloat(value, 64); err == nil {
			return value
		} else {
			logrus.Warnf("EVENT_API_VERSION %s is not valid", value)
		}
	}
	return "2.0"
}

// GetConsumerImage ...
func GetConsumerImage() string {
	consumerImage, _ := os.LookupEnv("CONSUMER_IMG")
	if consumerImage == "" {
		consumerImage = "quay.io/redhat-cne/cloud-event-consumer:latest"
		logrus.Warnf("CONSUMER_IMG is not set, use default value")
	}
	logrus.Infof("Use CONSUMER_IMG %s", consumerImage)
	return consumerImage
}

func CreateConsumerAppWithSidecar(nodeNameFull string) (err error) {
	nodeName := nodeNameFull
	// using the first component of the node name before the first dot (master2.example.com -> master2)
	if nodeNameFull != "" && strings.Contains(nodeNameFull, ".") {
		nodeName = strings.Split(nodeName, ".")[0]
	}
	testSidecarImageName, err := GetCloudEventProxyImageFromPod()
	if err != nil {
		return fmt.Errorf("could not get test sidecar image, err=%s", err)
	}
	rootUser := pointer.Int64(0)
	aPod := corev1.Pod{
		TypeMeta: v1.TypeMeta{
			Kind:       "Pod",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      ConsumerPodName,
			Namespace: ConsumerNamespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "consumer",
			},
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "pubsubstore",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				},
			},
			ServiceAccountName: ConsumerSaName,
			Containers: []corev1.Container{
				{Name: ConsumerSidecarContainerName,
					Image: testSidecarImageName,
					SecurityContext: &corev1.SecurityContext{
						Privileged: pointer.Bool(true),
						RunAsUser:  rootUser,
					},

					Args: []string{"--metrics-addr=127.0.0.1:9091",
						"--store-path=/store",
						"--transport-host=consumer-events-subscription-service." + ConsumerNamespace + ".svc.cluster.local:9043",
						"--http-event-publishers=ptp-event-publisher-service-NODE_NAME." + ProducerNamespace + ".svc.cluster.local:9043",
						"--api-port=8089"},
					Env: []corev1.EnvVar{{Name: "NODE_NAME", Value: nodeNameFull}},
					Ports: []corev1.ContainerPort{{Name: "sub-port", ContainerPort: 9043},
						{Name: "metrics-port", ContainerPort: 9091}},
					VolumeMounts: []corev1.VolumeMount{{MountPath: "/store", Name: "pubsubstore"}},
				},
				{Name: ConsumerContainerName,
					Image: GetConsumerImage(),
					SecurityContext: &corev1.SecurityContext{
						Privileged: pointer.Bool(true),
						RunAsUser:  rootUser,
					},

					Args: []string{"--local-api-addr=127.0.0.1:9089",
						"--api-path=/api/ocloudNotifications/v1/",
						"--api-addr=127.0.0.1:8089",
						"--http-event-publishers=ptp-event-publisher-service-NODE_NAME." + ProducerNamespace + ".svc.cluster.local:9043"},

					Env: []corev1.EnvVar{{Name: "NODE_NAME", Value: nodeNameFull},
						{Name: "CONSUMER_TYPE", Value: "PTP"},
						{Name: "ENABLE_STATUS_CHECK", Value: "true"},
					},
				},
			},
		},
	}

	if err := checkConsumerNamespace(); err != nil {
		return err
	}
	// delete namespace if present
	if namespaces.IsPresent(ConsumerNamespace, client.Client) {
		err := namespaces.Delete(ConsumerNamespace, client.Client)
		if err != nil {
			logrus.Warnf("could not delete namespace=%s, err=%s", ConsumerNamespace, err)
		}
		// wait for the namespace to be deleted
		err = namespaces.WaitForDeletion(client.Client, ConsumerNamespace, sidecarNamespaceDeleteTimeout)
		if err != nil {
			return err
		}
		logrus.Infof("namespace %s deleted", ConsumerNamespace)
	}

	labels := map[string]string{
		"security.openshift.io/scc.podSecurityLabelSync": "false",
		"pod-security.kubernetes.io/audit":               "privileged",
		"pod-security.kubernetes.io/enforce":             "privileged",
		"pod-security.kubernetes.io/warn":                "privileged",
		"openshift.io/cluster-monitoring":                "true",
	}
	// create sidecar namespace
	sidecarNS := &corev1.Namespace{ObjectMeta: v1.ObjectMeta{Name: ConsumerNamespace, Labels: labels}}
	createdSidecarNS, createErr := testclient.Client.CoreV1().Namespaces().Create(
		context.TODO(), sidecarNS, v1.CreateOptions{})
	if createErr != nil {
		if !kerrors.IsAlreadyExists(createErr) {
			return fmt.Errorf("could not create namespace=%s: %w", ConsumerNamespace, createErr)
		}
	} else {
		logrus.Infof("Created sidecar consumer namespace %s (UID %s)", ConsumerNamespace, createdSidecarNS.UID)
	}

	err = CreateConsumerServiceAccount()
	if err != nil {
		return err
	}

	err = ConfigureRoles()
	if err != nil {
		return err
	}

	err = CreateConsumerService()
	if err != nil {
		return err
	}

	// create sidecar pod
	podInstance, err := client.Client.Pods(ConsumerNamespace).Create(context.TODO(), &aPod, v1.CreateOptions{})
	if err != nil {
		return err
	}

	//wait for pod to be ready
	err = pods.WaitForCondition(client.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 5*time.Minute)
	if err != nil {
		return err
	}

	//wait for success logs to appear in sidecar pod
	_, err = pods.GetPodLogsRegex(ConsumerNamespace, ConsumerPodName, ConsumerSidecarContainerName, TestSidecarSuccessLogString, true, time.Minute*3)
	if err == nil {
		logrus.Infof("PTP events test consumer pod is up and running")
	}
	return err
}

// CreateConsumerApp deploys the standalone CEPv2 event consumer in
// plaintext mode. For secured mode, use DeployConsumer instead, which
// returns a cleanup function that handles publisher input save/restore,
// CRB removal, and namespace ownership.
func CreateConsumerApp(nodeNameFull string) (err error) {
	rootUser := pointer.Int64(0)
	aPod := corev1.Pod{
		TypeMeta: v1.TypeMeta{
			Kind:       "Pod",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      ConsumerPodName,
			Namespace: ConsumerNamespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": "consumer",
			},
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "pubsubstore",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				},
			},
			ServiceAccountName: ConsumerSaName,
			Containers: []corev1.Container{
				{Name: ConsumerContainerName,
					Image: GetConsumerImage(),
					SecurityContext: &corev1.SecurityContext{
						Privileged: pointer.Bool(true),
						RunAsUser:  rootUser,
					},

					// --api-addr and --api-version are marked "Obsolete" in the
					// event-consumer binary (main.go:92-93) and are omitted.
					Args: []string{"--local-api-addr=consumer-events-subscription-service." + ConsumerNamespace + ".svc.cluster.local:9043",
						"--api-path=/api/ocloudNotifications/v2/",
						"--http-event-publishers=ptp-event-publisher-service-NODE_NAME." + ProducerNamespace + ".svc.cluster.local:9043"},

					Env: []corev1.EnvVar{{Name: "NODE_NAME", Value: nodeNameFull},
						{Name: "CONSUMER_TYPE", Value: "PTP"},
						{Name: "ENABLE_STATUS_CHECK", Value: "true"},
					},
				},
			},
		},
	}

	if err := checkConsumerNamespace(); err != nil {
		return err
	}
	// delete namespace if present
	if namespaces.IsPresent(ConsumerNamespace, client.Client) {
		err := namespaces.Delete(ConsumerNamespace, client.Client)
		if err != nil {
			logrus.Warnf("could not delete namespace=%s, err=%s", ConsumerNamespace, err)
		}
		// wait for the namespace to be deleted
		err = namespaces.WaitForDeletion(client.Client, ConsumerNamespace, sidecarNamespaceDeleteTimeout)
		if err != nil {
			return err
		}
		logrus.Infof("namespace %s deleted", ConsumerNamespace)
	}

	labels := map[string]string{
		"security.openshift.io/scc.podSecurityLabelSync": "false",
		"pod-security.kubernetes.io/audit":               "privileged",
		"pod-security.kubernetes.io/enforce":             "privileged",
		"pod-security.kubernetes.io/warn":                "privileged",
		"openshift.io/cluster-monitoring":                "true",
	}

	ptNS := &corev1.Namespace{ObjectMeta: v1.ObjectMeta{Name: ConsumerNamespace, Labels: labels}}
	plaintextCreatedNsUID = "" // reset before each attempt
	createdNS, createErr := plaintextClient().CoreV1().Namespaces().Create(
		context.TODO(), ptNS, v1.CreateOptions{})
	if createErr != nil {
		if !kerrors.IsAlreadyExists(createErr) {
			return fmt.Errorf("could not create namespace=%s: %w", ConsumerNamespace, createErr)
		}
		// AlreadyExists => not ours, no rollback needed.
		plaintextCreatedNsUID = ""
	} else {
		plaintextCreatedNsUID = createdNS.UID
		logrus.Infof("Created plaintext consumer namespace %s (UID %s)", ConsumerNamespace, createdNS.UID)
	}

	err = CreateConsumerServiceAccount()
	if err != nil {
		return err
	}

	err = CreateConsumerService()
	if err != nil {
		return err
	}

	podInstance, err := client.Client.Pods(ConsumerNamespace).Create(context.TODO(), &aPod, v1.CreateOptions{})
	if err != nil {
		return err
	}

	//wait for pod to be ready
	err = pods.WaitForCondition(client.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 5*time.Minute)
	if err != nil {
		return err
	}

	logrus.Infof("PTP events test consumer pod is up and running")
	return nil
}

// DeployConsumer creates the event consumer and returns a cleanup
// function. In secured mode it uses DeploySecuredConsumer which
// provisions TLS/OAuth resources, saves pre-existing publisher inputs,
// and returns a cleanup that restores them. In plaintext mode it calls
// CreateConsumerApp and the cleanup deletes the consumer namespace.
// PlaintextClientOverride, when non-nil, is used by DeployConsumer's
// plaintext rollback instead of testclient.Client. Tests inject a fake.
var PlaintextClientOverride kubernetes.Interface

// PlaintextSetupFunc is the function DeployConsumer calls for plaintext
// setup. Defaults to CreateConsumerApp. Tests override it to inject a
// fake that can fail at controlled points.
var PlaintextSetupFunc func(string) error

func plaintextSetup(nodeNameFull string) error {
	if PlaintextSetupFunc != nil {
		return PlaintextSetupFunc(nodeNameFull)
	}
	return CreateConsumerApp(nodeNameFull)
}

// plaintextClient returns the clientset for the plaintext deploy path.
func plaintextClient() kubernetes.Interface {
	if PlaintextClientOverride != nil {
		return PlaintextClientOverride
	}
	return testclient.Client
}

// ResetPlaintextNsUID clears the per-attempt plaintext namespace UID
// so a stale UID from an earlier attempt never leaks into rollback.
// Called at the start of each DeployConsumer attempt.
func ResetPlaintextNsUID() {
	plaintextCreatedNsUID = ""
}

func DeployConsumer(nodeNameFull string) (cleanup func() error, err error) {
	nop := func() error { return nil }
	ResetPlaintextNsUID()
	if Secured() {
		return DeploySecuredConsumer(nodeNameFull)
	}
	if err := plaintextSetup(nodeNameFull); err != nil {
		// Roll back namespace if this attempt created it. The UID is
		// recorded directly from the Create result by CreateConsumerApp
		// (no later GET needed). AlreadyExists sets the UID to empty
		// (not ours, no rollback).
		if plaintextCreatedNsUID != "" {
			uid := plaintextCreatedNsUID
			delErr := plaintextClient().CoreV1().Namespaces().Delete(
				context.TODO(), ConsumerNamespace, metav1.DeleteOptions{
					Preconditions: &metav1.Preconditions{UID: &uid},
				})
			if delErr != nil && !kerrors.IsNotFound(delErr) && !kerrors.IsConflict(delErr) {
				return nop, errors.Join(err, fmt.Errorf("plaintext namespace rollback: %w", delErr))
			}
		}
		return nop, err
	}
	return func() error {
		return DeleteConsumerNamespace()
	}, nil
}

// WaitForConsumerReady polls the publisher's health endpoint from within the
// consumer pod until it responds OK, then waits for the consumer app to log
// "waiting for events" confirming it has finished initialization.
func WaitForConsumerReady(nodeNameFull string) error {
	scheme := "http"
	if Secured() {
		scheme = "https"
	}
	publisherHealthURL := fmt.Sprintf("%s://%s/api/ocloudNotifications/v2/health",
		scheme, PublisherServiceHost(nodeNameFull))
	logrus.Infof("Waiting for publisher to become ready at %s", publisherHealthURL)

	consumerPod, err := testclient.Client.Pods(ConsumerNamespace).Get(context.TODO(), ConsumerPodName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("could not get consumer pod: %s", err)
	}

	publisherReady := false
	deadline := time.Now().Add(consumerReadyTimeout)
	var lastErr error
	var lastStdout, lastStderr string
	for time.Now().Before(deadline) {
		curlArgs := []string{"curl", "-s", "-S", "--max-time", "5"}
		if Secured() {
			// The health endpoint is exempt from bearer-token auth but
			// the TLS layer still requires a valid client certificate
			// when mTLS is enabled (enableMTLS: true in auth-config).
			curlArgs = append(curlArgs,
				"--cacert", consumerCACertPath,
				"--cert", consumerClientCertPath,
				"--key", consumerClientKeyPath,
			)
		}
		curlArgs = append(curlArgs, publisherHealthURL)
		buf, stderr, execErr := pods.ExecCommand(
			testclient.Client,
			false,
			consumerPod,
			ConsumerContainerName,
			curlArgs,
		)
		lastStdout = buf.String()
		lastStderr = stderr.String()
		lastErr = execErr
		if execErr == nil && strings.Contains(lastStdout, "OK") {
			logrus.Info("Publisher health endpoint is ready")
			publisherReady = true
			break
		}
		time.Sleep(2 * time.Second)
	}
	if !publisherReady {
		logrus.Errorf("Publisher health probe last attempt: stdout=%q stderr=%q err=%v", lastStdout, lastStderr, lastErr)
		dumpConsumerDiagnostics()
		return fmt.Errorf("publisher health endpoint %s did not return OK within %s", publisherHealthURL, consumerReadyTimeout)
	}

	logrus.Info("Waiting for consumer app to finish initialization")
	_, err = pods.GetPodLogsRegex(ConsumerNamespace, ConsumerPodName, ConsumerContainerName, ConsumerReadyLogString, true, consumerReadyTimeout)
	if err != nil {
		dumpConsumerDiagnostics()
		return fmt.Errorf("consumer app did not become ready: %s", err)
	}
	logrus.Info("Consumer app is ready")
	return nil
}

// dumpConsumerDiagnostics logs the consumer pod phase, container statuses
// (state, last terminated reason/exit code, restart count) and the last 50
// lines of the consumer container's logs (current and previous) so the
// next CI run shows the crash cause without a re-run.
func dumpConsumerDiagnostics() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pod, err := testclient.Client.CoreV1().Pods(ConsumerNamespace).Get(ctx, ConsumerPodName, metav1.GetOptions{})
	if err != nil {
		logrus.Errorf("Consumer diagnostics: could not get pod: %v", err)
		return
	}
	logrus.Errorf("Consumer diagnostics: phase=%s", pod.Status.Phase)
	for _, cs := range pod.Status.ContainerStatuses {
		logrus.Errorf("Consumer diagnostics: container=%s ready=%v restarts=%d state=%+v",
			cs.Name, cs.Ready, cs.RestartCount, cs.State)
		if cs.LastTerminationState.Terminated != nil {
			t := cs.LastTerminationState.Terminated
			logrus.Errorf("Consumer diagnostics: container=%s lastTerminated: reason=%s exitCode=%d message=%s",
				cs.Name, t.Reason, t.ExitCode, t.Message)
		}
	}
	for _, previous := range []bool{false, true} {
		label := "current"
		if previous {
			label = "previous"
		}
		tailLines := int64(50)
		opts := corev1.PodLogOptions{Container: ConsumerContainerName, TailLines: &tailLines, Previous: previous}
		stream, logErr := testclient.Client.CoreV1().Pods(ConsumerNamespace).GetLogs(ConsumerPodName, &opts).Stream(ctx)
		if logErr != nil {
			logrus.Errorf("Consumer diagnostics: could not get %s logs: %v", label, logErr)
			continue
		}
		scanner := bufio.NewScanner(stream)
		var lines []string
		for scanner.Scan() {
			lines = append(lines, scanner.Text())
		}
		stream.Close()
		if len(lines) > 0 {
			logrus.Errorf("Consumer diagnostics: %s logs (last %d lines):\n%s",
				label, len(lines), strings.Join(lines, "\n"))
		}
	}
}

// oauthErrorMarkers are substrings whose presence in a consumer log
// indicates the consumer SA is missing the system:auth-delegator
// ClusterRoleBinding, causing every pushed event callback to be
// rejected with 401.
var oauthErrorMarkers = []string{
	"OAuth token validation failed",
	"tokenreviews",
}

// FindOAuthError returns the first OAuth/TokenReview error marker found
// in logContent, or "" if none is present. It is a pure function so it
// can be unit-tested without a cluster.
func FindOAuthError(logContent string) string {
	for _, m := range oauthErrorMarkers {
		if strings.Contains(logContent, m) {
			return m
		}
	}
	return ""
}

// CheckConsumerOAuthErrors reads the full consumer container log and
// returns an error if it contains OAuth/TokenReview permission failures
// or if the log stream itself fails (so the caller knows the check was
// inconclusive). In plaintext mode it is a no-op.
// Use as an assertion: Expect(event.CheckConsumerOAuthErrors()).To(Succeed()).
func CheckConsumerOAuthErrors() error {
	if !Secured() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Check if the consumer container has restarted — if so, also scan
	// the previous log since OAuth errors from the initial container may
	// no longer be in the current log.
	pod, podErr := testclient.Client.CoreV1().Pods(ConsumerNamespace).Get(ctx, ConsumerPodName, metav1.GetOptions{})
	if podErr != nil {
		return fmt.Errorf("OAuth error check inconclusive: could not get consumer pod to determine restartCount: %w", podErr)
	}
	restartCount := int32(-1) // -1 means container status not found
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == ConsumerContainerName {
			restartCount = cs.RestartCount
			break
		}
	}
	if restartCount < 0 {
		return fmt.Errorf("OAuth error check inconclusive: consumer container %q status not found in pod %s/%s",
			ConsumerContainerName, ConsumerNamespace, ConsumerPodName)
	}

	// With restartCount > 1, previous logs only cover the penultimate
	// container; earlier restarts' logs are lost. Return inconclusive.
	if restartCount > 1 {
		return fmt.Errorf("OAuth error check inconclusive: consumer restarted %d times; only the latest previous log is available", restartCount)
	}

	origUID := pod.UID

	logsToCheck := []bool{false} // current log
	if restartCount > 0 {
		logsToCheck = append(logsToCheck, true) // also previous log
	}

	for _, previous := range logsToCheck {
		opts := corev1.PodLogOptions{Container: ConsumerContainerName, Previous: previous}
		stream, err := testclient.Client.CoreV1().Pods(ConsumerNamespace).
			GetLogs(ConsumerPodName, &opts).Stream(ctx)
		if err != nil {
			if previous {
				return fmt.Errorf("OAuth error check inconclusive: consumer restarted (count=%d) but previous logs unavailable: %w",
					restartCount, err)
			}
			return fmt.Errorf("OAuth error check: could not open consumer log stream: %w", err)
		}
		content, readErr := io.ReadAll(stream)
		stream.Close()
		if readErr != nil {
			return fmt.Errorf("OAuth error check: could not read consumer log stream (previous=%v): %w", previous, readErr)
		}
		if marker := FindOAuthError(string(content)); marker != "" {
			label := "current"
			if previous {
				label = "previous"
			}
			return fmt.Errorf("consumer %s log contains %q — the consumer SA likely lacks the system:auth-delegator ClusterRoleBinding", label, marker)
		}
	}

	// Before declaring success, recheck pod UID and restartCount.
	// If either changed during inspection, the logs we read may not
	// reflect the current container.
	recheckPod, recheckErr := testclient.Client.CoreV1().Pods(ConsumerNamespace).Get(ctx, ConsumerPodName, metav1.GetOptions{})
	if recheckErr != nil {
		return fmt.Errorf("OAuth error check inconclusive: recheck GET failed: %w", recheckErr)
	}
	if recheckPod.UID != origUID {
		return fmt.Errorf("OAuth error check inconclusive: pod UID changed during inspection (was %s, now %s)", origUID, recheckPod.UID)
	}
	recheckFound := false
	for _, cs := range recheckPod.Status.ContainerStatuses {
		if cs.Name == ConsumerContainerName {
			recheckFound = true
			if cs.RestartCount != restartCount {
				return fmt.Errorf("OAuth error check inconclusive: restartCount changed during inspection (was %d, now %d)", restartCount, cs.RestartCount)
			}
			break
		}
	}
	if !recheckFound {
		return fmt.Errorf("OAuth error check inconclusive: consumer container %q status not found in recheck of pod %s/%s",
			ConsumerContainerName, ConsumerNamespace, ConsumerPodName)
	}
	return nil
}

// DumpPushEventDeliveryDiagnostics logs consumer and cloud-event-proxy container
// logs plus the publisher subscription state to help diagnose why pushed events
// did not reach the consumer after a cloud-event-proxy restart. It also checks
// for OAuth/TokenReview errors that indicate a missing auth-delegator binding.
func DumpPushEventDeliveryDiagnostics(publisherPod *corev1.Pod) {
	logrus.Errorf("=== Push event delivery diagnostics (consumer) ===")
	dumpConsumerDiagnostics()
	if err := CheckConsumerOAuthErrors(); err != nil {
		logrus.Errorf("OAuth error check: %v", err)
	}

	if publisherPod == nil {
		logrus.Errorf("Publisher diagnostics: publisherPod is nil, skipping")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Cloud-event-proxy container logs (current and previous).
	for _, previous := range []bool{false, true} {
		label := "current"
		if previous {
			label = "previous"
		}
		tailLines := int64(100)
		opts := corev1.PodLogOptions{
			Container: pkg.EventProxyContainerName,
			TailLines: &tailLines,
			Previous:  previous,
		}
		stream, err := testclient.Client.CoreV1().Pods(publisherPod.Namespace).
			GetLogs(publisherPod.Name, &opts).Stream(ctx)
		if err != nil {
			logrus.Errorf("Publisher diagnostics: could not get %s cloud-event-proxy logs: %v", label, err)
			continue
		}
		scanner := bufio.NewScanner(stream)
		var lines []string
		for scanner.Scan() {
			lines = append(lines, scanner.Text())
		}
		stream.Close()
		if len(lines) > 0 {
			logrus.Errorf("Publisher diagnostics: %s cloud-event-proxy logs (last %d lines):\n%s",
				label, len(lines), strings.Join(lines, "\n"))
		}
	}

	// Query the publisher subscription endpoint to verify subscriptions persist.
	// Use the same bounded context so the exec cannot outlive the diagnostic window.
	curlArgs := CepLocalCurlArgs("/subscriptions")
	buf, stderr, err := pods.ExecCommandCtx(ctx, testclient.Client, false, publisherPod, pkg.EventProxyContainerName, curlArgs)
	if err != nil {
		logrus.Errorf("Publisher diagnostics: subscription query failed: %v (stderr: %s)", err, stderr.String())
	} else {
		logrus.Errorf("Publisher diagnostics: subscriptions after restart:\n%s", buf.String())
	}
}

// WaitForCloudEventProxyReady waits for the cloud-event-proxy to recover
// after a process kill. It handles two restart models:
//   - Container restart (Kind): the killed process IS PID 1, container
//     RestartCount increases.
//   - Process restart (OCP hostPID): systemd/CRI-O restarts the process
//     inside the same container, RestartCount may not change.
//
// The pod argument should reflect the pre-kill state for baseline comparison.
func WaitForCloudEventProxyReady(pod *corev1.Pod) error {
	refreshPod := func() (*corev1.Pod, error) {
		return client.Client.CoreV1().Pods(pod.Namespace).Get(context.TODO(), pod.Name, metav1.GetOptions{})
	}

	initialRestarts := int32(-1)
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == pkg.EventProxyContainerName {
			initialRestarts = cs.RestartCount
			break
		}
	}
	if initialRestarts == -1 {
		return fmt.Errorf("cloud-event-proxy container not found in pod %s/%s status", pod.Namespace, pod.Name)
	}

	// Brief pause to let the kill take effect before polling.
	time.Sleep(3 * time.Second)

	// Check if the container restarted (RestartCount increased).
	restarted := false
	if current, err := refreshPod(); err == nil {
		for _, cs := range current.Status.ContainerStatuses {
			if cs.Name == pkg.EventProxyContainerName && cs.RestartCount > initialRestarts {
				logrus.Infof("cloud-event-proxy container restarted (restarts: %d -> %d)",
					initialRestarts, cs.RestartCount)
				restarted = true
				break
			}
		}
	}
	if !restarted {
		logrus.Info("container RestartCount unchanged — process-level restart (hostPID)")
	}

	// Wait for health endpoint regardless of restart model.
	healthOK := false
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		current, err := refreshPod()
		if err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		buf, _, execErr := pods.ExecCommand(client.Client, true, current, pkg.EventProxyContainerName,
			CepLocalCurlArgs("/health"))
		if execErr == nil && strings.Contains(buf.String(), "OK") {
			logrus.Info("cloud-event-proxy health endpoint is ready")
			healthOK = true
			break
		}
		time.Sleep(2 * time.Second)
	}
	if !healthOK {
		return fmt.Errorf("cloud-event-proxy health endpoint did not recover within 5 minutes")
	}
	return nil
}

const roleName = "use-privileged"
const roleBindingName = "sidecar-rolebinding"

func ConfigureRoles() error {
	aRole := rbacv1.Role{
		TypeMeta: v1.TypeMeta{
			Kind:       "Role",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      roleName,
			Namespace: ConsumerNamespace,
		},
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{"security.openshift.io"},
			Resources:     []string{"securitycontextconstraints"},
			ResourceNames: []string{"privileged"},
			Verbs:         []string{"use"},
		},
		},
	}

	aRoleBinding := rbacv1.RoleBinding{
		TypeMeta: v1.TypeMeta{
			Kind:       "RoleBinding",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      roleBindingName,
			Namespace: ConsumerNamespace,
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      ConsumerSaName,
			Namespace: ConsumerNamespace,
		}},
		RoleRef: rbacv1.RoleRef{
			Kind:     "Role",
			Name:     roleName,
			APIGroup: "rbac.authorization.k8s.io",
		},
	}

	_, err := client.Client.RbacV1().Roles(ConsumerNamespace).Create(context.TODO(), &aRole, v1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("error creating role, err=%s", err)
	}

	_, err = client.Client.RbacV1().RoleBindings(ConsumerNamespace).Create(context.TODO(), &aRoleBinding, v1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("error creating role bindings, err=%s", err)
	}
	return nil
}

func CreateConsumerServiceAccount() error {
	labels := map[string]string{}
	if Secured() {
		labels[testOwnerLabel] = testOwnerValue
	}
	aServiceAccount := corev1.ServiceAccount{
		TypeMeta: v1.TypeMeta{
			Kind:       "ServiceAccount",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      ConsumerSaName,
			Namespace: ConsumerNamespace,
			Labels:    labels,
		},
	}

	_, err := client.Client.ServiceAccounts(ConsumerNamespace).Create(context.TODO(), &aServiceAccount, v1.CreateOptions{})
	return err
}

func CreateConsumerService() error {
	labels := map[string]string{"name": ConsumerServiceName}
	selector := map[string]string{"app.kubernetes.io/name": "consumer"}
	if Secured() {
		labels[testOwnerLabel] = testOwnerValue
		// In secured mode (shared namespace), include the test-owner
		// label in the selector so the Service only targets the test
		// consumer pod, not an unrelated pod with the same app label.
		selector[testOwnerLabel] = testOwnerValue
	}
	aService := corev1.Service{
		TypeMeta: v1.TypeMeta{
			Kind:       "Service",
			APIVersion: "v1",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      ConsumerServiceName,
			Namespace: ConsumerNamespace,
			Labels:    labels,
		},
		Spec: corev1.ServiceSpec{
			Ports:    []corev1.ServicePort{{Name: "sub-port", Port: 9043}},
			Selector: selector,
			Type:     corev1.ServiceTypeClusterIP,
		},
	}
	// Create the new service
	_, err := client.Client.Services(ConsumerNamespace).Create(context.TODO(), &aService, v1.CreateOptions{})
	return err
}

// DeleteConsumerNamespace removes the consumer namespace. In secured
// mode, if the namespace was not created by the test (securedNsUID is
// empty), only test-labelled resources are deleted. If the test owns
// the namespace, it is deleted with a UID precondition. After cleanup
// the namespace is reset to the plaintext default.
func DeleteConsumerNamespace() error {
	defer func() {
		ConsumerNamespace = ConsumerNamespacePlaintext
		securedNsUID = ""
	}()

	if err := checkConsumerNamespace(); err != nil {
		return err
	}
	// Use a direct GET instead of IsPresent so non-NotFound errors
	// (e.g. network failures) are surfaced rather than silently
	// treated as "namespace absent".
	_, getErr := testclient.Client.CoreV1().Namespaces().Get(
		context.TODO(), ConsumerNamespace, metav1.GetOptions{})
	if kerrors.IsNotFound(getErr) {
		return nil
	}
	if getErr != nil {
		return fmt.Errorf("check namespace %s: %w", ConsumerNamespace, getErr)
	}
	if Secured() && securedNsUID == "" {
		// Shared namespace: remove only test-labelled resources.
		if errs := deleteTestOwnedResources(ConsumerNamespace); len(errs) > 0 {
			return fmt.Errorf("cleanup test-owned resources: %v", errs)
		}
		return nil
	}
	// When the test owns the namespace, delete with a UID precondition
	// to avoid removing a namespace recreated by another component.
	delOpts := metav1.DeleteOptions{}
	if securedNsUID != "" {
		uid := securedNsUID
		delOpts.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	err := testclient.Client.CoreV1().Namespaces().Delete(
		context.TODO(), ConsumerNamespace, delOpts)
	if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
		// UID mismatch (replacement namespace) or already gone — not ours.
		logrus.Infof("Namespace %s is not ours (UID conflict or gone); skipping delete", ConsumerNamespace)
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not delete namespace=%s: %w", ConsumerNamespace, err)
	}
	// Return the timeout as an error so callers know cleanup is incomplete.
	if waitErr := namespaces.WaitForDeletion(client.Client, ConsumerNamespace, sidecarNamespaceDeleteTimeout); waitErr != nil {
		return fmt.Errorf("namespace %s deletion timeout: %w", ConsumerNamespace, waitErr)
	}
	return nil
}

// testOwnerLabel is applied to every resource the conformance test
// creates in a potentially shared namespace (e.g. cloud-events).
// Cleanup deletes only resources carrying this label.
const testOwnerLabel = "ptp-operator.test/owner"
const testOwnerValue = "conformance"

// uidDeleteOpts returns DeleteOptions with a UID precondition so a
// replacement object (different UID, same name) is not accidentally
// deleted.
func uidDeleteOpts(uid types.UID) metav1.DeleteOptions {
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}
}

// collectDeleteErr adds err to errs unless it is NotFound or Conflict
// (replacement in place — leave it).
func collectDeleteErr(errs *[]error, err error) {
	if err != nil && !kerrors.IsNotFound(err) && !kerrors.IsConflict(err) {
		*errs = append(*errs, err)
	}
}

// deleteTestOwnedPods deletes only pods carrying the testOwnerLabel,
// using per-object UID preconditions from the list result. Returns
// errors and the names of pods that were targeted for deletion.
func deleteTestOwnedPods(ns string) (deletedNames []string, errs []error) {
	ctx := context.TODO()
	sel := testOwnerLabel + "=" + testOwnerValue
	opts := metav1.ListOptions{LabelSelector: sel}
	if podList, err := testclient.Client.CoreV1().Pods(ns).List(ctx, opts); err != nil {
		if !kerrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	} else {
		for i := range podList.Items {
			collectDeleteErr(&errs, testclient.Client.CoreV1().Pods(ns).Delete(ctx, podList.Items[i].Name, uidDeleteOpts(podList.Items[i].UID)))
			deletedNames = append(deletedNames, podList.Items[i].Name)
		}
	}
	return deletedNames, errs
}

// deleteTestOwnedNonPods deletes services, SAs, secrets and configmaps
// carrying the testOwnerLabel (but NOT pods). Uses the global test client.
func deleteTestOwnedNonPods(ns string) []error {
	return deleteTestOwnedNonPodsWithClient(testclient.Client, ns)
}

// deleteTestOwnedNonPodsWithClient is the injectable version of
// deleteTestOwnedNonPods. Tests inject a fake.NewSimpleClientset.
func deleteTestOwnedNonPodsWithClient(cs kubernetes.Interface, ns string) []error {
	ctx := context.TODO()
	sel := testOwnerLabel + "=" + testOwnerValue
	opts := metav1.ListOptions{LabelSelector: sel}
	var errs []error
	collectList := func(err error) {
		if err != nil && !kerrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	if svcs, err := cs.CoreV1().Services(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range svcs.Items {
			collectDeleteErr(&errs, cs.CoreV1().Services(ns).Delete(ctx, svcs.Items[i].Name, uidDeleteOpts(svcs.Items[i].UID)))
		}
	}
	if sas, err := cs.CoreV1().ServiceAccounts(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range sas.Items {
			collectDeleteErr(&errs, cs.CoreV1().ServiceAccounts(ns).Delete(ctx, sas.Items[i].Name, uidDeleteOpts(sas.Items[i].UID)))
		}
	}
	if secrets, err := cs.CoreV1().Secrets(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range secrets.Items {
			collectDeleteErr(&errs, cs.CoreV1().Secrets(ns).Delete(ctx, secrets.Items[i].Name, uidDeleteOpts(secrets.Items[i].UID)))
		}
	}
	if cms, err := cs.CoreV1().ConfigMaps(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range cms.Items {
			collectDeleteErr(&errs, cs.CoreV1().ConfigMaps(ns).Delete(ctx, cms.Items[i].Name, uidDeleteOpts(cms.Items[i].UID)))
		}
	}
	return errs
}

// deleteTestOwnedResources removes pods, services, service accounts,
// secrets and configmaps carrying the testOwnerLabel in the given
// namespace. Returns aggregated list/delete errors (NotFound ignored).
func deleteTestOwnedResources(ns string) []error {
	ctx := context.TODO()
	sel := testOwnerLabel + "=" + testOwnerValue
	opts := metav1.ListOptions{LabelSelector: sel}
	var errs []error

	collectList := func(err error) {
		if err != nil && !kerrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}

	if pods, err := client.Client.CoreV1().Pods(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range pods.Items {
			collectDeleteErr(&errs, client.Client.CoreV1().Pods(ns).Delete(ctx, pods.Items[i].Name, uidDeleteOpts(pods.Items[i].UID)))
		}
	}
	if svcs, err := client.Client.CoreV1().Services(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range svcs.Items {
			collectDeleteErr(&errs, client.Client.CoreV1().Services(ns).Delete(ctx, svcs.Items[i].Name, uidDeleteOpts(svcs.Items[i].UID)))
		}
	}
	if sas, err := client.Client.CoreV1().ServiceAccounts(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range sas.Items {
			collectDeleteErr(&errs, client.Client.CoreV1().ServiceAccounts(ns).Delete(ctx, sas.Items[i].Name, uidDeleteOpts(sas.Items[i].UID)))
		}
	}
	if secrets, err := client.Client.CoreV1().Secrets(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range secrets.Items {
			collectDeleteErr(&errs, client.Client.CoreV1().Secrets(ns).Delete(ctx, secrets.Items[i].Name, uidDeleteOpts(secrets.Items[i].UID)))
		}
	}
	if cms, err := client.Client.CoreV1().ConfigMaps(ns).List(ctx, opts); err != nil {
		collectList(err)
	} else {
		for i := range cms.Items {
			collectDeleteErr(&errs, client.Client.CoreV1().ConfigMaps(ns).Delete(ctx, cms.Items[i].Name, uidDeleteOpts(cms.Items[i].UID)))
		}
	}
	return errs
}

const DeleteBackground = "deleteBackground"
const DeleteForeground = "deleteForeground"

// gets the cloud-event-proxy sidecar image from the ptp-operator pods
func GetCloudEventProxyImageFromPod() (image string, err error) {
	ptpPods, err := client.Client.CoreV1().Pods(pkg.PtpLinuxDaemonNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=linuxptp-daemon"})
	if err != nil {
		return image, fmt.Errorf("could not get list of linux-ptp-daemon pods, err=%s", err)
	}
	for podIndex := range ptpPods.Items {
		for _, c := range ptpPods.Items[podIndex].Spec.Containers {
			if strings.Contains(c.Name, "cloud-event-proxy") {
				return c.Image, nil
			}

		}
	}
	return image, fmt.Errorf("could find a cloud-event-proxy sidecar in ptp-daemon pods, cannot get cloud-event-proxy image")
}

// MonitorPodLogsRegex follows the consumer log and publishes "received event"
// lines to the PubSub as they arrive. The context controls both stream setup
// and the lifetime of the request.
func MonitorPodLogsRegex(ctx context.Context) (term chan bool, err error) {
	count := int64(0)
	opts := corev1.PodLogOptions{Container: ConsumerContainerName, Follow: true, TailLines: &count}
	term, start, err := preparePodLogsRegexMonitor(ctx, opts, time.Time{})
	if err != nil {
		return nil, err
	}
	close(start)
	return term, nil
}

// MonitorPodLogsRegexSince opens a follow stream that replays from since. It
// returns a start channel; the caller should publish the seed first and then
// close start. That keeps the seed from being published after a newer live
// event while the stream still covers one continuous log range.
func MonitorPodLogsRegexSince(ctx context.Context, since time.Time) (term chan bool, start chan struct{}, err error) {
	sinceMeta := metav1.NewTime(since)
	opts := corev1.PodLogOptions{Container: ConsumerContainerName, Follow: true, SinceTime: &sinceMeta}
	return preparePodLogsRegexMonitor(ctx, opts, since)
}

func preparePodLogsRegexMonitor(ctx context.Context, opts corev1.PodLogOptions, minEventTime time.Time) (term chan bool, start chan struct{}, err error) {
	namespace := ConsumerNamespace
	podName := ConsumerPodName
	// The event-consumer binary (redhat-cne/event-consumer) logs
	// "received event <id>: <json>", while the old cloud-event-proxy
	// examples/consumer logged "received event <json>". Match both.
	regex := `received event (?:\S+: )?({.*})`
	podLogRequest := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &opts)
	stream, err := podLogRequest.Stream(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("could not retrieve log in ns=%s pod=%s: %w", namespace, podName, err)
	}
	term = make(chan bool)
	start = make(chan struct{})
	go func() {
		defer stream.Close()
		<-start
		scanner := bufio.NewScanner(stream)
		for scanner.Scan() {

			select {
			case <-term:
				logrus.Infof("received term signal, exiting MonitorPodLogsRegex")
				return

			default:
				line := scanner.Text()
				logrus.Trace(line)

				r := regexp.MustCompile(regex)
				matches := r.FindAllStringSubmatch(line, -1)
				if len(matches) > 0 {
					aStoredEvent, eType, err := createStoredEvent([]byte(matches[0][1]))
					if err == nil {
						// SinceTime drops fractional seconds, so a replayed line can
						// predate the seed. Drop those events before publishing; the
						// seed itself was already published by the caller.
						stale := false
						if ts, ok := EventTime(aStoredEvent); ok && ts.Before(minEventTime) {
							stale = true
						}
						if !stale {
							PubSub.Publish(eType, aStoredEvent)
						}
					} else {
						logrus.Infof("received error in  MonitorPodLogsRegex %s", err)
					}
				}
			}
		}
		// Check for any scanner errors
		if err := scanner.Err(); err != nil {
			logrus.Errorf("Error reading input:%s", err)
		}
	}()

	return term, start, nil
}

// consumerPushedEventMarker is the log line the consumer app writes for each
// event pushed to it by the publisher (see the regex used in MonitorPodLogsRegex).
const consumerPushedEventMarker = "received event"

// ConsumerPushedEventCount returns how many pushed-event ("received event")
// entries are currently in the subscribed consumer's log, optionally limited to
// entries at/after since (pass the zero time to count the whole log).
//
// It is used to take a baseline before a cloud-event-proxy restart and then
// detect newly delivered pushes afterwards via a count delta. Comparing a
// before/after count from the same log stream is immune to clock skew between
// the test runner and the node, unlike a timestamp-boundary check.
func ConsumerPushedEventCount(since time.Time) (int, error) {
	return pods.CountPodLogMatchesSince(
		ConsumerNamespace, ConsumerPodName, ConsumerContainerName,
		consumerPushedEventMarker, true /*isLiteralText*/, since)
}

// PushInitialEvent scans consumer logs for a single event type's CurrentState
// and publishes it to PubSub. For multiple topics, prefer PushInitialEvents.
func PushInitialEvent(eventType string, timeout time.Duration) error {
	missing, err := PushInitialEvents([]string{eventType}, timeout)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("timed out waiting for initial event %s", eventType)
	}
	return nil
}

// ConsumerExists reports whether the event consumer pod is present. Tests use
// it to distinguish a missing fixture from a missing event source.
func ConsumerExists() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := testclient.Client.CoreV1().Pods(ConsumerNamespace).Get(
		ctx, ConsumerPodName, metav1.GetOptions{})
	return err == nil
}

// ParseCurrentStateResponse parses a curl response containing a JSON body
// followed by an HTTP status code on the last line (from curl -w '\n%{http_code}').
// Returns the HTTP status and the event type from the cloud event JSON body.
// Rejects input that does not contain a valid CurrentState JSON response.
func ParseCurrentStateResponse(output string) (httpStatus int, eventType string, err error) {
	output = strings.TrimSpace(output)
	if output == "" {
		return 0, "", fmt.Errorf("empty response")
	}
	lines := strings.Split(output, "\n")
	statusLine := strings.TrimSpace(lines[len(lines)-1])
	status, parseErr := strconv.Atoi(statusLine)
	if parseErr != nil {
		return 0, "", fmt.Errorf("could not parse HTTP status from last line %q: %w", statusLine, parseErr)
	}
	body := strings.TrimSpace(strings.Join(lines[:len(lines)-1], "\n"))
	if body == "" {
		return status, "", nil
	}
	var event struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	}
	if jsonErr := json.Unmarshal([]byte(body), &event); jsonErr != nil {
		return status, "", fmt.Errorf("response is not valid JSON: %w", jsonErr)
	}
	return status, event.Type, nil
}

// VerifyCurrentStateGET performs an actual HTTPS GET of the publisher's
// CurrentState endpoint for the given resource path and expected event type.
// It creates a short-lived probe pod (like probePublisherMTLS) with the
// consumer's client cert/key, CA, and SA token — proving the authenticated
// consumer-to-publisher CurrentState GET path works independently of push
// delivery. The probe pod uses the cloud-event-proxy image which has curl.
// BuildCurrentStateProbePod returns the pod spec for the currentstate-probe.
func BuildCurrentStateProbePod(ns, image string) *corev1.Pod {
	tokenExpiry := int64(600)
	rootUser := pointer.Int64(0)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "currentstate-probe",
			Namespace: ns,
			Labels:    map[string]string{testOwnerLabel: testOwnerValue},
		},
		Spec: corev1.PodSpec{
			ServiceAccountName:            ConsumerSaName,
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: pointer.Int64(0),
			Volumes: []corev1.Volume{
				{Name: "client-certs", VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: consumerClientCertsSecret}}},
				{Name: "ca-bundle", VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: consumerCABundleSecret}}},
				{Name: "event-api-token", VolumeSource: corev1.VolumeSource{
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{
							ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
								Audience:          "https://kubernetes.default.svc",
								ExpirationSeconds: &tokenExpiry,
								Path:              "token",
							},
						}},
					}}},
			},
			Containers: []corev1.Container{{
				Name:    "probe",
				Image:   image,
				Command: []string{"sleep", "120"},
				SecurityContext: &corev1.SecurityContext{
					Privileged: pointer.Bool(true),
					RunAsUser:  rootUser,
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "client-certs", MountPath: "/certs/client", ReadOnly: true},
					{Name: "ca-bundle", MountPath: "/certs/ca", ReadOnly: true},
					{Name: "event-api-token", MountPath: "/var/run/event-api-token", ReadOnly: true},
				},
			}},
		},
	}
}

func VerifyCurrentStateGET(publisherPod *corev1.Pod, resourcePath, expectedEventType string) (returnErr error) {
	csURL := fmt.Sprintf("https://%s/api/ocloudNotifications/v2/%s/CurrentState",
		PublisherServiceHost(publisherPod.Spec.NodeName),
		strings.TrimPrefix(resourcePath, "/"))

	// Reuse the cloud-event-proxy image (has curl) from an existing daemon pod.
	probeImage, imgErr := GetCloudEventProxyImageFromPod()
	if imgErr != nil {
		return fmt.Errorf("get image for CurrentState probe: %w", imgErr)
	}

	const csProbePod = "currentstate-probe"
	probePod := BuildCurrentStateProbePod(ConsumerNamespace, probeImage)

	ctx := context.TODO()
	podInstance, createErr := testclient.Client.CoreV1().Pods(ConsumerNamespace).Create(ctx, probePod, metav1.CreateOptions{})
	if createErr != nil {
		return fmt.Errorf("create CurrentState probe pod: %w", createErr)
	}
	probeUID := podInstance.UID
	defer func() {
		delOpts := ProbeDeleteOptions(probeUID)
		if delErr := testclient.Client.CoreV1().Pods(ConsumerNamespace).Delete(ctx, csProbePod, delOpts); delErr != nil && !kerrors.IsNotFound(delErr) && !kerrors.IsConflict(delErr) {
			returnErr = errors.Join(returnErr, fmt.Errorf("delete currentstate-probe pod: %w", delErr))
		}
		if waitErr := waitForPodGoneByUID(ConsumerNamespace, csProbePod, probeUID, ProbeTerminationTimeout); waitErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("wait for currentstate-probe termination: %w", waitErr))
			activeFixture.pendingProbes = append(activeFixture.pendingProbes, pendingProbe{name: csProbePod, uid: probeUID})
		}
	}()

	if err := pods.WaitForCondition(testclient.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 2*time.Minute); err != nil {
		return fmt.Errorf("CurrentState probe pod not ready: %w", err)
	}

	curlCmd := []string{"sh", "-c",
		"curl -sS --max-time 10" +
			" --cert /certs/client/tls.crt" +
			" --key /certs/client/tls.key" +
			" --cacert /certs/ca/ca-bundle.crt" +
			" -H \"Authorization: Bearer $(cat /var/run/event-api-token/token)\"" +
			" -w '\\n%{http_code}'" +
			" " + csURL}

	execCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	buf, stderr, err := pods.ExecCommandCtx(execCtx, testclient.Client, false, podInstance, "probe", curlCmd)
	if err != nil {
		return fmt.Errorf("CurrentState GET exec failed: %w (stderr: %s)", err, stderr.String())
	}

	status, eventType, parseErr := ParseCurrentStateResponse(buf.String())
	if parseErr != nil {
		return fmt.Errorf("CurrentState response parse error: %w (raw: %s)", parseErr, buf.String())
	}
	if status != 200 {
		return fmt.Errorf("CurrentState GET returned HTTP %d, expected 200 (body: %s)", status, buf.String())
	}
	if eventType == "" {
		return fmt.Errorf("CurrentState response has no event type (body: %s)", buf.String())
	}
	if expectedEventType != "" && eventType != expectedEventType {
		return fmt.Errorf("CurrentState event type %q does not match expected %q", eventType, expectedEventType)
	}
	logrus.Infof("CurrentState GET succeeded: HTTP %d, type=%s", status, eventType)
	return nil
}

// RegisterPendingProbe registers a probe pod whose termination wait
// failed so the fixture cleanup waits for it before releasing deps.
// Called from test specs (different package) that can't access activeFixture.
func RegisterPendingProbe(name string, uid types.UID) {
	if activeFixture != nil {
		activeFixture.pendingProbes = append(activeFixture.pendingProbes, pendingProbe{name: name, uid: uid})
	}
}

// CleanupProbePod deletes the probe pod with UID precondition +
// GracePeriodSeconds=0, waits for termination, and registers a pending
// probe on failure. This is the production cleanup path used by the
// credential-probe DeferCleanup in ptp.go.
func CleanupProbePod(cs kubernetes.Interface, ns, name string, uid types.UID, timeout time.Duration) error {
	delOpts := ProbeDeleteOptions(uid)
	delErr := cs.CoreV1().Pods(ns).Delete(context.TODO(), name, delOpts)
	if delErr != nil && !kerrors.IsNotFound(delErr) {
		RegisterPendingProbe(name, uid)
		return fmt.Errorf("delete probe pod %s (UID %s): %w", name, uid, delErr)
	}
	waitErr := waitForPodGoneByUIDWithClient(cs, ns, name, uid, timeout)
	if waitErr != nil {
		RegisterPendingProbe(name, uid)
		return fmt.Errorf("probe pod %s (UID %s) termination timeout: %w", name, uid, waitErr)
	}
	return nil
}

// ConsumerIsTestOwned reports whether the consumer pod exists in the
// expected namespace and carries the test-owner label. Used to verify
// ownership before reusing a pre-existing consumer in secured mode.
func ConsumerIsTestOwned() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pod, err := testclient.Client.CoreV1().Pods(ConsumerNamespace).Get(
		ctx, ConsumerPodName, metav1.GetOptions{})
	if err != nil {
		return false
	}
	return ConsumerNamespace == SecuredConsumerNamespace &&
		pod.Labels[testOwnerLabel] == testOwnerValue
}

// LatestInitialEvent returns the newest CurrentState event of the given type
// found in the consumer log tail, polling until it appears or timeout expires.
// It does not publish the event.
func LatestInitialEvent(eventType string, timeout time.Duration) (exports.StoredEvent, error) {
	namespace := ConsumerNamespace
	podName := ConsumerPodName
	containerName := ConsumerContainerName
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	tailLines := int64(5000)
	opts := corev1.PodLogOptions{Container: containerName, TailLines: &tailLines}
	r := regexp.MustCompile(`(?:Got CurrentState: |received event (?:\S+: )?)({.*})`)

	for {
		latest, found, err := latestEventFromLogs(ctx, namespace, podName, &opts, r, eventType)
		if err != nil {
			// A missing fixture does not resolve by waiting; report it directly.
			return exports.StoredEvent{}, err
		}
		if found {
			return latest, nil
		}
		select {
		case <-ctx.Done():
			return exports.StoredEvent{}, fmt.Errorf("no %s event found in the last %d consumer log lines within %s", eventType, tailLines, timeout)
		case <-time.After(time.Second):
		}
	}
}

// PushLatestInitialEvent publishes the newest CurrentState event of the given
// type found in the consumer log tail, polling until it appears or timeout
// expires. PushInitialEvent publishes the first matching replayed line, which
// can be an older state that happens to match while the consumer currently
// reports a different value; selecting the newest match avoids accepting that
// stale value for a current-state check.
func PushLatestInitialEvent(eventType string, timeout time.Duration) error {
	latest, err := LatestInitialEvent(eventType, timeout)
	if err != nil {
		return err
	}
	PubSub.Publish(eventType, latest)
	return nil
}

// EventTime returns the timestamp carried by a stored event.
func EventTime(ev exports.StoredEvent) (time.Time, bool) {
	switch t := ev[exports.EventTimeStamp].(type) {
	case time.Time:
		return t, !t.IsZero()
	case *time.Time:
		if t != nil && !t.IsZero() {
			return *t, true
		}
	case *sdktypes.Timestamp:
		// API v1 stores the timestamp as the SDK type.
		if t != nil && !t.Time.IsZero() {
			return t.Time, true
		}
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, t); err == nil {
				return parsed, true
			}
		}
	}
	return time.Time{}, false
}

// ConsumerHasEvent reports whether the consumer has logged an event of the
// given type in its current log tail, polling until timeout. It does not
// publish anything, so it is safe to use as a pure availability check.
func ConsumerHasEvent(eventType string, timeout time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tailLines := int64(5000)
	opts := corev1.PodLogOptions{Container: ConsumerContainerName, TailLines: &tailLines}
	r := regexp.MustCompile(`(?:Got CurrentState: |received event (?:\S+: )?)({.*})`)
	for {
		_, found, err := latestEventFromLogs(ctx, ConsumerNamespace, ConsumerPodName, &opts, r, eventType)
		if err != nil {
			// A read that is still pending when the availability window expires
			// means "not seen", not a hard failure; keep real errors otherwise.
			if ctx.Err() != nil {
				return false, nil
			}
			return false, err
		}
		if found {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(time.Second):
		}
	}
}

// latestEventFromLogs returns the newest event of eventType in one snapshot of
// the consumer log tail.
func latestEventFromLogs(ctx context.Context, namespace, podName string, opts *corev1.PodLogOptions,
	r *regexp.Regexp, eventType string) (exports.StoredEvent, bool, error) {
	stream, err := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, opts).Stream(ctx)
	if err != nil {
		return exports.StoredEvent{}, false,
			fmt.Errorf("could not retrieve log in ns=%s pod=%s, err=%s", namespace, podName, err)
	}
	defer stream.Close()

	var latest exports.StoredEvent
	found := false
	scanner := bufio.NewScanner(stream)
	for scanner.Scan() {
		for _, match := range r.FindAllStringSubmatch(scanner.Text(), -1) {
			aStoredEvent, eType, parseErr := createStoredEvent([]byte(match[1]))
			if parseErr != nil {
				continue
			}
			if eType == eventType {
				latest = aStoredEvent
				found = true
			}
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return exports.StoredEvent{}, false,
			fmt.Errorf("error reading logs in ns=%s pod=%s: %s", namespace, podName, scanErr)
	}
	return latest, found, nil
}

// PushInitialEvents scans consumer logs with a single log stream and publishes
// CurrentState events for all requested topics. Returns the list of topics
// that were not found before the timeout.
func PushInitialEvents(eventTypes []string, timeout time.Duration) (missing []string, err error) {
	namespace := ConsumerNamespace
	podName := ConsumerPodName
	containerName := ConsumerContainerName
	regex := `(?:Got CurrentState: |received event (?:\S+: )?)({.*})`

	pending := make(map[string]bool, len(eventTypes))
	for _, t := range eventTypes {
		pending[t] = true
	}

	logrus.Infof("PushInitialEvents: starting log scan for pod %s/%s, waiting for events: %v, timeout: %v",
		namespace, podName, eventTypes, timeout)
	logrus.Infof("PushInitialEvents: searching for pattern: %s", regex)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Check pod status before attempting to read logs
	pod, podErr := testclient.Client.Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if podErr != nil {
		logrus.Errorf("PushInitialEvents: failed to get pod status: %v", podErr)
		return nil, fmt.Errorf("could not get pod status in ns=%s pod=%s, err=%s", namespace, podName, podErr)
	}
	logrus.Infof("PushInitialEvents: pod status is %s, phase: %s, ready: %v",
		podName, pod.Status.Phase, pod.Status.Conditions)

	// Replay the tail of the consumer log instead of only following new lines.
	// The consumer emits "Got CurrentState" while it initializes and
	// "received event" for pushed events; both happen before this stream is
	// opened. With TailLines=0 those lines are missed and the function can only
	// succeed if the consumer re-queries CurrentState within the timeout, which
	// it usually does not.
	initialReplayLines := int64(200)
	podLogOptions := corev1.PodLogOptions{Container: containerName, Follow: true, TailLines: &initialReplayLines}
	logrus.Infof("PushInitialEvents: opening log stream for %s/%s container %s (last %d lines, then follow)",
		namespace, podName, containerName, initialReplayLines)
	podLogRequest := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &podLogOptions)
	stream, err := podLogRequest.Stream(ctx)
	if err != nil {
		logrus.Errorf("PushInitialEvents: failed to open log stream: %v", err)
		return nil, fmt.Errorf("could not retrieve log in ns=%s pod=%s, err=%s", namespace, podName, err)
	}
	defer stream.Close()

	// Capture initial pod logs for diagnostic baseline. Follow stream is already open,
	// so events emitted during this read remain available to the scanner below.
	logrus.Infof("PushInitialEvents: Capturing initial pod logs for diagnostic baseline...")
	initialTailLines := int64(30)
	initialLogOpts := corev1.PodLogOptions{
		Container: containerName,
		TailLines: &initialTailLines,
	}
	initialReq := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &initialLogOpts)
	initialStream, initErr := initialReq.Stream(ctx)
	if initErr == nil {
		defer initialStream.Close()
		initialScanner := bufio.NewScanner(initialStream)
		var initialLogLines []string
		for initialScanner.Scan() {
			initialLogLines = append(initialLogLines, initialScanner.Text())
		}
		logrus.Infof("PushInitialEvents: Consumer pod initial logs (last %d lines):\n%s",
			len(initialLogLines), strings.Join(initialLogLines, "\n"))
	} else {
		logrus.Warnf("PushInitialEvents: Could not capture initial logs: %v", initErr)
	}

	r := regexp.MustCompile(regex)
	scanner := bufio.NewScanner(stream)
	lineCount := 0
	startTime := time.Now()
	lastProgressLog := time.Now()

	for scanner.Scan() {
		line := scanner.Text()
		lineCount++
		logrus.Trace(line)

		// Log progress every 10 lines or 2 seconds
		if lineCount%10 == 0 || time.Since(lastProgressLog) > 2*time.Second {
			logrus.Infof("PushInitialEvents: Progress - scanned %d lines in %.2fs, still waiting for: %v",
				lineCount, time.Since(startTime).Seconds(), slices.Collect(maps.Keys(pending)))
			lastProgressLog = time.Now()
		}

		// Log sample lines to understand what we're seeing
		if lineCount <= 5 || lineCount%50 == 0 {
			logrus.Debugf("PushInitialEvents: [Line %d] %s", lineCount, line)
		}

		matches := r.FindAllStringSubmatch(line, -1)
		if len(matches) > 0 {
			aStoredEvent, eType, err := createStoredEvent([]byte(matches[0][1]))
			if err != nil {
				logrus.Warnf("PushInitialEvents: failed to parse event: %v", err)
				continue
			}
			if pending[eType] {
				logrus.Infof("PushInitialEvents: found event type %s, publishing it", eType)
				PubSub.Publish(eType, aStoredEvent)
				delete(pending, eType)
				if len(pending) == 0 {
					logrus.Infof("PushInitialEvents: all requested events found in %.2fs after scanning %d lines",
						time.Since(startTime).Seconds(), lineCount)
					return nil, nil
				}
			}
		}
	}

	// Distinguish between timeout and actual scanner error
	scanErr := scanner.Err()
	if ctx.Err() != nil {
		scanErr = ctx.Err()
	}
	if scanErr != nil {
		if scanErr == context.DeadlineExceeded {
			logrus.Errorf("PushInitialEvents: TIMEOUT after %.2fs, scanned %d lines, still missing: %v",
				time.Since(startTime).Seconds(), lineCount, slices.Collect(maps.Keys(pending)))

			// CRITICAL DIAGNOSTICS: Dump recent consumer pod logs to understand what happened
			logrus.Errorf("PushInitialEvents: Dumping recent consumer pod logs for timeout analysis...")
			dumpTailLines := int64(100)
			dumpLogOpts := corev1.PodLogOptions{
				Container: containerName,
				TailLines: &dumpTailLines,
			}
			dumpReq := testclient.Client.CoreV1().Pods(namespace).GetLogs(podName, &dumpLogOpts)
			dumpCtx, dumpCancel := context.WithTimeout(context.Background(), 10*time.Second)
			dumpStream, dumpErr := dumpReq.Stream(dumpCtx)
			if dumpErr == nil {
				dumpScanner := bufio.NewScanner(dumpStream)
				var dumpLogLines []string
				for dumpScanner.Scan() {
					dumpLogLines = append(dumpLogLines, dumpScanner.Text())
				}
				logrus.Errorf("PushInitialEvents: Last %d lines of consumer pod logs:\n%s",
					len(dumpLogLines), strings.Join(dumpLogLines, "\n"))
			} else {
				logrus.Errorf("PushInitialEvents: Could not dump logs on timeout: %v", dumpErr)
			}
			if dumpStream != nil {
				dumpStream.Close()
			}
			dumpCancel()

			// Check pod for crash/restart indicators
			logrus.Errorf("PushInitialEvents: Checking pod for crash/restart indicators...")
			statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
			currentPod, statusErr := testclient.Client.Pods(namespace).Get(statusCtx, podName, metav1.GetOptions{})
			statusCancel()
			if statusErr != nil {
				logrus.Errorf("PushInitialEvents: could not refresh pod status: %v", statusErr)
			} else {
				for _, cs := range currentPod.Status.ContainerStatuses {
					if cs.Name == containerName {
						logrus.Errorf("PushInitialEvents: Container %s - restarts=%d, ready=%v, terminated=%v",
							cs.Name, cs.RestartCount, cs.Ready, cs.State.Terminated != nil)
						if cs.State.Terminated != nil {
							logrus.Errorf("PushInitialEvents: Container terminated: reason=%s, message=%s",
								cs.State.Terminated.Reason, cs.State.Terminated.Message)
						}
					}
				}
			}
		} else {
			logrus.Errorf("PushInitialEvents: scanner error after %.2fs and %d lines: %v",
				time.Since(startTime).Seconds(), lineCount, scanErr)
		}
		return nil, fmt.Errorf("error reading logs in ns=%s pod=%s: %s", namespace, podName, scanErr)
	}

	logrus.Warnf("PushInitialEvents: log stream ended without finding all events. Total lines scanned: %d, time elapsed: %.2fs, missing: %v",
		lineCount, time.Since(startTime).Seconds(), slices.Collect(maps.Keys(pending)))
	for t := range pending {
		missing = append(missing, t)
	}
	return missing, nil
}

// compositeEventKey builds a unique map key from ResourceAddress and DataType.
// This avoids collisions when multiple values share the same ResourceAddress
// (e.g., OsClockSyncStateChange has both "notification" and "metric" for
// the same CLOCK_REALTIME resource) or the same DataType (e.g., future BC
// clock class events with metrics for different ptp4l instances).
func compositeEventKey(resource, dataType string) string {
	if resource == "" {
		return dataType
	}
	return resource + "/" + dataType
}

// ValueByDataType finds the first value in a StoredEventValues map whose key
// ends with "/{dataType}" or equals dataType exactly (for legacy events with
// empty ResourceAddress).
func ValueByDataType(values exports.StoredEventValues, dataType string) (interface{}, bool) {
	suffix := "/" + dataType
	for key, val := range values {
		if strings.HasSuffix(key, suffix) || key == dataType {
			return val, true
		}
	}
	return nil, false
}

func ValueByInterfaceAndDataType(values exports.StoredEventValues, iface, dataType string) (interface{}, bool) {
	ifaceSegment := "/" + iface + "/"
	suffix := "/" + dataType
	for key, val := range values {
		if strings.Contains(key, ifaceSegment) && strings.HasSuffix(key, suffix) {
			return val, true
		}
	}
	return nil, false
}

func createStoredEvent(data []byte) (aStoredEvent exports.StoredEvent, aType string, err error) {
	apiVersion := ptphelper.PtpEventEnabled()
	if apiVersion == 1 {
		var e cneevent.Event
		tmpData := strings.ReplaceAll(string(data), `\`, ``)
		err = json.Unmarshal([]byte(tmpData), &e)
		if err != nil {
			return aStoredEvent, aType, err
		}

		if !isEventValid(&e) {
			return aStoredEvent, aType, fmt.Errorf("parsed invalid event event=%+v", e)
		}
		logrus.Debug(e)

		latency := time.Now().UnixMilli() - e.GetTime().UnixMilli()
		// set log to Info level for performance measurement
		logrus.Debugf("Latency for the event: %d ms\n", latency)

		values := exports.StoredEventValues{}
		for _, v := range e.Data.Values {
			key := compositeEventKey(v.Resource, string(v.DataType))
			values[key] = v.Value
		}
		return exports.StoredEvent{exports.EventTimeStamp: e.Time, exports.EventType: e.Type, exports.EventSource: e.Source, exports.EventValues: values}, e.Type, nil
	}
	var e ce.Event
	tmpData := strings.ReplaceAll(string(data), `\`, ``)
	err = json.Unmarshal([]byte(tmpData), &e)
	if err != nil {
		return aStoredEvent, aType, err
	}

	if !isEventValidV2(&e) {
		return aStoredEvent, aType, fmt.Errorf("parsed invalid event event=%+v", e)
	}
	logrus.Debug(e)

	latency := time.Now().UnixMilli() - e.Context.GetTime().UnixMilli()
	// set log to Info level for performance measurement
	logrus.Debugf("Latency for the event: %d ms\n", latency)

	var d cneevent.Data
	err = json.Unmarshal(e.Data(), &d)
	if err != nil {
		logrus.Errorf("Failed to unmarshal data for v2 event: %s\n", string(e.Data()))
		return aStoredEvent, aType, err
	}
	values := exports.StoredEventValues{}
	for _, v := range d.Values {
		key := compositeEventKey(v.Resource, string(v.DataType))
		values[key] = v.Value
	}
	aType = e.Context.GetType()
	return exports.StoredEvent{exports.EventTimeStamp: e.Context.GetTime(), exports.EventType: aType, exports.EventSource: e.Context.GetSource(), exports.EventValues: values}, aType, nil
}

func isEventValid(aEvent *cneevent.Event) bool {
	if aEvent.Time == nil || aEvent.Data == nil {
		return false
	}
	return true
}

func isEventValidV2(aEvent *ce.Event) bool {
	if aEvent.Context == nil || aEvent.Context.GetTime().IsZero() || aEvent.Data() == nil {
		return false
	}
	return true
}

type Subscriptions struct {
	GNSS       <-chan exports.StoredEvent
	CLOCKCLASS <-chan exports.StoredEvent
	LOCKSTATE  <-chan exports.StoredEvent

	gID, cID, lID int
} // Subscriptions holds the channels for GNSS, CC and LS events and their IDs

// Drain removes any events currently buffered on the subscription channels so a
// subsequent wait observes only events published afterwards. Call it before
// triggering a state change to establish a fresh baseline; otherwise a
// long-lived subscription can retain stale steady-state events that falsely
// satisfy a later same-valued assertion (e.g. a recovery-to-LOCKED wait matching
// a LOCKED event emitted before the outage). It is non-blocking and safe to call
// on a zero-valued Subscriptions (nil channels are never ready, so it returns).
func (s Subscriptions) Drain() {
	for {
		select {
		case <-s.GNSS:
		case <-s.CLOCKCLASS:
		case <-s.LOCKSTATE:
		default:
			return
		}
	}
}

// SubscribeChangeEvents subscribes to GNSS/ClockClass/State change topics,
// optionally pushes initial events, and returns a cleanup() to defer.
func SubscribeToGMChangeEvents(
	buffer int,
	pushInitial bool,
	initialTTL time.Duration,
) (subs Subscriptions, cleanup func()) {
	gnssTopic := string(ptpEvent.GnssStateChange)
	ccTopic := string(ptpEvent.PtpClockClassChange)
	lsTopic := string(ptpEvent.PtpStateChange)

	gnssCh, gID := PubSub.Subscribe(gnssTopic, buffer)
	ccCh, cID := PubSub.Subscribe(ccTopic, buffer)
	lsCh, lID := PubSub.Subscribe(lsTopic, buffer)

	if pushInitial {
		missing, err := PushInitialEvents([]string{gnssTopic, ccTopic, lsTopic}, initialTTL)
		if err != nil {
			logrus.Warnf("PushInitialEvents failed: %v", err)
		} else if len(missing) > 0 {
			logrus.Warnf("PushInitialEvents: timed out waiting for topics: %v", missing)
		}
	}

	return Subscriptions{
			GNSS:       gnssCh,
			CLOCKCLASS: ccCh,
			LOCKSTATE:  lsCh,
			gID:        gID,
			cID:        cID,
			lID:        lID,
		},
		func() {
			PubSub.Unsubscribe(gnssTopic, gID)
			PubSub.Unsubscribe(ccTopic, cID)
			PubSub.Unsubscribe(lsTopic, lID)
		}
}
