package event

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/namespaces"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/pods"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/pointer"
)

// Secured reports whether the PTP event tests should exercise the
// secured (mTLS + bearer-token) event API. Set ENABLE_EVENT_AUTH=true
// to enable; unset or false preserves plaintext behaviour.
func Secured() bool {
	v, _ := strconv.ParseBool(os.Getenv("ENABLE_EVENT_AUTH"))
	return v
}

// Certificate mount paths inside the secured consumer pod. These mirror
// the layout used by the redhat-cne/event-consumer secured overlay.
const (
	consumerCACertPath     = "/etc/cloud-event-consumer/ca-bundle/ca-bundle.crt"
	consumerClientCertPath = "/etc/cloud-event-consumer/client-certs/tls.crt"
	consumerClientKeyPath  = "/etc/cloud-event-consumer/client-certs/tls.key"
	consumerServerCertPath = "/etc/cloud-event-consumer/server-certs/tls.crt"
	consumerServerKeyPath  = "/etc/cloud-event-consumer/server-certs/tls.key"
	consumerAuthConfigPath = "/etc/cloud-event-consumer/auth/config.json"
	consumerTokenPath      = "/var/run/event-api-token/token"
)

// Secret and ConfigMap names in the consumer namespace.
const (
	consumerClientCertsSecret = "consumer-client-certs"
	consumerServerCertsSecret = "consumer-server-certs"
	consumerCABundleSecret    = "server-ca-bundle"
	consumerAuthConfigCM      = "consumer-auth-config"
)

// SecuredConsumerNamespace is the namespace where the secured consumer
// is deployed. It uses "cloud-events" to match the publisher's
// allowedCallbackHosts in bindata/linuxptp/auth-config.yaml:65:
//
//	"allowedCallbackHosts": ["consumer-events-subscription-service.cloud-events.svc.cluster.local", ...]
//
// Plaintext mode uses ConsumerNamespace ("ptp-event-framework-test").
const SecuredConsumerNamespace = "cloud-events"

// securedNsUID is the UID of the cloud-events namespace when the test
// created it. A non-empty value means the test owns the namespace and
// should delete it (with a UID precondition to avoid deleting a
// namespace recreated by another component). An empty value means the
// namespace pre-existed (shared) and only test-labelled resources should
// be removed.
var securedNsUID types.UID

// pubInputState tracks whether each publisher input was Created (didn't
// exist at snapshot time) or Updated (existed, overwritten), plus the
// UID and resourceVersion of the fixture's last write. Cleanup uses
// these to delete (Created) or restore (Updated) with UID/RV
// preconditions, detecting replacements by another component.
type pubInputState struct {
	mutated      bool      // true if fixture wrote this input
	created      bool      // true if fixture Created (vs Updated) it
	lastWriteUID types.UID // UID of the object after the fixture's write
	lastWriteRV  string    // resourceVersion of the object after the write
}

// securedFixtureState holds all mutable state for a single secured
// consumer fixture lifecycle. It is allocated by DeploySecuredConsumer
// and captured by the cleanup closure, avoiding package-level state
// that leaks between consecutive fixtures.
type securedFixtureState struct {
	pubSecret     pubInputState
	pubCACM       pubInputState
	origSecret    *corev1.Secret    // snapshot of pre-existing Secret (nil if absent)
	origCACM      *corev1.ConfigMap // snapshot of pre-existing ConfigMap (nil if absent)
	pendingProbes []pendingProbe    // probe pods whose termination wait failed
	nsName        string            // consumer namespace name used by this fixture
	nsUID         types.UID         // UID if the fixture created the namespace (empty = shared)
}

// pendingProbe identifies a probe pod whose termination wait failed.
type pendingProbe struct {
	name string
	uid  types.UID
}

// ProbeTerminationTimeout is the budget for waiting for a probe pod to
// terminate. It must be strictly larger than any terminationGracePeriod
// on probe pods (which is 0) so a normal deletion never hits this.
const ProbeTerminationTimeout = 120 * time.Second

// activeFixture is the current fixture state during setup. It is set by
// DeploySecuredConsumer and cleared by cleanup. ProvisionSecuredCerts
// and probe helpers write to it. This is a transitional bridge:
// ideally each function takes *securedFixtureState directly, but that
// would change many signatures; this package-level pointer is scoped
// to a single fixture lifecycle and captured by the cleanup closure.
var activeFixture *securedFixtureState

// Resources in the publisher namespace required for mTLS callbacks.
const (
	publisherClientCertsSecret = "ptp-event-publisher-client-tls"
	publisherClientCAConfigMap = "ptp-event-publisher-client-ca"
	publisherCABundleCM        = "ptp-event-publisher-ca-bundle"
)

// consumerAuthDelegatorCRB is the ClusterRoleBinding that grants the
// consumer ServiceAccount permission to create TokenReviews via the
// system:auth-delegator ClusterRole. Without this binding the consumer
// callback middleware rejects every pushed event from the publisher
// because it cannot validate the bearer token.
// Mirrors event-consumer/manifests/auth/rbac.yaml.
const consumerAuthDelegatorCRB = "consumer-sa-auth-delegator-test"

// testPKI holds a self-signed CA for issuing test certificates.
type testPKI struct {
	caCertPEM []byte
	caKey     *ecdsa.PrivateKey
	caCert    *x509.Certificate
}

func generateTestPKI() (*testPKI, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"ptp-operator-test"}, CommonName: "ptp-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &testPKI{
		caCertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		caKey:     key,
		caCert:    cert,
	}, nil
}

func (pki *testPKI) issueCert(cn string, dnsNames []string, usage x509.ExtKeyUsage) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{Organization: []string{"ptp-operator-test"}, CommonName: cn},
		DNSNames:     dnsNames,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, pki.caCert, &key.PublicKey, pki.caKey)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

