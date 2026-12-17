package event

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"k8s.io/client-go/kubernetes/fake"
)

func TestIsCertificateRejection(t *testing.T) {
	tests := []struct {
		name     string
		stderr   string
		expected bool
	}{
		{
			name:     "alert certificate required (OpenSSL TLSv1.3)",
			stderr:   "curl: (56) OpenSSL SSL_read: error:0A00045C:SSL routines::tlsv13 alert certificate required, errno 0",
			expected: true,
		},
		{
			name:     "bad certificate",
			stderr:   "curl: (56) OpenSSL SSL_read: ssl_read: bad certificate",
			expected: true,
		},
		{
			name:     "peer did not return a certificate",
			stderr:   "curl: (35) gnutls_handshake() failed: peer did not return a certificate",
			expected: true,
		},
		{
			name:     "generic alert handshake failure (ambiguous, must reject)",
			stderr:   "curl: (35) error:14094410:SSL routines:ssl3_read_bytes:sslv3 alert handshake failure",
			expected: false,
		},
		{
			name:     "generic sslv3 alert (ambiguous, must reject)",
			stderr:   "curl: (35) error:14094410:SSL routines:ssl3_read_bytes:sslv3 alert",
			expected: false,
		},
		{
			name:     "unrelated exit 56 (connection reset)",
			stderr:   "curl: (56) Recv failure: Connection reset by peer",
			expected: false,
		},
		{
			name:     "DNS resolution failure",
			stderr:   "curl: (6) Could not resolve host: ptp-event-publisher-service-worker.openshift-ptp.svc.cluster.local",
			expected: false,
		},
		{
			name:     "connection refused",
			stderr:   "curl: (7) Failed to connect to localhost port 9043: Connection refused",
			expected: false,
		},
		{
			name:     "timeout",
			stderr:   "curl: (28) Operation timed out after 10001 milliseconds with 0 bytes received",
			expected: false,
		},
		{
			name:     "empty stderr",
			stderr:   "",
			expected: false,
		},
		{
			name:     "exec OCI runtime error",
			stderr:   "OCI runtime exec failed: exec failed: unable to start container process: permission denied",
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsCertificateRejection(tc.stderr)
			if got != tc.expected {
				t.Errorf("IsCertificateRejection(%q) = %v, want %v", tc.stderr, got, tc.expected)
			}
		})
	}
}

func TestUnauthenticatedProbeCurlArgs(t *testing.T) {
	url := "https://publisher.openshift-ptp.svc:9043/api/ocloudNotifications/v2/subscriptions"
	args := UnauthenticatedProbeCurlArgs(url)
	// Must contain -sS (silent but show errors)
	foundSS := false
	for _, arg := range args {
		if arg == "-sS" {
			foundSS = true
		}
		if arg == "-s" {
			t.Error("UnauthenticatedProbeCurlArgs should use -sS, not bare -s")
		}
	}
	if !foundSS {
		t.Errorf("UnauthenticatedProbeCurlArgs should contain -sS, got %v", args)
	}
	if args[len(args)-1] != url {
		t.Errorf("UnauthenticatedProbeCurlArgs last arg should be the URL, got %q", args[len(args)-1])
	}
}

func TestIsTLSTrustError(t *testing.T) {
	tests := []struct {
		name     string
		stderr   string
		expected bool
	}{
		{
			name:     "tlsv1 alert unknown ca (OpenSSL)",
			stderr:   "curl: (35) error:14094418:SSL routines:ssl3_read_bytes:tlsv1 alert unknown ca",
			expected: true,
		},
		{
			name:     "tls: unknown certificate authority (Go TLS / CI log)",
			stderr:   "remote error: tls: unknown certificate authority",
			expected: true,
		},
		{
			name:     "certificate verify failed",
			stderr:   "curl: (60) SSL certificate problem: certificate verify failed",
			expected: true,
		},
		{
			name:     "unable to get local issuer certificate",
			stderr:   "curl: (60) SSL certificate problem: unable to get local issuer certificate",
			expected: true,
		},
		{
			name:     "ssl certificate problem generic",
			stderr:   "curl: (60) SSL certificate problem: self signed certificate in certificate chain",
			expected: true,
		},
		{
			name:     "connection refused (not a trust error)",
			stderr:   "curl: (7) Failed to connect to host port 9043: Connection refused",
			expected: false,
		},
		{
			name:     "timeout (not a trust error)",
			stderr:   "curl: (28) Operation timed out after 10001 milliseconds",
			expected: false,
		},
		{
			name:     "empty stderr",
			stderr:   "",
			expected: false,
		},
		{
			name:     "DNS resolution failure",
			stderr:   "curl: (6) Could not resolve host: publisher.openshift-ptp.svc.cluster.local",
			expected: false,
		},
		{
			name:     "certificate required (different scenario, not a trust error)",
			stderr:   "curl: (56) OpenSSL SSL_read: tlsv13 alert certificate required",
			expected: false,
		},
		{
			name:     "connection reset",
			stderr:   "curl: (56) Recv failure: Connection reset by peer",
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsTLSTrustError(tc.stderr)
			if got != tc.expected {
				t.Errorf("IsTLSTrustError(%q) = %v, want %v", tc.stderr, got, tc.expected)
			}
		})
	}
}

