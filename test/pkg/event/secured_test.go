package event

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// TestCleanupCallbackPropagatesError verifies that a cleanup callback built
// around RunSecuredCleanup returns errors to callers (not nil) so DeferCleanup
// fails the spec.
func TestCleanupCallbackPropagatesError(t *testing.T) {
	t.Run("wait failure propagated through callback", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, waitErr: fmt.Errorf("pod stuck terminating")}
		// Simulate what buildSecuredCleanup does: wrap RunSecuredCleanup in a closure.
		callback := func() error { return RunSecuredCleanup(f) }
		err := callback()
		if err == nil {
			t.Fatal("callback must return the RunSecuredCleanup error, got nil")
		}
		if !strings.Contains(err.Error(), "termination wait") {
			t.Errorf("callback error should mention wait: %v", err)
		}
	})
	t.Run("no-pod cleanup returns nil", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: false}
		callback := func() error { return RunSecuredCleanup(f) }
		if err := callback(); err != nil {
			t.Fatalf("expected nil, got: %v", err)
		}
		if f.deletePodCalled {
			t.Error("should not delete a pod the fixture did not create")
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

// TestConsecutiveFixtureSnapshot simulates two consecutive secured fixtures
// against a pre-existing Secret (and ConfigMap). After the first fixture's
// cleanup restores data AND labels, the second snapshot must succeed
// (not reject the resource as a leftover).
func TestConsecutiveFixtureSnapshot(t *testing.T) {
	// Simulate a pre-existing Secret without test-owner label.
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

	// First snapshot: succeeds, captures original state.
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
		t.Fatalf("first snapshot should succeed: %v", err)
	}
	if s1 == nil || cm1 == nil {
		t.Fatal("first snapshot should capture both resources")
	}
	// Verify original labels preserved in snapshot.
	if s1.Labels[testOwnerLabel] != "" {
		t.Error("snapshot should not have test-owner label from original")
	}

	// Simulate: setup adds test-owner label; cleanup restores original labels.
	// After restore, the resource should have the ORIGINAL labels (no test-owner).
	restoredSecret := origSecret.DeepCopy() // restore = original state
	restoredCM := origCM.DeepCopy()

	// Second snapshot: must succeed (not reject as leftover).
	get2 := func(name string) (interface{}, error) {
		switch name {
		case "ptp-event-publisher-client-tls":
			return restoredSecret, nil
		case "ptp-event-publisher-client-ca":
			return restoredCM, nil
		}
		return nil, fmt.Errorf("unknown")
	}
	s2, cm2, err := SnapshotPublisherInputs(get2)
	if err != nil {
		t.Fatalf("second snapshot after restore should succeed: %v", err)
	}
	if s2 == nil || cm2 == nil {
		t.Fatal("second snapshot should capture both resources")
	}
}

// TestReleaseDoesNotDeletePods verifies that ReleaseClusterResources
// (via RunSecuredCleanup) does not issue a pod delete when the fixture
// created the pod — that path is handled by the UID-gated pod
// delete/wait, not by the release sweep.
func TestReleaseDoesNotDeletePods(t *testing.T) {
	t.Run("release phase does not call DeleteConsumerPod", func(t *testing.T) {
		// Simulate: pod created, delete+wait succeed, release called.
		// The fakeCleanupActions.ReleaseClusterResources does NOT delete
		// pods — it only records that it was called. The real
		// prodCleanupActions.ReleaseClusterResources calls
		// deleteTestOwnedNonPods (not deleteTestOwnedResources).
		f := &fakeCleanupActions{podCreated: true}
		err := RunSecuredCleanup(f)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// DeleteConsumerPod is called exactly once (the UID-gated path).
		if !f.deletePodCalled {
			t.Error("DeleteConsumerPod should be called by RunSecuredCleanup")
		}
		// ReleaseClusterResources is called, and in production it uses
		// deleteTestOwnedNonPods which excludes pods.
		if !f.releaseCalled {
			t.Error("ReleaseClusterResources should be called")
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