// ProvisionSecuredCerts creates the TLS Secrets and ConfigMaps required
// for a secured consumer deployment. It generates a test CA, issues
// consumer client/server certificates, provisions the publisher's
// outbound client identity, and publishes the test CA to the publisher
// namespace so the publisher can verify the consumer's callback endpoint.
//
// Call this AFTER the consumer namespace is created and BEFORE the
// secured consumer pod is started.
func ProvisionSecuredCerts(nodeNameFull string) error {
	pki, err := generateTestPKI()
	if err != nil {
		return fmt.Errorf("generate test PKI: %w", err)
	}

	// Consumer client cert (mTLS to publisher)
	clientCert, clientKey, err := pki.issueCert("consumer-client", nil, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return fmt.Errorf("issue consumer client cert: %w", err)
	}

	// Consumer server cert (HTTPS callback endpoint)
	callbackDNS := []string{
		ConsumerServiceName + "." + ConsumerNamespace + ".svc.cluster.local",
		ConsumerServiceName + "." + ConsumerNamespace + ".svc",
	}
	serverCert, serverKey, err := pki.issueCert("consumer-server", callbackDNS, x509.ExtKeyUsageServerAuth)
	if err != nil {
		return fmt.Errorf("issue consumer server cert: %w", err)
	}

	// Publisher client cert (mTLS callbacks to consumer)
	pubClientCert, pubClientKey, err := pki.issueCert("publisher-client", nil, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return fmt.Errorf("issue publisher client cert: %w", err)
	}

	// Build a merged CA bundle: publisher's Service CA + test CA.
	publisherCA, caErr := getPublisherCABundle()
	mergedBundle := make([]byte, 0, len(publisherCA)+len(pki.caCertPEM)+1)
	if caErr == nil && len(publisherCA) > 0 {
		mergedBundle = append(mergedBundle, publisherCA...)
		mergedBundle = append(mergedBundle, '\n')
	} else {
		logrus.Warnf("Could not get publisher CA bundle (%v), consumer will use test CA only", caErr)
	}
	mergedBundle = append(mergedBundle, pki.caCertPEM...)

	ctx := context.TODO()

	// --- Consumer namespace resources ---
	consumerSecrets := []struct {
		name string
		data map[string][]byte
	}{
		{consumerClientCertsSecret, map[string][]byte{"tls.crt": clientCert, "tls.key": clientKey}},
		{consumerServerCertsSecret, map[string][]byte{"tls.crt": serverCert, "tls.key": serverKey}},
		{consumerCABundleSecret, map[string][]byte{"ca-bundle.crt": mergedBundle}},
	}
	for _, s := range consumerSecrets {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      s.name,
				Namespace: ConsumerNamespace,
				Labels:    map[string]string{testOwnerLabel: testOwnerValue},
			},
			Data: s.data,
		}
		if _, err := client.Client.CoreV1().Secrets(ConsumerNamespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create consumer secret %s: %w", s.name, err)
		}
	}

	authJSON := fmt.Sprintf(`{
  "enableMTLS": true,
  "caCertPath": "%s",
  "serverCertPath": "%s",
  "serverKeyPath": "%s",
  "clientCertPath": "%s",
  "clientKeyPath": "%s",
  "enableOAuth": true,
  "useOpenShiftOAuth": true,
  "requiredAudiences": ["https://kubernetes.default.svc"],
  "serviceAccountToken": "%s"
}`, consumerCACertPath, consumerServerCertPath, consumerServerKeyPath,
		consumerClientCertPath, consumerClientKeyPath, consumerTokenPath)

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      consumerAuthConfigCM,
			Namespace: ConsumerNamespace,
			Labels:    map[string]string{testOwnerLabel: testOwnerValue},
		},
		Data: map[string]string{"config.json": authJSON},
	}
	if _, err := client.Client.CoreV1().ConfigMaps(ConsumerNamespace).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create consumer auth config: %w", err)
	}

	// --- Publisher namespace resources ---
	// Publisher client cert for outbound mTLS callbacks to consumer.
	// provision-event-certs.sh creates this Secret as kubernetes.io/tls;
	// preserve the existing type on update to avoid "field is immutable".
	pubSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      publisherClientCertsSecret,
			Namespace: ProducerNamespace,
			Labels:    map[string]string{testOwnerLabel: testOwnerValue},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{"tls.crt": pubClientCert, "tls.key": pubClientKey},
	}
	activeFixture.pubSecret = pubInputState{}
	if created, err := client.Client.CoreV1().Secrets(ProducerNamespace).Create(ctx, pubSecret, metav1.CreateOptions{}); err != nil {
		if !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("create publisher client cert: %w", err)
		}
		// AlreadyExists: GET the existing Secret and check ownership.
		existing, getErr := client.Client.CoreV1().Secrets(ProducerNamespace).Get(ctx, publisherClientCertsSecret, metav1.GetOptions{})
		if getErr != nil {
			return fmt.Errorf("get existing publisher client cert: %w", getErr)
		}
		if !IsTestOwned(existing.Labels) {
			// Pre-existing credential not owned by the test — refuse to
			// overwrite. Secured conformance requires a dedicated publisher
			// (Kind CI creates none; provision-event-certs.sh no longer
			// pre-creates them).
			return fmt.Errorf("publisher client Secret %s exists and is not test-owned; secured conformance requires a dedicated publisher (no pre-existing credentials)",
				publisherClientCertsSecret)
		}
		// Test-owned leftover from a previous run — safe to update.
		existing.Data = pubSecret.Data
		existing.Labels[testOwnerLabel] = testOwnerValue
		updated, updErr := client.Client.CoreV1().Secrets(ProducerNamespace).Update(ctx, existing, metav1.UpdateOptions{})
		if updErr != nil {
			return fmt.Errorf("update publisher client cert: %w", updErr)
		}
		activeFixture.pubSecret = pubInputState{mutated: true, created: false, lastWriteUID: updated.UID, lastWriteRV: updated.ResourceVersion}
	} else {
		activeFixture.pubSecret = pubInputState{mutated: true, created: true, lastWriteUID: created.UID, lastWriteRV: created.ResourceVersion}
	}

	// Publish the consumer test CA so the operator can fold it into the
	// publisher's trust bundle. The operator reads this as a ConfigMap
	// (see pkg/names.EventPublisherClientCAConfigMapName) with key
	// "client-ca.crt", matching the upstream event-consumer setup-secrets.sh.
	clientCACM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      publisherClientCAConfigMap,
			Namespace: ProducerNamespace,
			Labels:    map[string]string{testOwnerLabel: testOwnerValue},
		},
		Data: map[string]string{"client-ca.crt": string(pki.caCertPEM)},
	}
	activeFixture.pubCACM = pubInputState{}
	if created, err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Create(ctx, clientCACM, metav1.CreateOptions{}); err != nil {
		if !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("create publisher client CA configmap: %w", err)
		}
		// AlreadyExists: GET and check ownership.
		existingCM, getErr := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Get(ctx, publisherClientCAConfigMap, metav1.GetOptions{})
		if getErr != nil {
			return fmt.Errorf("get existing publisher client CA configmap: %w", getErr)
		}
		if !IsTestOwned(existingCM.Labels) {
			return fmt.Errorf("publisher client CA ConfigMap %s exists and is not test-owned; secured conformance requires a dedicated publisher (no pre-existing credentials)",
				publisherClientCAConfigMap)
		}
		// Test-owned leftover — safe to update.
		if existingCM.Data == nil {
			existingCM.Data = map[string]string{}
		}
		existingCM.Data["client-ca.crt"] = string(pki.caCertPEM)
		existingCM.Labels[testOwnerLabel] = testOwnerValue
		updated, updErr := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Update(ctx, existingCM, metav1.UpdateOptions{})
		if updErr != nil {
			return fmt.Errorf("update publisher client CA configmap: %w", updErr)
		}
		activeFixture.pubCACM = pubInputState{mutated: true, created: false, lastWriteUID: updated.UID, lastWriteRV: updated.ResourceVersion}
	} else {
		activeFixture.pubCACM = pubInputState{mutated: true, created: true, lastWriteUID: created.UID, lastWriteRV: created.ResourceVersion}
	}

	logrus.Info("Provisioned secured consumer certificates and publisher client identity")

	// Wait for the operator to fold the test CA into the publisher's trust
	// bundle and for cloud-event-proxy to reload it. The operator watches
	// ptp-event-publisher-client-ca (SetupWithManager line 781, 793) and
	// triggers syncEventCABundle. CEP live-reloads mounted CA files
	// (docs/secure-event-api.md:67). The kubelet ConfigMap volume sync
	// adds ~60s latency.
	if err := waitForPublisherTrust(pki.caCertPEM, nodeNameFull); err != nil {
		return fmt.Errorf("publisher did not trust consumer CA: %w", err)
	}

	return nil
}

// waitForPublisherTrust polls until the operator-owned CA bundle includes
// the test CA and the publisher's TLS handshake accepts the consumer's
// client certificate (proving the bundle was reloaded by cloud-event-proxy).
func waitForPublisherTrust(testCAPEM []byte, nodeNameFull string) error {
	ctx := context.TODO()
	testCAStr := strings.TrimSpace(string(testCAPEM))
	deadline := time.Now().Add(3 * time.Minute)

	// Phase 1: poll the operator-owned bundle ConfigMap until it contains our CA.
	logrus.Info("Waiting for operator to fold test CA into publisher trust bundle")
	bundleReady := false
	for time.Now().Before(deadline) {
		cm, err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Get(ctx, publisherCABundleCM, metav1.GetOptions{})
		if err == nil && strings.Contains(cm.Data["ca-bundle.crt"], testCAStr) {
			logrus.Info("Publisher CA bundle contains test consumer CA")
			bundleReady = true
			break
		}
		time.Sleep(5 * time.Second)
	}
	if !bundleReady {
		return fmt.Errorf("operator did not fold test CA into %s within 3 minutes; check operator reconciliation of %s",
			publisherCABundleCM, publisherClientCAConfigMap)
	}

	// Phase 2: probe the publisher's mTLS endpoint with the consumer's
	// client certificate to verify cloud-event-proxy has reloaded the
	// updated CA bundle. The kubelet ConfigMap volume sync (~60s) and
	// CEP reload happen asynchronously, so we poll with a real mTLS
	// handshake until the publisher accepts the consumer's client cert
	// or the deadline expires. The event-consumer retries failed
	// subscriptions every 30s (main.go runEventLoop), so a probe
	// before or after the consumer pod is created is acceptable.
	return probePublisherMTLS(nodeNameFull, deadline)
}

const trustProbePodName = "trust-probe"
const trustProbeContainerName = "probe"