func TestIsTLSError(t *testing.T) {
	tests := []struct {
		name     string
		stderr   string
		errText  string
		expected bool
	}{
		{
			name:     "curl stderr trust error",
			stderr:   "curl: (60) SSL certificate problem: certificate verify failed",
			errText:  "",
			expected: true,
		},
		{
			name:     "exec API TLS error with empty stderr (x509)",
			stderr:   "",
			errText:  "exec.StreamWithContext failure: x509: certificate signed by unknown authority",
			expected: true,
		},
		{
			name:     "exec API TLS error with empty stderr (tls:)",
			stderr:   "",
			errText:  "tls: failed to verify certificate: x509: certificate signed by unknown authority",
			expected: true,
		},
		{
			name:     "non-TLS error with empty stderr",
			stderr:   "",
			errText:  "connection refused",
			expected: false,
		},
		{
			name:     "both empty",
			stderr:   "",
			errText:  "",
			expected: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsTLSError(tc.stderr, tc.errText)
			if got != tc.expected {
				t.Errorf("IsTLSError(%q, %q) = %v, want %v", tc.stderr, tc.errText, got, tc.expected)
			}
		})
	}
}

func TestPublisherSubscriptionsURL(t *testing.T) {
	ns := ProducerNamespace // defaults to "openshift-ptp"
	tests := []struct {
		name     string
		nodeName string
		wantURL  string
	}{
		{
			name:     "simple node name",
			nodeName: "worker",
			wantURL:  fmt.Sprintf("https://ptp-event-publisher-service-worker.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions", ns),
		},
		{
			name:     "FQDN node name (dots stripped)",
			nodeName: "master2.example.com",
			wantURL:  fmt.Sprintf("https://ptp-event-publisher-service-master2.%s.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions", ns),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := publisherSubscriptionsURL(tc.nodeName)
			if got != tc.wantURL {
				t.Errorf("publisherSubscriptionsURL(%q)\n got: %q\nwant: %q",
					tc.nodeName, got, tc.wantURL)
			}
		})
	}
}

func TestTrustProbeCurlCmd(t *testing.T) {
	url := "https://publisher.openshift-ptp.svc.cluster.local:9043/api/ocloudNotifications/v2/subscriptions"
	cmd := trustProbeCurlCmd(url)
	if len(cmd) != 3 || cmd[0] != "sh" || cmd[1] != "-c" {
		t.Fatalf("expected [sh -c <script>], got %v", cmd)
	}
	script := cmd[2]
	for _, want := range []string{
		"-sS",
		"--cert /certs/client/tls.crt",
		"--key /certs/client/tls.key",
		"--cacert /certs/ca/ca-bundle.crt",
		"Bearer",
		url,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("curl script missing %q in: %s", want, script)
		}
	}
}

func TestFindOAuthError(t *testing.T) {
	tests := []struct {
		name    string
		log     string
		wantHit bool
	}{
		{
			name:    "tokenreviews forbidden",
			log:     `time="2026-12-16T17:48:25Z" level=warning msg="OAuth token validation failed for /event: TokenReview request failed: tokenreviews.authentication.k8s.io is forbidden"`,
			wantHit: true,
		},
		{
			name:    "OAuth token validation failed",
			log:     `level=warning msg="OAuth token validation failed for /event: some error"`,
			wantHit: true,
		},
		{
			name:    "clean log",
			log:     `level=info msg="received event abc-123: {\"type\":\"event.sync\"}"` + "\n" + `level=info msg="waiting for events"`,
			wantHit: false,
		},
		{
			name:    "empty log",
			log:     "",
			wantHit: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FindOAuthError(tc.log)
			if tc.wantHit && got == "" {
				t.Errorf("FindOAuthError should have found a marker in %q", tc.log)
			}
			if !tc.wantHit && got != "" {
				t.Errorf("FindOAuthError returned %q, want empty", got)
			}
		})
	}
}

