package event

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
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

// securedNsCreatedByTest tracks whether createSecuredConsumerApp created
// the cloud-events namespace (vs. it already existing). Cleanup deletes
// the namespace only when the test created it.
var securedNsCreatedByTest bool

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
		ObjectMeta: metav1.ObjectMeta{Name: publisherClientCertsSecret, Namespace: ProducerNamespace},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": pubClientCert, "tls.key": pubClientKey},
	}
	if _, err := client.Client.CoreV1().Secrets(ProducerNamespace).Create(ctx, pubSecret, metav1.CreateOptions{}); err != nil {
		if !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("create publisher client cert: %w", err)
		}
		// Read the existing Secret to preserve its type (immutable field).
		existing, getErr := client.Client.CoreV1().Secrets(ProducerNamespace).Get(ctx, publisherClientCertsSecret, metav1.GetOptions{})
		if getErr != nil {
			return fmt.Errorf("get existing publisher client cert: %w", getErr)
		}
		existing.Data = pubSecret.Data
		if _, err := client.Client.CoreV1().Secrets(ProducerNamespace).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update publisher client cert: %w", err)
		}
	}

	// Publish the consumer test CA so the operator can fold it into the
	// publisher's trust bundle. The operator reads this as a ConfigMap
	// (see pkg/names.EventPublisherClientCAConfigMapName) with key
	// "client-ca.crt", matching the upstream event-consumer setup-secrets.sh.
	clientCACM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: publisherClientCAConfigMap, Namespace: ProducerNamespace},
		Data:       map[string]string{"client-ca.crt": string(pki.caCertPEM)},
	}
	if _, err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Create(ctx, clientCACM, metav1.CreateOptions{}); err != nil {
		if !kerrors.IsAlreadyExists(err) {
			return fmt.Errorf("create publisher client CA configmap: %w", err)
		}
		if _, err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Update(ctx, clientCACM, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update publisher client CA configmap: %w", err)
		}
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
func probePublisherMTLS(nodeNameFull string, deadline time.Time) error {
	ctx := context.TODO()

	probeImage, err := GetCloudEventProxyImageFromPod()
	if err != nil {
		return fmt.Errorf("get image for trust probe pod: %w", err)
	}

	tokenExpiry := int64(600)
	rootUser := pointer.Int64(0)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      trustProbePodName,
			Namespace: ConsumerNamespace,
			Labels:    map[string]string{testOwnerLabel: testOwnerValue},
		},
		Spec: corev1.PodSpec{
			ServiceAccountName: ConsumerSaName,
			RestartPolicy:      corev1.RestartPolicyNever,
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
				Image:   probeImage,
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

	podInstance, err := client.Client.CoreV1().Pods(ConsumerNamespace).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create trust probe pod: %w", err)
	}
	defer func() {
		if delErr := client.Client.CoreV1().Pods(ConsumerNamespace).Delete(ctx, trustProbePodName, metav1.DeleteOptions{}); delErr != nil {
			logrus.Warnf("failed to delete trust probe pod: %v", delErr)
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
	for time.Now().Before(deadline) {
		cmd := trustProbeCurlCmd(publisherURL)
		stdout, stderr, execErr := pods.ExecCommand(client.Client, false, podInstance, trustProbeContainerName, cmd)
		stderrStr := stderr.String()

		if execErr == nil {
			logrus.Infof("Publisher mTLS probe succeeded (HTTP %s); trust bundle reloaded",
				strings.TrimSpace(stdout.String()))
			return nil
		}

		if IsTLSTrustError(stderrStr) {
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

	return fmt.Errorf("publisher mTLS probe timed out; publisher did not accept consumer "+
		"client cert within deadline; last curl stderr: %s, last error: %v",
		strings.TrimSpace(lastStderr), lastExecErr)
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
// ClusterRoleBinding. It is a no-op if the binding does not exist or
// does not carry the test-owner label.
func deleteConsumerAuthDelegator() {
	ctx := context.TODO()
	existing, err := client.Client.RbacV1().ClusterRoleBindings().Get(ctx, consumerAuthDelegatorCRB, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return
	}
	if err != nil {
		logrus.Warnf("failed to get ClusterRoleBinding %s for cleanup: %v", consumerAuthDelegatorCRB, err)
		return
	}
	if existing.Labels[testOwnerLabel] != testOwnerValue {
		logrus.Warnf("ClusterRoleBinding %s exists but is not test-owned; skipping delete", consumerAuthDelegatorCRB)
		return
	}
	if err := client.Client.RbacV1().ClusterRoleBindings().Delete(ctx, consumerAuthDelegatorCRB, metav1.DeleteOptions{}); err != nil && !kerrors.IsNotFound(err) {
		logrus.Warnf("failed to delete ClusterRoleBinding %s: %v", consumerAuthDelegatorCRB, err)
	}
}

// CleanupSecuredCerts removes the test-provisioned resources from the
// publisher namespace. Consumer-namespace resources are cleaned up when
// DeleteConsumerNamespace deletes the entire namespace.
// NOTE: does NOT reset ConsumerNamespace — that is done by
// DeleteConsumerNamespace after it has deleted from the correct namespace.
func CleanupSecuredCerts() {
	ctx := context.TODO()
	// Delete the cluster-scoped auth-delegator binding first.
	deleteConsumerAuthDelegator()
	// Delete the publisher client TLS Secret.
	if err := client.Client.CoreV1().Secrets(ProducerNamespace).Delete(ctx, publisherClientCertsSecret, metav1.DeleteOptions{}); err != nil && !kerrors.IsNotFound(err) {
		logrus.Warnf("failed to delete Secret %s/%s: %v", ProducerNamespace, publisherClientCertsSecret, err)
	}
	// Delete the publisher client CA ConfigMap.
	if err := client.Client.CoreV1().ConfigMaps(ProducerNamespace).Delete(ctx, publisherClientCAConfigMap, metav1.DeleteOptions{}); err != nil && !kerrors.IsNotFound(err) {
		logrus.Warnf("failed to delete ConfigMap %s/%s: %v", ProducerNamespace, publisherClientCAConfigMap, err)
	}
}

// createSecuredConsumerApp deploys the event consumer with TLS volumes,
// auth config, and a projected ServiceAccount token for OAuth.
func createSecuredConsumerApp(nodeNameFull string) error {
	// Switch to the secured consumer namespace so that the callback URL
	// matches the publisher's allowedCallbackHosts.
	ConsumerNamespace = SecuredConsumerNamespace
	rootUser := pointer.Int64(0)
	tokenExpiry := int64(3600)

	aPod := corev1.Pod{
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
				// --api-addr and --api-version are marked "Obsolete" in the
				// event-consumer binary (main.go:92-93) and are omitted.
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

	if err := checkConsumerNamespace(); err != nil {
		return err
	}

	// If a previous cleanup left the namespace in Terminating state,
	// wait for it to disappear before proceeding.
	if namespaces.IsPresent(ConsumerNamespace, client.Client) {
		ns, nsErr := client.Client.CoreV1().Namespaces().Get(context.TODO(), ConsumerNamespace, metav1.GetOptions{})
		if nsErr == nil && ns.Status.Phase == corev1.NamespaceTerminating {
			logrus.Infof("Namespace %s is Terminating; waiting for deletion", ConsumerNamespace)
			if err := namespaces.WaitForDeletion(client.Client, ConsumerNamespace, sidecarNamespaceDeleteTimeout); err != nil {
				return fmt.Errorf("namespace %s still terminating: %w", ConsumerNamespace, err)
			}
		}
	}

	// If the namespace already exists (e.g. cloud-events created by another
	// component), delete only test-labelled resources — do not delete the
	// namespace itself. Track whether we created it so cleanup knows.
	nsExisted := namespaces.IsPresent(ConsumerNamespace, client.Client)
	if nsExisted {
		deleteTestOwnedResources(ConsumerNamespace)
		securedNsCreatedByTest = false
	} else {
		labels := map[string]string{
			"security.openshift.io/scc.podSecurityLabelSync": "false",
			"pod-security.kubernetes.io/audit":               "privileged",
			"pod-security.kubernetes.io/enforce":             "privileged",
			"pod-security.kubernetes.io/warn":                "privileged",
			"openshift.io/cluster-monitoring":                "true",
		}
		if err := namespaces.Create(ConsumerNamespace, client.Client, labels); err != nil {
			return fmt.Errorf("could not create namespace=%s, err=%s", ConsumerNamespace, err)
		}
		securedNsCreatedByTest = true
	}

	if err := CreateConsumerServiceAccount(); err != nil {
		return err
	}

	// Grant the consumer SA permission to create TokenReviews so the
	// callback auth middleware can validate the publisher's bearer token.
	if err := createConsumerAuthDelegator(); err != nil {
		return fmt.Errorf("create auth-delegator binding: %w", err)
	}

	// Provision TLS certificates and auth resources.
	if err := ProvisionSecuredCerts(nodeNameFull); err != nil {
		return fmt.Errorf("provision secured certs: %w", err)
	}

	if err := CreateConsumerService(); err != nil {
		return err
	}

	podInstance, err := client.Client.Pods(ConsumerNamespace).Create(context.TODO(), &aPod, metav1.CreateOptions{})
	if err != nil {
		return err
	}

	if err := pods.WaitForCondition(client.Client, podInstance, corev1.ContainersReady, corev1.ConditionTrue, 5*time.Minute); err != nil {
		return err
	}

	logrus.Info("Secured PTP event consumer pod is up and running")
	return nil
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

// ClassifyUnauthResponse interprets the result of an unauthenticated
// curl probe. It is a pure function extracted for unit testing.
//   - exec error + certificate rejection in stderr → (0, nil): expected mTLS rejection
//   - exec error + empty or non-certificate stderr → (0, error): real failure
//   - no exec error + parseable HTTP status         → (status, nil)
//   - no exec error + unparseable output            → (0, error)
func ClassifyUnauthResponse(stdout, stderr string, execErr error) (int, error) {
	if execErr != nil {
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