// probePublisherMTLS creates a short-lived pod in the consumer namespace
// that mounts the same client certificate, CA bundle, and projected
// ServiceAccount token as the consumer. It curls the publisher's
// subscriptions endpoint every 5s until the TLS handshake succeeds
// (any HTTP status) or the deadline expires. The pod is deleted on
// return regardless of outcome.
// ProbeDeleteOptions returns delete options for a probe pod with
// GracePeriodSeconds=0 (immediate kill) and a UID precondition.
func ProbeDeleteOptions(uid types.UID) metav1.DeleteOptions {
	return metav1.DeleteOptions{
		Preconditions:      &metav1.Preconditions{UID: &uid},
		GracePeriodSeconds: pointer.Int64(0),
	}
}

// BuildTrustProbePod returns the pod spec for the trust-probe pod.
// The caller creates it and manages its lifecycle.
func BuildTrustProbePod(ns, image string) *corev1.Pod {
	tokenExpiry := int64(600)
	rootUser := pointer.Int64(0)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      trustProbePodName,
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
				Name:    trustProbeContainerName,
				Image:   image,
				Command: []string{"sleep", "300"},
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

func probePublisherMTLS(nodeNameFull string, deadline time.Time) (returnErr error) {
	ctx := context.TODO()

	probeImage, err := GetCloudEventProxyImageFromPod()
	if err != nil {
		return fmt.Errorf("get image for trust probe pod: %w", err)
	}

	pod := BuildTrustProbePod(ConsumerNamespace, probeImage)

	podInstance, err := client.Client.CoreV1().Pods(ConsumerNamespace).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create trust probe pod: %w", err)
	}
	probeUID := podInstance.UID
	defer func() {
		delOpts := ProbeDeleteOptions(probeUID)
		if delErr := client.Client.CoreV1().Pods(ConsumerNamespace).Delete(ctx, trustProbePodName, delOpts); delErr != nil && !kerrors.IsNotFound(delErr) && !kerrors.IsConflict(delErr) {
			returnErr = errors.Join(returnErr, fmt.Errorf("delete trust-probe pod: %w", delErr))
		}
		if waitErr := waitForPodGoneByUID(ConsumerNamespace, trustProbePodName, probeUID, ProbeTerminationTimeout); waitErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("wait for trust-probe termination: %w", waitErr))
			activeFixture.pendingProbes = append(activeFixture.pendingProbes, pendingProbe{name: trustProbePodName, uid: probeUID})
		}
	}()

	logrus.Infof("Waiting for trust probe pod %s/%s to be ready", ConsumerNamespace, trustProbePodName)
	if err := pods.WaitForCondition(client.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 2*time.Minute); err != nil {
		return fmt.Errorf("trust probe pod not ready: %w", err)
	}

	publisherURL := publisherSubscriptionsURL(nodeNameFull)
	logrus.Infof("Probing publisher mTLS endpoint: %s", publisherURL)

	var lastStderr string
	var lastExecErr error
	var lastHTTPStatus int
	for time.Now().Before(deadline) {
		cmd := trustProbeCurlCmd(publisherURL)
		stdout, stderr, execErr := pods.ExecCommand(client.Client, false, podInstance, trustProbeContainerName, cmd)
		stderrStr := stderr.String()

		if execErr == nil {
			httpStatus, parseErr := ParseProbeHTTPStatus(stdout.String())
			if parseErr == nil && httpStatus == 200 {
				logrus.Infof("Publisher mTLS probe succeeded (HTTP %d); trust bundle reloaded", httpStatus)
				return nil
			}
			// Curl ran but got a non-200 status (e.g. 401/403/503); retry.
			lastHTTPStatus = httpStatus
			logrus.Infof("Publisher mTLS probe returned HTTP %d (need 200); retrying", httpStatus)
		} else if IsTLSTrustError(stderrStr) {
			logrus.Infof("Publisher CA bundle not yet reloaded by CEP (expected): %s",
				strings.TrimSpace(stderrStr))
		} else {
			logrus.Warnf("mTLS probe error (retrying): %v (stderr: %s)",
				execErr, strings.TrimSpace(stderrStr))
		}

		lastStderr = stderrStr
		lastExecErr = execErr
		time.Sleep(5 * time.Second)
	}

	return fmt.Errorf("publisher mTLS probe timed out; publisher did not return HTTP 200 "+
		"within deadline; last HTTP status: %d, last curl stderr: %s, last error: %v",
		lastHTTPStatus, strings.TrimSpace(lastStderr), lastExecErr)
}

// publisherSubscriptionsURL returns the HTTPS URL for the publisher's
// subscriptions endpoint on the given node.
func publisherSubscriptionsURL(nodeNameFull string) string {
	nodeName := nodeNameFull
	if strings.Contains(nodeNameFull, ".") {
		nodeName = strings.SplitN(nodeNameFull, ".", 2)[0]
	}
	return fmt.Sprintf("https://ptp-event-publisher-service-%s.%s.svc.cluster.local:9043"+
		"/api/ocloudNotifications/v2/subscriptions",
		nodeName, ProducerNamespace)
}

// trustProbeCurlCmd builds a curl command that probes the publisher's
// mTLS endpoint using the consumer's client certificate, the CA bundle
// for server verification, and a projected ServiceAccount bearer token.
// ParseProbeHTTPStatus extracts the HTTP status code from curl output
// produced with -w '%{http_code}' (the last line of output).
func ParseProbeHTTPStatus(curlOutput string) (int, error) {
	s := strings.TrimSpace(curlOutput)
	if s == "" {
		return 0, fmt.Errorf("empty probe output")
	}
	lines := strings.Split(s, "\n")
	statusLine := strings.TrimSpace(lines[len(lines)-1])
	status, err := strconv.Atoi(statusLine)
	if err != nil {
		return 0, fmt.Errorf("non-numeric HTTP status %q: %w", statusLine, err)
	}
	return status, nil
}

func trustProbeCurlCmd(publisherURL string) []string {
	return []string{"sh", "-c",
		"curl -sS --max-time 10" +
			" --cert /certs/client/tls.crt" +
			" --key /certs/client/tls.key" +
			" --cacert /certs/ca/ca-bundle.crt" +
			" -H \"Authorization: Bearer $(cat /var/run/event-api-token/token)\"" +
			" -o /dev/null -w \"%{http_code}\"" +
			" " + publisherURL}
}

// IsTLSTrustError returns true when curl stderr indicates that the TLS
// handshake failed because the server does not yet trust the client's
// certificate authority. This is the expected transient state while
// cloud-event-proxy has not yet reloaded the updated CA bundle from
// the kubelet-synced ConfigMap volume.
func IsTLSTrustError(curlStderr string) bool {
	lower := strings.ToLower(curlStderr)
	trustIndicators := []string{
		"unknown ca",
		"unknown certificate authority",
		"certificate verify failed",
		"unable to get local issuer certificate",
		"ssl certificate problem",
	}
	for _, indicator := range trustIndicators {
		if strings.Contains(lower, indicator) {
			return true
		}
	}
	return false
}

// IsTLSError checks both curl stderr and exec error text for TLS/certificate
// errors. This covers the case where the exec API itself encounters a TLS
// error (e.g. x509: certificate signed by unknown authority) with empty stderr.
func IsTLSError(curlStderr string, errText string) bool {
	if IsTLSTrustError(curlStderr) {
		return true
	}
	lower := strings.ToLower(errText)
	for _, indicator := range []string{
		"x509: certificate",
		"tls: ",
		"certificate signed by unknown authority",
	} {
		if strings.Contains(lower, indicator) {
			return true
		}
	}
	return false
}