func TestClassifyUnauthResponse(t *testing.T) {
	tests := []struct {
		name       string
		stdout     string
		stderr     string
		execErr    error
		wantCode   int
		wantErr    bool
		wantErrMsg string
	}{
		{
			name:     "certificate rejection (exec error + cert stderr)",
			stdout:   "",
			stderr:   "curl: (56) OpenSSL SSL_read: tlsv13 alert certificate required",
			execErr:  fmt.Errorf("exit code 56"),
			wantCode: 0,
			wantErr:  false,
		},
		{
			name:       "exec error with empty stderr (must return error)",
			stdout:     "",
			stderr:     "",
			execErr:    fmt.Errorf("unable to upgrade connection: container not found"),
			wantCode:   0,
			wantErr:    true,
			wantErrMsg: "non-TLS error",
		},
		{
			name:       "exec error with non-certificate stderr (must return error)",
			stdout:     "",
			stderr:     "curl: (56) Recv failure: Connection reset by peer",
			execErr:    fmt.Errorf("exit code 56"),
			wantCode:   0,
			wantErr:    true,
			wantErrMsg: "non-TLS error",
		},
		{
			name:     "HTTP 401 returned",
			stdout:   "401",
			stderr:   "",
			execErr:  nil,
			wantCode: 401,
			wantErr:  false,
		},
		{
			name:     "HTTP 403 returned",
			stdout:   "403",
			stderr:   "",
			execErr:  nil,
			wantCode: 403,
			wantErr:  false,
		},
		{
			name:     "HTTP 200 returned",
			stdout:   "200",
			stderr:   "",
			execErr:  nil,
			wantCode: 200,
			wantErr:  false,
		},
		{
			name:       "unparseable output",
			stdout:     "not-a-number",
			stderr:     "",
			execErr:    nil,
			wantCode:   0,
			wantErr:    true,
			wantErrMsg: "unexpected curl output",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, err := ClassifyUnauthResponse(tc.stdout, tc.stderr, tc.execErr)
			if code != tc.wantCode {
				t.Errorf("code = %d, want %d", code, tc.wantCode)
			}
			if tc.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tc.wantErrMsg != "" && err != nil && !strings.Contains(err.Error(), tc.wantErrMsg) {
				t.Errorf("error %q should contain %q", err.Error(), tc.wantErrMsg)
			}
		})
	}
}

// fakeCleanupActions records which operations were called and allows
// injecting errors into each step.
type fakeCleanupActions struct {
	podCreated      bool
	deletePodErr    error
	waitErr         error
	releaseErr      error
	deletePodCalled bool
	waitCalled      bool
	releaseCalled   bool
}

func (f *fakeCleanupActions) PodCreatedByFixture() bool {
	return f.podCreated
}

func (f *fakeCleanupActions) DeleteConsumerPod() error {
	f.deletePodCalled = true
	return f.deletePodErr
}

func (f *fakeCleanupActions) WaitForPodTermination() error {
	f.waitCalled = true
	return f.waitErr
}

func (f *fakeCleanupActions) ReleaseClusterResources() error {
	f.releaseCalled = true
	return f.releaseErr
}