// getPublisherCABundle reads the operator-managed CA bundle ConfigMap.
func getPublisherCABundle() ([]byte, error) {
	cm, err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Get(
		context.TODO(), publisherCABundleCM, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if ca, ok := cm.Data["ca-bundle.crt"]; ok && len(ca) > 0 {
		return []byte(ca), nil
	}
	return nil, fmt.Errorf("ca-bundle.crt not found in %s ConfigMap", publisherCABundleCM)
}

// createConsumerAuthDelegator creates a ClusterRoleBinding that grants the
// consumer ServiceAccount the system:auth-delegator role, allowing it to
// create TokenReview requests. This mirrors the upstream RBAC at
// event-consumer/manifests/auth/rbac.yaml:4-15.
func createConsumerAuthDelegator() error {
	ctx := context.TODO()
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:   consumerAuthDelegatorCRB,
			Labels: map[string]string{testOwnerLabel: testOwnerValue},
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      ConsumerSaName,
			Namespace: ConsumerNamespace,
		}},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     "system:auth-delegator",
		},
	}
	_, err := client.Client.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{})
	if err == nil {
		logrus.Infof("Created ClusterRoleBinding %s", consumerAuthDelegatorCRB)
		return nil
	}
	if !kerrors.IsAlreadyExists(err) {
		return err
	}
	// If a binding with this name already exists, only update it if
	// it carries the test-owner label. Refuse to touch a binding
	// that another component owns.
	existing, getErr := client.Client.RbacV1().ClusterRoleBindings().Get(ctx, consumerAuthDelegatorCRB, metav1.GetOptions{})
	if getErr != nil {
		return fmt.Errorf("get existing ClusterRoleBinding %s: %w", consumerAuthDelegatorCRB, getErr)
	}
	if existing.Labels[testOwnerLabel] != testOwnerValue {
		return fmt.Errorf("ClusterRoleBinding %s exists but is not test-owned (labels: %v); refusing to overwrite",
			consumerAuthDelegatorCRB, existing.Labels)
	}
	existing.Subjects = crb.Subjects
	existing.RoleRef = crb.RoleRef
	if _, err := client.Client.RbacV1().ClusterRoleBindings().Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update existing ClusterRoleBinding %s: %w", consumerAuthDelegatorCRB, err)
	}
	logrus.Infof("Updated existing ClusterRoleBinding %s", consumerAuthDelegatorCRB)
	return nil
}

// deleteConsumerAuthDelegator removes the test-owned auth-delegator
// ClusterRoleBinding using the global client.
func deleteConsumerAuthDelegator() error {
	return deleteConsumerAuthDelegatorWithClient(client.Client)
}

// deleteConsumerAuthDelegatorWithClient is the injectable version.
func deleteConsumerAuthDelegatorWithClient(cs kubernetes.Interface) error {
	ctx := context.TODO()
	existing, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, consumerAuthDelegatorCRB, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get ClusterRoleBinding %s: %w", consumerAuthDelegatorCRB, err)
	}
	if existing.Labels[testOwnerLabel] != testOwnerValue {
		logrus.Warnf("ClusterRoleBinding %s exists but is not test-owned; skipping delete", consumerAuthDelegatorCRB)
		return nil
	}
	uid := existing.UID
	delErr := cs.RbacV1().ClusterRoleBindings().Delete(ctx, consumerAuthDelegatorCRB, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if delErr != nil && !kerrors.IsNotFound(delErr) && !kerrors.IsConflict(delErr) {
		return fmt.Errorf("delete ClusterRoleBinding %s: %w", consumerAuthDelegatorCRB, delErr)
	}
	return nil
}

// DeploySecuredConsumer performs the full secured consumer setup:
// namespace, ServiceAccount, auth-delegator CRB, TLS certs, Service,
// ResourceGetter abstracts the GET for a named resource so
// SnapshotPublisherInputs can be unit-tested without a cluster.
type ResourceGetter func(name string) (interface{}, error)

// IsTestOwned reports whether the object carries the test-owner label.
func IsTestOwned(labels map[string]string) bool {
	return labels[testOwnerLabel] == testOwnerValue
}

// CheckPublisherSecretOwnership verifies that the named Secret either
// does not exist (NotFound → nil) or is test-owned. If it exists but
// is NOT test-owned, it returns an error. Used by ProvisionSecuredCerts
// and unit tests to enforce the R2 ownership guard.
func CheckPublisherSecretOwnership(cs kubernetes.Interface, name, ns string) error {
	existing, err := cs.CoreV1().Secrets(ns).Get(context.TODO(), name, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get %s: %w", name, err)
	}
	if !IsTestOwned(existing.Labels) {
		return fmt.Errorf("publisher client Secret %s exists and is not test-owned; secured conformance requires a dedicated publisher (no pre-existing credentials)", name)
	}
	return nil
}

// CheckPublisherConfigMapOwnership is the ConfigMap variant of
// CheckPublisherSecretOwnership.
func CheckPublisherConfigMapOwnership(cs kubernetes.Interface, name, ns string) error {
	existing, err := cs.CoreV1().ConfigMaps(ns).Get(context.TODO(), name, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get %s: %w", name, err)
	}
	if !IsTestOwned(existing.Labels) {
		return fmt.Errorf("publisher client CA ConfigMap %s exists and is not test-owned; secured conformance requires a dedicated publisher (no pre-existing credentials)", name)
	}
	return nil
}

// SnapshotPublisherInputs reads the current publisher client Secret and
// CA ConfigMap. NotFound means the resource didn't pre-exist (snapshot
// is nil). If the existing resource carries the test-owner label, it is
// a leftover from a previous failed cleanup and the original state is
// unknown — an error is returned so setup fails loudly. Any other
// non-NotFound GET error is also returned.
// CheckSecretNotAppearedBeforeProvision returns an error if origSnapshot
// is nil (the Secret was absent at snapshot time), meaning it appeared
// between snapshot and provisioning. Production guard used by
// ProvisionSecuredCerts when Create returns AlreadyExists.
func CheckSecretNotAppearedBeforeProvision(origSnapshot *corev1.Secret, inputName string) error {
	if origSnapshot == nil {
		return fmt.Errorf("%s appeared between snapshot and provision (AlreadyExists but absent at snapshot); original state unknown",
			inputName)
	}
	return nil
}

// CheckConfigMapNotAppearedBeforeProvision is the ConfigMap variant.
func CheckConfigMapNotAppearedBeforeProvision(origSnapshot *corev1.ConfigMap, inputName string) error {
	if origSnapshot == nil {
		return fmt.Errorf("%s appeared between snapshot and provision (AlreadyExists but absent at snapshot); original state unknown",
			inputName)
	}
	return nil
}

func SnapshotPublisherInputs(get ResourceGetter) (*corev1.Secret, *corev1.ConfigMap, error) {
	var origSecret *corev1.Secret
	var origCM *corev1.ConfigMap

	if obj, err := get(publisherClientCertsSecret); err == nil {
		if s, ok := obj.(*corev1.Secret); ok {
			if IsTestOwned(s.Labels) {
				return nil, nil, fmt.Errorf("publisher client Secret %s is a leftover from a previous test run (has %s label); original state unknown",
					publisherClientCertsSecret, testOwnerLabel)
			}
			origSecret = s.DeepCopy()
		}
	} else if !kerrors.IsNotFound(err) {
		return nil, nil, fmt.Errorf("snapshot publisher client Secret: %w", err)
	}

	if obj, err := get(publisherClientCAConfigMap); err == nil {
		if cm, ok := obj.(*corev1.ConfigMap); ok {
			if IsTestOwned(cm.Labels) {
				return nil, nil, fmt.Errorf("publisher client CA ConfigMap %s is a leftover from a previous test run (has %s label); original state unknown",
					publisherClientCAConfigMap, testOwnerLabel)
			}
			origCM = cm.DeepCopy()
		}
	} else if !kerrors.IsNotFound(err) {
		return nil, nil, fmt.Errorf("snapshot publisher client CA ConfigMap: %w", err)
	}

	return origSecret, origCM, nil
}