func TestRunSecuredCleanup(t *testing.T) {
	t.Run("happy path: pod created, delete+wait succeed, release called", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !f.deletePodCalled || !f.waitCalled || !f.releaseCalled {
			t.Errorf("delete=%v wait=%v release=%v; all should be true",
				f.deletePodCalled, f.waitCalled, f.releaseCalled)
		}
	})

	t.Run("pod delete non-NotFound error: release NOT called", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, deletePodErr: fmt.Errorf("connection refused")}
		err := RunSecuredCleanup(f)
		if err == nil || !strings.Contains(err.Error(), "consumer pod delete") {
			t.Errorf("expected pod delete error, got: %v", err)
		}
		if f.waitCalled || f.releaseCalled {
			t.Error("wait and release should NOT be called after delete failure")
		}
	})

	t.Run("pod termination wait failure: release NOT called", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, waitErr: fmt.Errorf("pod still exists after 60s")}
		err := RunSecuredCleanup(f)
		if err == nil || !strings.Contains(err.Error(), "termination wait") {
			t.Errorf("expected wait error, got: %v", err)
		}
		if f.releaseCalled {
			t.Error("release should NOT be called after wait failure")
		}
	})

	t.Run("pod already gone (NotFound): wait and release still called", func(t *testing.T) {
		notFound := kerrors.NewNotFound(corev1.Resource("pods"), "consumer")
		f := &fakeCleanupActions{podCreated: true, deletePodErr: notFound}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("NotFound should not be an error: %v", err)
		}
		if !f.waitCalled || !f.releaseCalled {
			t.Error("wait and release should be called after NotFound")
		}
	})

	t.Run("fixture did not create pod: skip delete+wait, release called", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: false}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if f.deletePodCalled || f.waitCalled {
			t.Error("delete and wait should NOT be called when fixture did not create the pod")
		}
		if !f.releaseCalled {
			t.Error("release should still be called")
		}
	})

	t.Run("release error propagated", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, releaseErr: fmt.Errorf("restore failed")}
		err := RunSecuredCleanup(f)
		if err == nil || !strings.Contains(err.Error(), "release cluster resources") {
			t.Errorf("expected release error, got: %v", err)
		}
	})
}

// TestBuildCleanupFunc exercises the callback returned by BuildCleanupFunc
// (the production function used by buildSecuredCleanup) with fake actions.
func TestBuildCleanupFunc(t *testing.T) {
	t.Run("wait failure propagated through callback", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, waitErr: fmt.Errorf("pod stuck terminating")}
		callback := BuildCleanupFunc(f)
		err := callback()
		if err == nil || !strings.Contains(err.Error(), "termination wait") {
			t.Errorf("callback should propagate wait error, got: %v", err)
		}
	})
	t.Run("no-pod cleanup returns nil and skips deletion", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: false}
		callback := BuildCleanupFunc(f)
		if err := callback(); err != nil {
			t.Fatalf("expected nil, got: %v", err)
		}
		if f.deletePodCalled {
			t.Error("should not delete a pod the fixture did not create")
		}
		if !f.releaseCalled {
			t.Error("release should still be called even without a pod")
		}
	})
	t.Run("release error propagated through callback", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, releaseErr: fmt.Errorf("restore failed")}
		callback := BuildCleanupFunc(f)
		err := callback()
		if err == nil || !strings.Contains(err.Error(), "release cluster resources") {
			t.Errorf("expected release error, got: %v", err)
		}
	})
}

func TestSnapshotPublisherInputs(t *testing.T) {
	t.Run("happy path: both exist", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			switch name {
			case "ptp-event-publisher-client-tls":
				return &corev1.Secret{Data: map[string][]byte{"tls.crt": []byte("cert")}}, nil
			case "ptp-event-publisher-client-ca":
				return &corev1.ConfigMap{Data: map[string]string{"ca": "bundle"}}, nil
			}
			return nil, fmt.Errorf("unknown")
		}
		s, cm, err := SnapshotPublisherInputs(get)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if s == nil || cm == nil {
			t.Fatal("expected non-nil snapshots")
		}
	})

	t.Run("both NotFound: nil snapshots, no error", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			return nil, kerrors.NewNotFound(corev1.Resource("secrets"), name)
		}
		s, cm, err := SnapshotPublisherInputs(get)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if s != nil || cm != nil {
			t.Error("expected nil snapshots for NotFound")
		}
	})

	t.Run("Secret read non-NotFound error: error returned, nothing snapshotted", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			if name == "ptp-event-publisher-client-tls" {
				return nil, fmt.Errorf("connection refused")
			}
			return &corev1.ConfigMap{}, nil
		}
		s, cm, err := SnapshotPublisherInputs(get)
		if err == nil {
			t.Fatal("expected error for non-NotFound GET failure")
		}
		if !strings.Contains(err.Error(), "snapshot publisher client Secret") {
			t.Errorf("error should mention Secret snapshot: %v", err)
		}
		if s != nil || cm != nil {
			t.Error("snapshots should be nil on error")
		}
	})

	t.Run("ConfigMap read non-NotFound error: error returned", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			if name == "ptp-event-publisher-client-ca" {
				return nil, fmt.Errorf("server timeout")
			}
			return &corev1.Secret{}, nil
		}
		_, _, err := SnapshotPublisherInputs(get)
		if err == nil {
			t.Fatal("expected error for non-NotFound GET failure")
		}
		if !strings.Contains(err.Error(), "snapshot publisher client CA") {
			t.Errorf("error should mention CA ConfigMap snapshot: %v", err)
		}
	})

	t.Run("leftover Secret with test-owner label: error returned", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			if name == "ptp-event-publisher-client-tls" {
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testOwnerLabel: testOwnerValue}},
				}, nil
			}
			return nil, kerrors.NewNotFound(corev1.Resource("configmaps"), name)
		}
		_, _, err := SnapshotPublisherInputs(get)
		if err == nil {
			t.Fatal("expected error for leftover test-owned Secret")
		}
		if !strings.Contains(err.Error(), "leftover") {
			t.Errorf("error should mention leftover: %v", err)
		}
	})

	t.Run("leftover ConfigMap with test-owner label: error returned", func(t *testing.T) {
		get := func(name string) (interface{}, error) {
			if name == "ptp-event-publisher-client-ca" {
				return &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testOwnerLabel: testOwnerValue}},
				}, nil
			}
			return &corev1.Secret{}, nil
		}
		_, _, err := SnapshotPublisherInputs(get)
		if err == nil {
			t.Fatal("expected error for leftover test-owned ConfigMap")
		}
		if !strings.Contains(err.Error(), "leftover") {
			t.Errorf("error should mention leftover: %v", err)
		}
	})
}

// TestConsecutiveFixtureSnapshot tests the full lifecycle of two consecutive
// secured fixtures against pre-existing publisher inputs:
//
//  1. Original resources (no test-owner label) → snapshot succeeds.
//  2. After provisioning, resources have test-owner label → snapshot
//     rejects as leftover.
//  3. After cleanup restores original data AND labels → second snapshot
//     succeeds (no leftover rejection).
func TestConsecutiveFixtureSnapshot(t *testing.T) {
	// --- Phase 0: Pre-existing resources without test-owner label ---
	origSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "ptp-event-publisher-client-tls",
			Labels: map[string]string{"app": "original"},
		},
		Data: map[string][]byte{"tls.crt": []byte("orig-cert")},
	}
	origCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "ptp-event-publisher-client-ca",
			Labels: map[string]string{"app": "original"},
		},
		Data: map[string]string{"ca": "orig-bundle"},
	}

	// --- Phase 1: First snapshot captures original state ---
	get1 := func(name string) (interface{}, error) {
		switch name {
		case "ptp-event-publisher-client-tls":
			return origSecret, nil
		case "ptp-event-publisher-client-ca":
			return origCM, nil
		}
		return nil, fmt.Errorf("unknown")
	}
	s1, cm1, err := SnapshotPublisherInputs(get1)
	if err != nil {
		t.Fatalf("phase 1: first snapshot should succeed: %v", err)
	}
	if s1 == nil || cm1 == nil {
		t.Fatal("phase 1: first snapshot should capture both resources")
	}
	if s1.Labels[testOwnerLabel] != "" {
		t.Error("phase 1: snapshot should not have test-owner label")
	}

	// --- Phase 2: After provisioning, resources have test-owner label ---
	// Simulate what ProvisionSecuredCerts does: add the label.
	testLabelledSecret := origSecret.DeepCopy()
	testLabelledSecret.Labels[testOwnerLabel] = testOwnerValue
	testLabelledSecret.Data = map[string][]byte{"tls.crt": []byte("test-cert")}
	testLabelledCM := origCM.DeepCopy()
	testLabelledCM.Labels[testOwnerLabel] = testOwnerValue
	testLabelledCM.Data = map[string]string{"ca": "test-bundle"}

	getLabelled := func(name string) (interface{}, error) {
		switch name {
		case "ptp-event-publisher-client-tls":
			return testLabelledSecret, nil
		case "ptp-event-publisher-client-ca":
			return testLabelledCM, nil
		}
		return nil, fmt.Errorf("unknown")
	}
	_, _, err = SnapshotPublisherInputs(getLabelled)
	if err == nil {
		t.Fatal("phase 2: snapshot of test-labelled resources should be rejected as leftover")
	}
	if !strings.Contains(err.Error(), "leftover") {
		t.Errorf("phase 2: error should mention leftover: %v", err)
	}

	// --- Phase 3: After cleanup restores original data + labels ---
	// The production restore path sets existing.Data = origSecret.Data
	// and existing.Labels = origSecret.Labels, removing the test-owner label.
	restoredSecret := origSecret.DeepCopy()
	restoredCM := origCM.DeepCopy()

	get3 := func(name string) (interface{}, error) {
		switch name {
		case "ptp-event-publisher-client-tls":
			return restoredSecret, nil
		case "ptp-event-publisher-client-ca":
			return restoredCM, nil
		}
		return nil, fmt.Errorf("unknown")
	}
	s3, cm3, err := SnapshotPublisherInputs(get3)
	if err != nil {
		t.Fatalf("phase 3: second snapshot after restore should succeed: %v", err)
	}
	if s3 == nil || cm3 == nil {
		t.Fatal("phase 3: second snapshot should capture both resources")
	}
	// Verify restored data matches originals.
	if string(s3.Data["tls.crt"]) != "orig-cert" {
		t.Errorf("phase 3: restored Secret data = %q, want %q", string(s3.Data["tls.crt"]), "orig-cert")
	}
	if s3.Labels[testOwnerLabel] != "" {
		t.Error("phase 3: restored Secret should not have test-owner label")
	}
	if cm3.Data["ca"] != "orig-bundle" {
		t.Errorf("phase 3: restored ConfigMap data = %q, want %q", cm3.Data["ca"], "orig-bundle")
	}
}