// and consumer pod. It saves any pre-existing publisher inputs before
// overwriting them. The returned cleanup function tears down in the
// correct order (consumer → CRB → publisher inputs → namespace) and
// restores pre-existing publisher inputs. On partial setup failure the
// cleanup is called automatically and a no-op cleanup is returned.
//
// Assumes the test runner has cluster-admin privileges (standard for
// Kind and OpenShift CI).
func DeploySecuredConsumer(nodeNameFull string) (cleanup func() error, err error) {
	ctx := context.TODO()

	// Allocate fixture-owned state for this lifecycle. The cleanup
	// closure captures the pointer, so mutations during setup are
	// visible to cleanup.
	activeFixture = &securedFixtureState{}

	// --- Save publisher inputs before any mutation ---
	// ConsumerNamespace is NOT set yet — the snapshot reads from
	// ProducerNamespace, so it doesn't depend on ConsumerNamespace.
	origPubSecret, origPubCACM, snapErr := SnapshotPublisherInputs(func(name string) (interface{}, error) {
		switch name {
		case publisherClientCertsSecret:
			return client.Client.CoreV1().Secrets(ProducerNamespace).Get(ctx, name, metav1.GetOptions{})
		case publisherClientCAConfigMap:
			return client.Client.CoreV1().ConfigMaps(ProducerNamespace).Get(ctx, name, metav1.GetOptions{})
		default:
			return nil, fmt.Errorf("unknown resource %s", name)
		}
	})
	if snapErr != nil {
		return nopCleanup, snapErr
	}

	// Record snapshots for ProvisionSecuredCerts to detect inputs that
	// appeared between snapshot and provisioning.
	activeFixture.origSecret = origPubSecret
	activeFixture.origCACM = origPubCACM

	// Set the consumer namespace only after the snapshot succeeds, so a
	// snapshot failure doesn't leave ConsumerNamespace pointing at
	// cloud-events for subsequent plaintext tests.
	ConsumerNamespace = SecuredConsumerNamespace
	activeFixture.nsName = ConsumerNamespace

	// Track the consumer pod UID via a shared pointer so the cleanup
	// closure sees the UID even though it's built before pod Create.
	var consumerPodUID types.UID
	cleanup = buildSecuredCleanup(origPubSecret, origPubCACM, &consumerPodUID)

	// --- Setup steps (each failure triggers partial rollback) ---

	if err := checkConsumerNamespace(); err != nil {
		return rollbackAndFail(cleanup, err)
	}

	// Handle Terminating namespace from a previous run.
	ns, nsErr := client.Client.CoreV1().Namespaces().Get(ctx, ConsumerNamespace, metav1.GetOptions{})
	if nsErr == nil && ns.Status.Phase == corev1.NamespaceTerminating {
		logrus.Infof("Namespace %s is Terminating; waiting for deletion", ConsumerNamespace)
		if err := namespaces.WaitForDeletion(client.Client, ConsumerNamespace, sidecarNamespaceDeleteTimeout); err != nil {
			return rollbackAndFail(cleanup, fmt.Errorf("namespace %s still terminating: %w", ConsumerNamespace, err))
		}
		nsErr = kerrors.NewNotFound(corev1.Resource("namespaces"), ConsumerNamespace)
	}

	if nsErr == nil {
		// Two-phase stale-fixture sweep: (1) delete test-owned pods
		// and wait for ALL of them to terminate, (2) only then delete
		// SA/Secrets/CMs that the pods may reference.
		deletedPodNames, delErrs := deleteTestOwnedPods(ConsumerNamespace)
		if len(delErrs) > 0 {
			// If listing/deleting stale pods failed, the deletedNames list
			// is unreliable — do NOT delete non-pod resources since unknown
			// stale pods may still be running and depend on them.
			resetNamespaceState()
			return nopCleanup, fmt.Errorf("stale pod sweep failed (refusing to delete non-pod deps): %v", delErrs)
		}
		// Wait for every deleted pod (including consumer, trust-probe,
		// currentstate-probe, or any other test-labelled pod).
		for _, podName := range deletedPodNames {
			if err := waitForPodGone(ConsumerNamespace, podName, 60*time.Second); err != nil {
				// Stale pod still running: do NOT release SA/Secrets/CRB/inputs
				// since the running pod may depend on them. Only reset state.
				resetNamespaceState()
				return nopCleanup, fmt.Errorf("previous pod %s still running: %w", podName, err)
			}
		}
		// All pods confirmed gone — now safe to remove dependent resources.
		if errs := deleteTestOwnedNonPods(ConsumerNamespace); len(errs) > 0 {
			logrus.Warnf("deleteTestOwnedNonPods(%s): %v", ConsumerNamespace, errs)
		}
		securedNsUID = "" // shared, not owned
	} else if kerrors.IsNotFound(nsErr) {
		nsObj := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: ConsumerNamespace,
				Labels: map[string]string{
					"security.openshift.io/scc.podSecurityLabelSync": "false",
					"pod-security.kubernetes.io/audit":               "privileged",
					"pod-security.kubernetes.io/enforce":             "privileged",
					"pod-security.kubernetes.io/warn":                "privileged",
					"openshift.io/cluster-monitoring":                "true",
				},
			},
		}
		// Call the clientset directly (not namespaces.Create) so
		// AlreadyExists is returned instead of swallowed, and the
		// UID is obtained from the returned object without a re-GET.
		created, createErr := client.Client.CoreV1().Namespaces().Create(ctx, nsObj, metav1.CreateOptions{})
		if createErr != nil {
			if kerrors.IsAlreadyExists(createErr) {
				securedNsUID = "" // raced with another creator → shared
			} else {
				return rollbackAndFail(cleanup, fmt.Errorf("could not create namespace=%s: %w", ConsumerNamespace, createErr))
			}
		} else {
			securedNsUID = created.UID
			activeFixture.nsUID = created.UID
		}
	} else {
		return rollbackAndFail(cleanup, fmt.Errorf("get namespace %s: %w", ConsumerNamespace, nsErr))
	}

	if err := CreateConsumerServiceAccount(); err != nil {
		return rollbackAndFail(cleanup, err)
	}

	if err := createConsumerAuthDelegator(); err != nil {
		return rollbackAndFail(cleanup, fmt.Errorf("create auth-delegator binding: %w", err))
	}

	if err := ProvisionSecuredCerts(nodeNameFull); err != nil {
		return rollbackAndFail(cleanup, fmt.Errorf("provision secured certs: %w", err))
	}

	if err := CreateConsumerService(); err != nil {
		return rollbackAndFail(cleanup, err)
	}

	aPod := buildSecuredConsumerPod(nodeNameFull)
	podInstance, err := client.Client.Pods(ConsumerNamespace).Create(ctx, &aPod, metav1.CreateOptions{})
	if err != nil {
		return rollbackAndFail(cleanup, err)
	}
	consumerPodUID = podInstance.UID

	if err := pods.WaitForCondition(client.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 5*time.Minute); err != nil {
		return rollbackAndFail(cleanup, err)
	}

	logrus.Info("Secured PTP event consumer pod is up and running")
	return cleanup, nil
}

// nopCleanup is returned after a partial rollback so the caller does not
// double-clean.
func nopCleanup() error { return nil }

// resetNamespaceState resets the module-level namespace tracking without
// deleting any cluster resources. Used when a stale-pod wait fails: the
// running pod may depend on SA/Secrets, so releasing them is unsafe.
func resetNamespaceState() {
	ConsumerNamespace = ConsumerNamespacePlaintext
	securedNsUID = ""
}

// rollbackAndFail calls cleanup, joins any rollback error into the setup
// error, and returns nopCleanup so callers don't double-clean.
func rollbackAndFail(cleanup func() error, setupErr error) (func() error, error) {
	if rollbackErr := cleanup(); rollbackErr != nil {
		// Rollback failed — return the cleanup callback so the caller
		// can retry it (it holds the pending fixture state).
		return cleanup, errors.Join(setupErr, fmt.Errorf("rollback: %w", rollbackErr))
	}
	return nopCleanup, setupErr
}

// CleanupActions abstracts the side-effecting operations in the secured
// consumer teardown so the decision logic (order, abort-on-failure) is
// unit-testable with a fake.
type CleanupActions interface {
	// PodCreatedByFixture reports whether this fixture created the pod.
	PodCreatedByFixture() bool
	// DeleteConsumerPod deletes the consumer pod (with UID precondition
	// if the fixture created it) and returns an error.
	DeleteConsumerPod() error
	// WaitForPodTermination waits until the consumer pod is gone (UID-aware).
	WaitForPodTermination() error
	// ReleaseClusterResources removes SA, secrets, CRB, restores
	// publisher inputs, and handles namespace cleanup. Returns aggregated errors.
	ReleaseClusterResources() error
}

// RunSecuredCleanup executes the cleanup decision logic:
//  1. If the fixture created the pod, delete it and wait for termination.
//  2. Only if termination is confirmed, release cluster resources.
//
// If the fixture did not create the pod, skip pod delete/wait and go
// straight to release. If deletion fails with a non-NotFound error, or
// the termination wait fails, resources are preserved and an error is
// returned. Release errors are always returned.
func RunSecuredCleanup(actions CleanupActions) error {
	if actions.PodCreatedByFixture() {
		if err := actions.DeleteConsumerPod(); err != nil && !kerrors.IsNotFound(err) && !kerrors.IsConflict(err) {
			logrus.Errorf("secured cleanup: consumer pod delete failed (preserving resources): %v", err)
			return fmt.Errorf("consumer pod delete: %w", err)
		}
		if err := actions.WaitForPodTermination(); err != nil {
			logrus.Errorf("secured cleanup: pod termination wait failed (preserving resources): %v", err)
			return fmt.Errorf("pod termination wait: %w", err)
		}
	}
	if releaseErr := actions.ReleaseClusterResources(); releaseErr != nil {
		return fmt.Errorf("release cluster resources: %w", releaseErr)
	}
	return nil
}