// orderedFakeActions extends fakeCleanupActions with call-order recording.
type orderedFakeActions struct {
	fakeCleanupActions
	callOrder []string
}

func (f *orderedFakeActions) PodCreatedByFixture() bool {
	return f.fakeCleanupActions.PodCreatedByFixture()
}

func (f *orderedFakeActions) DeleteConsumerPod() error {
	f.callOrder = append(f.callOrder, "deletePod")
	return f.fakeCleanupActions.DeleteConsumerPod()
}

func (f *orderedFakeActions) WaitForPodTermination() error {
	f.callOrder = append(f.callOrder, "waitPod")
	return f.fakeCleanupActions.WaitForPodTermination()
}

func (f *orderedFakeActions) ReleaseClusterResources() error {
	f.callOrder = append(f.callOrder, "release")
	return f.fakeCleanupActions.ReleaseClusterResources()
}

// TestCleanupOperationOrder verifies the operation order and pod-delete
// gating in RunSecuredCleanup via the production release path.
func TestCleanupOperationOrder(t *testing.T) {
	t.Run("created pod: deletePod -> waitPod -> release, exactly one pod delete", func(t *testing.T) {
		f := &orderedFakeActions{fakeCleanupActions: fakeCleanupActions{podCreated: true}}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"deletePod", "waitPod", "release"}
		if len(f.callOrder) != len(want) {
			t.Fatalf("callOrder = %v, want %v", f.callOrder, want)
		}
		for i, w := range want {
			if f.callOrder[i] != w {
				t.Errorf("callOrder[%d] = %q, want %q", i, f.callOrder[i], w)
			}
		}
		// Exactly one pod delete (the UID-gated path; release issues none).
		podDeletes := 0
		for _, op := range f.callOrder {
			if op == "deletePod" {
				podDeletes++
			}
		}
		if podDeletes != 1 {
			t.Errorf("expected exactly 1 pod delete, got %d", podDeletes)
		}
	})

	t.Run("no created pod: release only, no pod deletes", func(t *testing.T) {
		f := &orderedFakeActions{fakeCleanupActions: fakeCleanupActions{podCreated: false}}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"release"}
		if len(f.callOrder) != len(want) {
			t.Fatalf("callOrder = %v, want %v", f.callOrder, want)
		}
		if f.callOrder[0] != "release" {
			t.Errorf("callOrder[0] = %q, want %q", f.callOrder[0], "release")
		}
		for _, op := range f.callOrder {
			if op == "deletePod" {
				t.Error("should not delete a pod when fixture did not create one")
			}
		}
	})
}

// TestRollbackJoinsErrors verifies that rollbackAndFail joins the
// cleanup error into the setup error.
func TestRollbackJoinsErrors(t *testing.T) {
	t.Run("cleanup success: only setup error returned", func(t *testing.T) {
		cleanup := func() error { return nil }
		_, err := rollbackAndFail(cleanup, fmt.Errorf("setup failed"))
		if err == nil || !strings.Contains(err.Error(), "setup failed") {
			t.Errorf("expected setup error, got: %v", err)
		}
		if strings.Contains(err.Error(), "rollback") {
			t.Error("should not mention rollback when cleanup succeeds")
		}
	})
	t.Run("cleanup failure: both errors joined", func(t *testing.T) {
		cleanup := func() error { return fmt.Errorf("cleanup broke") }
		_, err := rollbackAndFail(cleanup, fmt.Errorf("setup failed"))
		if err == nil {
			t.Fatal("expected joined error")
		}
		if !strings.Contains(err.Error(), "setup failed") {
			t.Errorf("should contain setup error: %v", err)
		}
		if !strings.Contains(err.Error(), "cleanup broke") {
			t.Errorf("should contain cleanup error: %v", err)
		}
	})
}

// TestProdCleanupActionsWithFakeClientset tests the PRODUCTION
// prodCleanupActions through k8s.io/client-go/kubernetes/fake.
func TestProdCleanupActionsWithFakeClientset(t *testing.T) {
	ns := "test-cloud-events"
	podName := "consumer"
	podUID := types.UID("pod-uid-123")

	t.Run("created pod: exactly one UID-preconditioned delete, release after wait, no pod deletes in release", func(t *testing.T) {
		// Create a fake clientset with the consumer pod and a test-labelled SA.
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: podName, Namespace: ns, UID: podUID,
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "consumer-sa", Namespace: ns, UID: "sa-uid",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		cs := fake.NewSimpleClientset(pod, sa)

		// Record actions.
		var actions []k8stesting.Action
		cs.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
			actions = append(actions, action)
			return false, nil, nil // let the default reactor handle it
		})

		a := NewProdCleanupActions(cs, ns, podName, podUID, nil, nil)

		// DeleteConsumerPod: must use UID precondition.
		if err := a.DeleteConsumerPod(); err != nil {
			t.Fatalf("DeleteConsumerPod: %v", err)
		}

		// Find the pod delete action.
		podDeletes := 0
		for _, act := range actions {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "pods" {
				podDeletes++
				da, ok := act.(k8stesting.DeleteActionImpl)
				if !ok {
					t.Fatal("expected DeleteActionImpl")
				}
				if da.DeleteOptions.Preconditions == nil || da.DeleteOptions.Preconditions.UID == nil {
					t.Error("pod delete should have UID precondition")
				} else if *da.DeleteOptions.Preconditions.UID != podUID {
					t.Errorf("pod delete UID = %v, want %v", *da.DeleteOptions.Preconditions.UID, podUID)
				}
			}
		}
		if podDeletes != 1 {
			t.Errorf("expected exactly 1 pod delete, got %d", podDeletes)
		}

		// ReleaseClusterResources: must NOT delete pods.
		actions = nil // reset
		if err := a.ReleaseClusterResources(); err != nil {
			t.Fatalf("ReleaseClusterResources: %v", err)
		}
		for _, act := range actions {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "pods" {
				t.Error("ReleaseClusterResources should not delete pods")
			}
		}
		// Should have deleted the SA (non-pod resource).
		saDeleted := false
		for _, act := range actions {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "serviceaccounts" {
				saDeleted = true
			}
		}
		if !saDeleted {
			t.Error("ReleaseClusterResources should delete test-owned SA")
		}
	})

	t.Run("no created pod: no pod deletes at all", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		var actions []k8stesting.Action
		cs.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
			actions = append(actions, action)
			return false, nil, nil
		})

		a := NewProdCleanupActions(cs, ns, podName, "", nil, nil) // empty UID = not created
		if a.PodCreatedByFixture() {
			t.Error("should report pod not created")
		}

		// Run through RunSecuredCleanup which gates on PodCreatedByFixture.
		if err := RunSecuredCleanup(a); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, act := range actions {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "pods" {
				t.Error("should not delete any pods when fixture did not create one")
			}
		}
	})
}