// prodCleanupActions implements CleanupActions using the real Kubernetes client.
// prodCleanupActions implements CleanupActions using a Kubernetes client.
// In production, cs is set to client.Client; tests inject a fake.
type prodCleanupActions struct {
	cs            kubernetes.Interface
	ns            string // consumer namespace
	podName       string
	origPubSecret *corev1.Secret
	origPubCACM   *corev1.ConfigMap
	podUID        types.UID // non-empty when this fixture created the pod
	nsUID         types.UID // non-empty when the fixture created the namespace
}

// NewProdCleanupActions creates a prodCleanupActions with the given client.
// This constructor is the injection seam for unit testing with a fake clientset.
func NewProdCleanupActions(cs kubernetes.Interface, ns, podName string, podUID, nsUID types.UID,
	origPubSecret *corev1.Secret, origPubCACM *corev1.ConfigMap) *prodCleanupActions {
	return &prodCleanupActions{
		cs: cs, ns: ns, podName: podName, podUID: podUID, nsUID: nsUID,
		origPubSecret: origPubSecret, origPubCACM: origPubCACM,
	}
}

func (a *prodCleanupActions) PodCreatedByFixture() bool {
	return a.podUID != ""
}

func (a *prodCleanupActions) DeleteConsumerPod() error {
	uid := a.podUID
	return a.cs.CoreV1().Pods(a.ns).Delete(
		context.TODO(), a.podName, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
}

func (a *prodCleanupActions) WaitForPodTermination() error {
	return waitForPodGoneByUIDWithClient(a.cs, a.ns, a.podName, a.podUID, 60*time.Second)
}

func (a *prodCleanupActions) ReleaseClusterResources() error {
	ctx := context.TODO()
	var errs []error
	// Delete only non-pod resources (SA, secrets, configmaps, services).
	// Pods are handled exclusively by the UID-gated pod delete/wait
	// in RunSecuredCleanup, so releasing them here without a UID
	// precondition could delete a pod the fixture didn't create.
	if resErrs := deleteTestOwnedNonPodsWithClient(a.cs, a.ns); len(resErrs) > 0 {
		errs = append(errs, resErrs...)
	}
	// All operations route through the injected clientset so unit tests
	// with fake.NewSimpleClientset exercise the full release path.
	if crbErr := deleteConsumerAuthDelegatorWithClient(a.cs); crbErr != nil {
		errs = append(errs, crbErr)
	}
	if restoreErrs := restoreOrDeletePublisherInputWithClient(a.cs, ctx, a.origPubSecret, a.origPubCACM); len(restoreErrs) > 0 {
		errs = append(errs, restoreErrs...)
	}
	if nsErr := deleteSecuredNamespaceWithClient(a.cs, a.ns, a.nsUID); nsErr != nil {
		errs = append(errs, nsErr)
	}
	return errors.Join(errs...)
}

// BuildCleanupFunc wraps RunSecuredCleanup(actions) in a func() error.
// This is the testable core of buildSecuredCleanup. Tests call it
// directly with fake actions or a prodCleanupActions using a fake clientset.
func BuildCleanupFunc(actions CleanupActions) func() error {
	return func() error {
		return RunSecuredCleanup(actions)
	}
}

// newCleanupActionsForBuild is the factory used by buildSecuredCleanup
// to construct CleanupActions. Tests override it to inject fakes so they
// can drive the exact production callback (buildSecuredCleanup) directly.
// Default: NewProdCleanupActions.
var newCleanupActionsForBuild = func(cs kubernetes.Interface, ns, podName string, podUID, nsUID types.UID,
	origPubSecret *corev1.Secret, origPubCACM *corev1.ConfigMap) CleanupActions {
	return NewProdCleanupActions(cs, ns, podName, podUID, nsUID, origPubSecret, origPubCACM)
}

// buildSecuredCleanup builds a cleanup function that tears down secured
// consumer resources and restores any pre-existing publisher inputs.
// It delegates to BuildCleanupFunc (the tested factory) so the
// production callback IS the same path the unit tests exercise.
func buildSecuredCleanup(origPubSecret *corev1.Secret, origPubCACM *corev1.ConfigMap, podUID *types.UID) func() error {
	// Share the SAME *securedFixtureState pointer that
	// DeploySecuredConsumer allocated and that ProvisionSecuredCerts
	// writes to during setup. This way mutations recorded during
	// provisioning (pubSecret.mutated, pubCACM.mutated, etc.) are
	// visible to the cleanup closure without copying.
	fix := activeFixture // pointer, not struct copy
	return func() error {
		if fix == nil {
			return nil
		}
		// Use the fixture's own namespace (not the global ConsumerNamespace)
		// so retries still target the correct namespace even after the
		// global has been reset to the plaintext value.
		fixNS := fix.nsName
		if fixNS == "" {
			fixNS = ConsumerNamespace // fallback for tests
		}

		// Wait for any pending probe pods before releasing dependencies.
		for _, pp := range fix.pendingProbes {
			if waitErr := waitForPodGoneByUID(fixNS, pp.name, pp.uid, ProbeTerminationTimeout); waitErr != nil {
				logrus.Warnf("pending probe %s (UID %s) still running: %v (preserving deps)", pp.name, pp.uid, waitErr)
				return fmt.Errorf("pending probe pod %s (UID %s) still running: %w", pp.name, pp.uid, waitErr)
			}
		}
		fix.pendingProbes = nil

		uid := types.UID("")
		if podUID != nil {
			uid = *podUID
		}
		// Point activeFixture at our state so
		// restoreOrDeletePublisherInputWithClient sees it.
		activeFixture = fix
		actions := newCleanupActionsForBuild(
			client.Client, fixNS, ConsumerPodName, uid, fix.nsUID,
			origPubSecret, origPubCACM)
		err := BuildCleanupFunc(actions)()
		if err == nil {
			activeFixture = nil
		}
		return err
	}
}

// waitForPodGoneByUID waits for a specific pod (by UID) to disappear.
// If the pod is gone (NotFound) or a different UID occupies the name,
// our pod is considered gone.
func waitForPodGoneByUID(ns, name string, uid types.UID, timeout time.Duration) error {
	return waitForPodGoneByUIDWithClient(client.Client, ns, name, uid, timeout)
}

func waitForPodGoneByUIDWithClient(cs kubernetes.Interface, ns, name string, uid types.UID, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		p, err := cs.CoreV1().Pods(ns).Get(context.TODO(), name, metav1.GetOptions{})
		if kerrors.IsNotFound(err) {
			return nil
		}
		if err == nil && p.UID != uid {
			return nil // different pod with same name — ours is gone
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("pod %s/%s (UID %s) still exists after %s", ns, name, uid, timeout)
}

// restoreOrDeletePublisherInput restores pre-existing publisher inputs or
// deletes them if the test created them. Only processes inputs that were
// actually mutated by ProvisionSecuredCerts (tracked by pubSecretMutated
// and pubCACMMutated).
func restoreOrDeletePublisherInput(ctx context.Context, origSecret *corev1.Secret, origCM *corev1.ConfigMap) []error {
	return restoreOrDeletePublisherInputWithClient(client.Client, ctx, origSecret, origCM)
}

// restoreOrDeletePublisherInputWithClient is the injectable version for unit testing.
func restoreOrDeletePublisherInputWithClient(cs kubernetes.Interface, ctx context.Context, _ *corev1.Secret, _ *corev1.ConfigMap) []error {
	// Clear each mutation flag only after its own restore/delete succeeds,
	// so a retry finishes the failed input without redoing the successful one.
	var errs []error
	if !activeFixture.pubSecret.mutated {
		// Secret was never written by this fixture — leave it untouched.
	} else if activeFixture.pubSecret.created {
		// Fixture created this Secret — verify RV hasn't changed, then
		// delete with UID precondition.
		uid := activeFixture.pubSecret.lastWriteUID
		existing, getErr := cs.CoreV1().Secrets(ProducerNamespace).Get(ctx, publisherClientCertsSecret, metav1.GetOptions{})
		if getErr != nil && !kerrors.IsNotFound(getErr) {
			errs = append(errs, fmt.Errorf("get publisher Secret before delete: %w", getErr))
		} else if kerrors.IsNotFound(getErr) {
			activeFixture.pubSecret = pubInputState{} // already gone
		} else if existing.ResourceVersion != activeFixture.pubSecret.lastWriteRV {
			errs = append(errs, fmt.Errorf("publisher Secret %s updated by someone else after fixture write (RV %s != %s)",
				publisherClientCertsSecret, existing.ResourceVersion, activeFixture.pubSecret.lastWriteRV))
		} else {
			rv := activeFixture.pubSecret.lastWriteRV
			if err := cs.CoreV1().Secrets(ProducerNamespace).Delete(ctx, publisherClientCertsSecret, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
			}); err != nil && !kerrors.IsNotFound(err) {
				if kerrors.IsConflict(err) {
					errs = append(errs, fmt.Errorf("publisher Secret %s modified between check and delete (Conflict)", publisherClientCertsSecret))
				} else {
					errs = append(errs, fmt.Errorf("delete publisher Secret: %w", err))
				}
			} else {
				activeFixture.pubSecret = pubInputState{}
			}
		}
	}
	// NOTE: the restore branch for origSecret != nil (fixture updated a
	// pre-existing input) is removed. With R2, ProvisionSecuredCerts
	// refuses non-test-owned resources, and SnapshotPublisherInputs
	// rejects test-owned leftovers, so origSecret can never be non-nil
	// when cleanup runs.

	if !activeFixture.pubCACM.mutated {
		// ConfigMap was never written by this fixture — leave it untouched.
	} else if activeFixture.pubCACM.created {
		uid := activeFixture.pubCACM.lastWriteUID
		existingCM, getErr := cs.CoreV1().ConfigMaps(ProducerNamespace).Get(ctx, publisherClientCAConfigMap, metav1.GetOptions{})
		if getErr != nil && !kerrors.IsNotFound(getErr) {
			errs = append(errs, fmt.Errorf("get publisher CA ConfigMap before delete: %w", getErr))
		} else if kerrors.IsNotFound(getErr) {
			activeFixture.pubCACM = pubInputState{} // already gone
		} else if existingCM.ResourceVersion != activeFixture.pubCACM.lastWriteRV {
			errs = append(errs, fmt.Errorf("publisher CA ConfigMap %s updated by someone else after fixture write (RV %s != %s)",
				publisherClientCAConfigMap, existingCM.ResourceVersion, activeFixture.pubCACM.lastWriteRV))
		} else {
			rv := activeFixture.pubCACM.lastWriteRV
			if err := cs.CoreV1().ConfigMaps(ProducerNamespace).Delete(ctx, publisherClientCAConfigMap, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
			}); err != nil && !kerrors.IsNotFound(err) {
				if kerrors.IsConflict(err) {
					errs = append(errs, fmt.Errorf("publisher CA ConfigMap %s modified between check and delete (Conflict)", publisherClientCAConfigMap))
				} else {
					errs = append(errs, fmt.Errorf("delete publisher CA ConfigMap: %w", err))
				}
			} else {
				activeFixture.pubCACM = pubInputState{}
			}
		}
	}
	// NOTE: the restore branch for origCM != nil is removed (same
	// reasoning as the Secret restore — unreachable after R2).
	return errs
}

// deleteSecuredNamespace deletes the namespace if the test created it
// (UID precondition) or removes test-labelled resources if the namespace
// is shared. Resets ConsumerNamespace and securedNsUID.
func deleteSecuredNamespace() error {
	return deleteSecuredNamespaceWithClient(client.Client, ConsumerNamespace, securedNsUID)
}

// deleteSecuredNamespaceWithClient is the injectable version for testing.
// It takes the namespace name and UID as parameters so no cleanup path
// reads the global ConsumerNamespace or securedNsUID.
func deleteSecuredNamespaceWithClient(cs kubernetes.Interface, nsName string, nsUID types.UID) error {
	defer func() {
		ConsumerNamespace = ConsumerNamespacePlaintext
		securedNsUID = ""
	}()

	_, getErr := cs.CoreV1().Namespaces().Get(context.TODO(), nsName, metav1.GetOptions{})
	if kerrors.IsNotFound(getErr) {
		return nil
	}
	if getErr != nil {
		return fmt.Errorf("check namespace %s for cleanup: %w", nsName, getErr)
	}

	if nsUID != "" {
		uid := nsUID
		err := cs.CoreV1().Namespaces().Delete(context.TODO(),
			nsName, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: &uid},
			})
		if err != nil && !kerrors.IsNotFound(err) {
			return fmt.Errorf("delete test-created namespace %s: %w", nsName, err)
		}
		if err == nil {
			// Wait for namespace deletion using the injected clientset (not
			// the global client) so cleanup works in unit tests with fakes.
			waitDeadline := time.Now().Add(sidecarNamespaceDeleteTimeout)
			for time.Now().Before(waitDeadline) {
				if _, getErr := cs.CoreV1().Namespaces().Get(context.TODO(), nsName, metav1.GetOptions{}); kerrors.IsNotFound(getErr) {
					break
				}
				time.Sleep(time.Second)
			}
			if _, stillErr := cs.CoreV1().Namespaces().Get(context.TODO(), nsName, metav1.GetOptions{}); stillErr == nil {
				return fmt.Errorf("namespace %s deletion wait: still exists after %s", nsName, sidecarNamespaceDeleteTimeout)
			}
		}
	} else {
		// Shared namespace: only delete test-owned non-pod resources.
		if errs := deleteTestOwnedNonPodsWithClient(cs, nsName); len(errs) > 0 {
			return fmt.Errorf("secured ns cleanup: %v", errs)
		}
	}
	return nil
}

// waitForPodGone waits for a pod to disappear. Returns nil if the pod
// is already gone or disappears within the timeout; returns an error on
// timeout so the caller can decide whether to abort.
func waitForPodGone(ns, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, err := client.Client.CoreV1().Pods(ns).Get(context.TODO(), name, metav1.GetOptions{})
		if kerrors.IsNotFound(err) {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("pod %s/%s still exists after %s", ns, name, timeout)
}

// buildSecuredConsumerPod returns the pod spec for the secured consumer.
func buildSecuredConsumerPod(nodeNameFull string) corev1.Pod {
	rootUser := pointer.Int64(0)
	tokenExpiry := int64(3600)
	return corev1.Pod{
		TypeMeta: metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConsumerPodName,
			Namespace: ConsumerNamespace,
			Labels:    map[string]string{"app.kubernetes.io/name": "consumer", testOwnerLabel: testOwnerValue},
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{Name: "pubsubstore", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "client-certs", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: consumerClientCertsSecret}}},
				{Name: "server-certs", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: consumerServerCertsSecret}}},
				{Name: "ca-bundle", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: consumerCABundleSecret}}},
				{Name: "auth-config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: consumerAuthConfigCM}}}},
				{Name: "event-api-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{
						ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
							Audience:          "https://kubernetes.default.svc",
							ExpirationSeconds: &tokenExpiry,
							Path:              "token",
						},
					}},
				}}},
			},
			ServiceAccountName: ConsumerSaName,
			Containers: []corev1.Container{{
				Name:  ConsumerContainerName,
				Image: GetConsumerImage(),
				SecurityContext: &corev1.SecurityContext{
					Privileged: pointer.Bool(true),
					RunAsUser:  rootUser,
				},
				Args: []string{
					"--local-api-addr=" + ConsumerServiceName + "." + ConsumerNamespace + ".svc.cluster.local:9043",
					"--api-path=/api/ocloudNotifications/v2/",
					"--http-event-publishers=ptp-event-publisher-service-NODE_NAME." + ProducerNamespace + ".svc.cluster.local:9043",
					"--auth-config=" + consumerAuthConfigPath,
				},
				Env: []corev1.EnvVar{
					{Name: "NODE_NAME", Value: nodeNameFull},
					{Name: "CONSUMER_TYPE", Value: "PTP"},
					{Name: "ENABLE_STATUS_CHECK", Value: "true"},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "pubsubstore", MountPath: "/store"},
					{Name: "client-certs", MountPath: "/etc/cloud-event-consumer/client-certs", ReadOnly: true},
					{Name: "server-certs", MountPath: "/etc/cloud-event-consumer/server-certs", ReadOnly: true},
					{Name: "ca-bundle", MountPath: "/etc/cloud-event-consumer/ca-bundle", ReadOnly: true},
					{Name: "auth-config", MountPath: "/etc/cloud-event-consumer/auth", ReadOnly: true},
					{Name: "event-api-token", MountPath: "/var/run/event-api-token", ReadOnly: true},
				},
			}},
		},
	}
}

// PublisherRejectsUnauthenticated verifies that the secured publisher
// rejects a request that arrives without client certificates or a bearer
// token. The curl is executed from the PTP daemon container (which has
// curl) to the publisher's HTTPS endpoint.
//
// The publisher requires mTLS, so a curl without --cert/--key typically
// fails the TLS handshake (curl exit code 56 or 35) before an HTTP
// status is returned. A TLS handshake rejection is a valid negative
// signal: the function returns 0 to indicate the connection was refused
// at the transport layer.
func PublisherRejectsUnauthenticated(publisherPod *corev1.Pod, nodeNameFull string) (int, error) {
	nodeName := nodeNameFull
	if strings.Contains(nodeNameFull, ".") {
		nodeName = strings.SplitN(nodeNameFull, ".", 2)[0]
	}
	url := fmt.Sprintf("https://ptp-event-publisher-service-%s.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions",
		nodeName, ProducerNamespace)

	// -sS suppresses the progress meter but shows error messages so
	// IsCertificateRejection can inspect the stderr text.
	command := UnauthenticatedProbeCurlArgs(url)

	stdout, stderr, err := pods.ExecCommand(client.Client, false, publisherPod, pkg.PtpContainerName, command)
	return ClassifyUnauthResponse(stdout.String(), stderr.String(), err)
}

// PublisherRejectsCertOnly sends a request with the publisher's client
// cert but no bearer token. The publisher should return 401/403 (OAuth
// required) or reject at the TLS level if the cert alone is insufficient.
func PublisherRejectsCertOnly(publisherPod *corev1.Pod, nodeNameFull string) (int, error) {
	nodeName := nodeNameFull
	if strings.Contains(nodeNameFull, ".") {
		nodeName = strings.SplitN(nodeNameFull, ".", 2)[0]
	}
	url := fmt.Sprintf("https://ptp-event-publisher-service-%s.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions",
		nodeName, ProducerNamespace)
	// Client cert + key, no bearer token. Verify server cert with the
	// publisher CA bundle (no -k) so an untrusted server can't pass.
	command := []string{"sh", "-c",
		"curl -sS --max-time 10" +
			" --cacert /etc/cloud-event-proxy/ca-bundle/ca-bundle.crt" +
			" --cert /etc/cloud-event-proxy/client-certs/tls.crt" +
			" --key /etc/cloud-event-proxy/client-certs/tls.key" +
			" -o /dev/null -w '%{http_code}'" +
			" " + url}
	stdout, stderr, err := pods.ExecCommand(client.Client, false, publisherPod, pkg.EventProxyContainerName, command)
	return ClassifyUnauthResponse(stdout.String(), stderr.String(), err)
}

// PublisherRejectsTokenOnly sends a request with a bearer token but no
// client cert. The publisher's mTLS should reject at the TLS handshake
// (certificate required).
func PublisherRejectsTokenOnly(publisherPod *corev1.Pod, nodeNameFull string) (int, error) {
	nodeName := nodeNameFull
	if strings.Contains(nodeNameFull, ".") {
		nodeName = strings.SplitN(nodeNameFull, ".", 2)[0]
	}
	url := fmt.Sprintf("https://ptp-event-publisher-service-%s.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions",
		nodeName, ProducerNamespace)
	// Bearer token only, no client cert. Verify server cert with the
	// publisher CA bundle (no -k). The publisher's mTLS should reject
	// at the TLS handshake (certificate required).
	command := []string{"sh", "-c",
		"curl -sS --max-time 10" +
			" --cacert /etc/cloud-event-proxy/ca-bundle/ca-bundle.crt" +
			" -H \"Authorization: Bearer $(cat /var/run/event-api-token/token)\"" +
			" -o /dev/null -w '%{http_code}'" +
			" " + url}
	stdout, stderr, err := pods.ExecCommand(client.Client, false, publisherPod, pkg.EventProxyContainerName, command)
	return ClassifyUnauthResponse(stdout.String(), stderr.String(), err)
}

// PublisherAcceptsBothCredentials sends a request with both the client
// cert and bearer token. The publisher should return 200.
func PublisherAcceptsBothCredentials(publisherPod *corev1.Pod, nodeNameFull string) (int, error) {
	nodeName := nodeNameFull
	if strings.Contains(nodeNameFull, ".") {
		nodeName = strings.SplitN(nodeNameFull, ".", 2)[0]
	}
	url := fmt.Sprintf("https://ptp-event-publisher-service-%s.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions",
		nodeName, ProducerNamespace)
	// Both credentials. Verify server cert with the publisher CA bundle
	// (no -k) so an untrusted server can't pass the 'both succeed' check.
	command := []string{"sh", "-c",
		"curl -sS --max-time 10" +
			" --cacert /etc/cloud-event-proxy/ca-bundle/ca-bundle.crt" +
			" --cert /etc/cloud-event-proxy/client-certs/tls.crt" +
			" --key /etc/cloud-event-proxy/client-certs/tls.key" +
			" -H \"Authorization: Bearer $(cat /var/run/event-api-token/token)\"" +
			" -o /dev/null -w '%{http_code}'" +
			" " + url}
	stdout, stderr, err := pods.ExecCommand(client.Client, false, publisherPod, pkg.EventProxyContainerName, command)
	return ClassifyUnauthResponse(stdout.String(), stderr.String(), err)
}

// ClassifyUnauthResponse interprets the result of an unauthenticated
// curl probe. It is a pure function extracted for unit testing.
//   - exec error + certificate rejection in stderr → (0, nil): expected mTLS rejection
//   - exec error + empty or non-certificate stderr → (0, error): real failure
//   - no exec error + parseable HTTP status         → (status, nil)
//   - no exec error + unparseable output            → (0, error)
func ClassifyUnauthResponse(stdout, stderr string, execErr error) (int, error) {
	if execErr != nil {
		// Only classify certificate errors reported by curl itself (in
		// curl stderr/exit code) as successful rejections. An exec-API
		// TLS/x509 error (curl never ran, empty stderr) means the exec
		// connection failed and must NOT be treated as a curl rejection.
		if IsCertificateRejection(stderr) {
			logrus.Infof("Unauthenticated curl TLS handshake rejected (expected for mTLS): %v (stderr: %s)", execErr, stderr)
			return 0, nil
		}
		return 0, fmt.Errorf("unauthenticated curl failed with non-TLS error: %w (stderr: %s)", execErr, stderr)
	}

	code, parseErr := strconv.Atoi(strings.TrimSpace(stdout))
	if parseErr != nil {
		return 0, fmt.Errorf("unexpected curl output %q: %w", stdout, parseErr)
	}
	return code, nil
}

// UnauthenticatedProbeCurlArgs returns the curl command for the
// unauthenticated rejection probe: HTTPS with -k (skip server cert
// verification), -sS (silent but show errors so stderr has the TLS
// alert text), no client cert or bearer token.
func UnauthenticatedProbeCurlArgs(url string) []string {
	return []string{"curl", "-k", "-sS", "--max-time", "10",
		"-o", "/dev/null", "-w", "%{http_code}", url}
}

// IsCertificateRejection returns true when curl stderr from an in-pod
// exec indicates that the TLS handshake was aborted because the server
// required a client certificate and none was presented. It matches only
// certificate-specific alert text; generic TLS alerts ("handshake
// failure" without certificate context), DNS errors, timeouts,
// connection refused, and OCI exec errors return false.
func IsCertificateRejection(curlStderr string) bool {
	lower := strings.ToLower(curlStderr)
	certIndicators := []string{
		"certificate required",
		"bad certificate",
		"peer did not return a certificate",
	}
	for _, indicator := range certIndicators {
		if strings.Contains(lower, indicator) {
			return true
		}
	}
	return false
}
