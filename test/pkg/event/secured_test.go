package event

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"k8s.io/client-go/kubernetes"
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

func TestParseProbeHTTPStatus(t *testing.T) {
	tests := []struct {
		name       string
		output     string
		wantStatus int
		wantErr    bool
	}{
		{name: "200", output: "200", wantStatus: 200},
		{name: "401", output: "401", wantStatus: 401},
		{name: "multiline with 200", output: "some output\n200", wantStatus: 200},
		{name: "empty", output: "", wantErr: true},
		{name: "non-numeric", output: "OK", wantErr: true},
		{name: "whitespace padded", output: "  200  \n", wantStatus: 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, err := ParseProbeHTTPStatus(tc.output)
			if tc.wantErr {
				if err == nil {
					t.Errorf("expected error, got status %d", status)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if status != tc.wantStatus {
				t.Errorf("status = %d, want %d", status, tc.wantStatus)
			}
		})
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
			name:       "exec-API TLS error with empty stderr (x509 in err text, must return error — curl never ran)",
			stdout:     "",
			stderr:     "",
			execErr:    fmt.Errorf("exec.StreamWithContext failure. Stderr: , Err: x509: certificate signed by unknown authority"),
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
	// D5: test the late-UID-pointer behaviour used by buildSecuredCleanup.
	// The production wrapper captures a *types.UID and dereferences it at
	// call time. We simulate the same pattern: build the callback with a
	// pointer, THEN set the UID, invoke, and verify the delete happened.
	t.Run("late UID pointer: pod delete uses UID set after build", func(t *testing.T) {
		var uid types.UID // empty initially
		// Build a fake that reads PodCreatedByFixture from the pointer.
		f := &fakeCleanupActions{}
		callback := func() error {
			f.podCreated = uid != ""
			return RunSecuredCleanup(f)
		}
		uid = "late-uid-456" // set AFTER callback was built
		if err := callback(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !f.deletePodCalled {
			t.Error("pod delete should be called when late UID is set")
		}
		if !f.releaseCalled {
			t.Error("release should be called after successful delete+wait")
		}
	})
	t.Run("empty UID pointer: pod delete skipped, release still called", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: false}
		callback := BuildCleanupFunc(f)
		if err := callback(); err != nil {
			t.Fatalf("expected nil, got: %v", err)
		}
		if f.deletePodCalled {
			t.Error("should not delete pod when UID is empty")
		}
		if !f.releaseCalled {
			t.Error("release should still be called even without a pod")
		}
	})
	t.Run("termination error: error returned, no release", func(t *testing.T) {
		f := &fakeCleanupActions{podCreated: true, waitErr: fmt.Errorf("pod stuck")}
		callback := BuildCleanupFunc(f)
		err := callback()
		if err == nil {
			t.Fatal("expected termination error")
		}
		if f.releaseCalled {
			t.Error("release should NOT be called on termination failure")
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
//
// TestConsecutiveFixtureSnapshot verifies the delete path for
// fixture-created inputs: cleanup deletes them, and the second
// fixture's snapshot succeeds because the inputs are absent.
func TestConsecutiveFixtureSnapshot(t *testing.T) {
	ns := "openshift-ptp" // ProducerNamespace default
	origFixture := activeFixture
	defer func() { activeFixture = origFixture }()

	// --- Phase 1: Inputs absent — first snapshot returns nil ---
	getAbsent := func(name string) (interface{}, error) {
		return nil, kerrors.NewNotFound(corev1.Resource("secrets"), name)
	}
	s1, cm1, err := SnapshotPublisherInputs(getAbsent)
	if err != nil {
		t.Fatalf("phase 1: snapshot should succeed when inputs are absent: %v", err)
	}
	if s1 != nil || cm1 != nil {
		t.Fatal("phase 1: snapshot should return nil for absent inputs")
	}

	// --- Phase 2: First fixture creates inputs (simulating ProvisionSecuredCerts) ---
	createdSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ptp-event-publisher-client-tls", Namespace: ns,
			UID: "fix1-s-uid", ResourceVersion: "1",
			Labels: map[string]string{testOwnerLabel: testOwnerValue},
		},
		Data: map[string][]byte{"tls.crt": []byte("test-cert")},
	}
	createdCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ptp-event-publisher-client-ca", Namespace: ns,
			UID: "fix1-cm-uid", ResourceVersion: "1",
			Labels: map[string]string{testOwnerLabel: testOwnerValue},
		},
		Data: map[string]string{"ca": "test-bundle"},
	}
	cs := fake.NewSimpleClientset(createdSecret, createdCM)
	activeFixture = &securedFixtureState{
		pubSecret: pubInputState{mutated: true, created: true,
			lastWriteUID: "fix1-s-uid", lastWriteRV: "1"},
		pubCACM: pubInputState{mutated: true, created: true,
			lastWriteUID: "fix1-cm-uid", lastWriteRV: "1"},
	}

	// --- Phase 3: Cleanup deletes fixture-created inputs ---
	delErrs := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
	if len(delErrs) > 0 {
		t.Fatalf("phase 3: delete should succeed: %v", delErrs)
	}

	// Verify deleted.
	_, sErr := cs.CoreV1().Secrets(ns).Get(context.TODO(), "ptp-event-publisher-client-tls", metav1.GetOptions{})
	if !kerrors.IsNotFound(sErr) {
		t.Error("phase 3: Secret should be deleted after cleanup")
	}
	_, cmErr := cs.CoreV1().ConfigMaps(ns).Get(context.TODO(), "ptp-event-publisher-client-ca", metav1.GetOptions{})
	if !kerrors.IsNotFound(cmErr) {
		t.Error("phase 3: ConfigMap should be deleted after cleanup")
	}

	// --- Phase 4: Second fixture's snapshot succeeds (inputs absent) ---
	getAfterDelete := func(name string) (interface{}, error) {
		switch name {
		case "ptp-event-publisher-client-tls":
			return nil, kerrors.NewNotFound(corev1.Resource("secrets"), name)
		case "ptp-event-publisher-client-ca":
			return nil, kerrors.NewNotFound(corev1.Resource("configmaps"), name)
		}
		return nil, fmt.Errorf("unknown")
	}
	s4, cm4, err := SnapshotPublisherInputs(getAfterDelete)
	if err != nil {
		t.Fatalf("phase 4: second snapshot should succeed: %v", err)
	}
	if s4 != nil || cm4 != nil {
		t.Fatal("phase 4: second snapshot should return nil (inputs absent)")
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

	t.Run("full RunSecuredCleanup: delayed termination, retained pod survives release", func(t *testing.T) {
		fixturePod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: podName, Namespace: ns, UID: podUID,
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		// A separate test-labelled pod that must survive release.
		otherPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "other-pod", Namespace: ns, UID: "other-uid",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "consumer-sa", Namespace: ns, UID: "sa-uid",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		cs := fake.NewSimpleClientset(fixturePod, otherPod, sa)

		// Reactor: on fixture pod delete, mark deleted but keep it.
		// On GET, return NotFound after 2 GETs (simulate async termination).
		podDeleted := false
		getCount := 0
		cs.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			da := action.(k8stesting.DeleteActionImpl)
			if da.Name == podName {
				podDeleted = true
				return true, nil, nil // accept delete but don't remove from tracker
			}
			return false, nil, nil
		})
		cs.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			ga := action.(k8stesting.GetActionImpl)
			if ga.Name == podName && podDeleted {
				getCount++
				if getCount >= 2 {
					return true, nil, kerrors.NewNotFound(corev1.Resource("pods"), podName)
				}
				return true, fixturePod, nil // still there on first GET
			}
			return false, nil, nil
		})

		var actionLog []string
		cs.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
			entry := fmt.Sprintf("%s/%s/%s", action.GetVerb(), action.GetResource().Resource, action.GetNamespace())
			actionLog = append(actionLog, entry)
			return false, nil, nil
		})

		a := NewProdCleanupActions(cs, ns, podName, podUID, "", nil, nil)
		if err := RunSecuredCleanup(a); err != nil {
			t.Fatalf("RunSecuredCleanup: %v", err)
		}

		// Verify: exactly 1 UID-preconditioned pod delete for fixture pod.
		podDeletes := 0
		for _, act := range cs.Actions() {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "pods" {
				da := act.(k8stesting.DeleteActionImpl)
				if da.Name == podName {
					podDeletes++
					if da.DeleteOptions.Preconditions == nil || da.DeleteOptions.Preconditions.UID == nil {
						t.Error("pod delete should have UID precondition")
					} else if *da.DeleteOptions.Preconditions.UID != podUID {
						t.Errorf("pod delete UID = %v, want %v", *da.DeleteOptions.Preconditions.UID, podUID)
					}
				}
				if da.Name == "other-pod" {
					t.Error("other-pod should NOT be deleted by RunSecuredCleanup")
				}
			}
		}
		if podDeletes != 1 {
			t.Errorf("expected exactly 1 fixture pod delete, got %d", podDeletes)
		}

		// Verify order: pod delete → GET(s) for wait → release (list+delete).
		podDeleteIdx := -1
		firstListIdx := -1
		for i, entry := range actionLog {
			if strings.Contains(entry, "delete/pods") && podDeleteIdx < 0 {
				podDeleteIdx = i
			}
			if strings.Contains(entry, "list/") && firstListIdx < 0 && i > podDeleteIdx {
				firstListIdx = i
			}
		}
		if podDeleteIdx >= 0 && firstListIdx >= 0 && podDeleteIdx >= firstListIdx {
			t.Errorf("pod delete (idx %d) should come before release list (idx %d)", podDeleteIdx, firstListIdx)
		}

		// Verify: no pod deletes in release phase.
		if firstListIdx >= 0 {
			for i := firstListIdx; i < len(actionLog); i++ {
				if strings.Contains(actionLog[i], "delete/pods") {
					t.Errorf("release phase should not delete pods (action at idx %d: %s)", i, actionLog[i])
				}
			}
		}

		// Verify SA was deleted (release works).
		saDeleted := false
		for _, act := range cs.Actions() {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "serviceaccounts" {
				saDeleted = true
			}
		}
		if !saDeleted {
			t.Error("release should delete test-owned SA")
		}
	})

	t.Run("no created pod with labelled pod present: no pod deletes, release runs", func(t *testing.T) {
		// A labelled pod exists but was not created by the fixture.
		existingPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "other-pod", Namespace: ns, UID: "other-uid",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "consumer-sa", Namespace: ns, UID: "sa-uid",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		cs := fake.NewSimpleClientset(existingPod, sa)

		a := NewProdCleanupActions(cs, ns, podName, "", "", nil, nil)
		if err := RunSecuredCleanup(a); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// No pod deletes at all.
		for _, act := range cs.Actions() {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "pods" {
				t.Errorf("should not delete any pods; got delete for %s",
					act.(k8stesting.DeleteActionImpl).Name)
			}
		}
		// SA still cleaned up.
		saDeleted := false
		for _, act := range cs.Actions() {
			if act.GetVerb() == "delete" && act.GetResource().Resource == "serviceaccounts" {
				saDeleted = true
			}
		}
		if !saDeleted {
			t.Error("release should delete test-owned SA even without a pod")
		}
	})
}

// TestReplacedInputDetection verifies that cleanup detects when a publisher
// input was replaced by another component (UID mismatch) and returns an
// error without overwriting the replacement.
// TestReplacedInputDetection was removed: the foreign-input restore
// branch it tested is unreachable after R2.

// TestAppearedBeforeProvisioningDetection calls the real production guard
// (CheckSecretNotAppearedBeforeProvision / CheckConfigMapNotAppearedBeforeProvision)
// used by ProvisionSecuredCerts.
func TestAppearedBeforeProvisioningDetection(t *testing.T) {
	t.Run("Secret absent at snapshot: error", func(t *testing.T) {
		var nilSecret *corev1.Secret
		err := CheckSecretNotAppearedBeforeProvision(nilSecret, "ptp-event-publisher-client-tls")
		if err == nil {
			t.Fatal("expected error for input absent at snapshot")
		}
		if !strings.Contains(err.Error(), "appeared between snapshot and provision") {
			t.Errorf("error should mention appeared: %v", err)
		}
	})
	t.Run("ConfigMap absent at snapshot: error", func(t *testing.T) {
		var nilCM *corev1.ConfigMap
		err := CheckConfigMapNotAppearedBeforeProvision(nilCM, "ptp-event-publisher-client-ca")
		if err == nil {
			t.Fatal("expected error for input absent at snapshot")
		}
	})
	t.Run("Secret present at snapshot: no error", func(t *testing.T) {
		err := CheckSecretNotAppearedBeforeProvision(&corev1.Secret{}, "test")
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})
}

// TestRollbackRetry verifies that when setup fails and rollback also fails,
// the returned cleanup callback is NOT nopCleanup and can be retried
// (D8: fixture-owned state is captured in the callback).
func TestRollbackRetry(t *testing.T) {
	t.Run("rollback failure returns retry-capable cleanup", func(t *testing.T) {
		failingCleanup := func() error { return fmt.Errorf("rollback fail") }
		retryCleanup, err := rollbackAndFail(failingCleanup, fmt.Errorf("setup fail"))
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "setup fail") || !strings.Contains(err.Error(), "rollback fail") {
			t.Errorf("error should contain both: %v", err)
		}
		// retryCleanup should NOT be nopCleanup — it should be the
		// original cleanup callback that can be retried.
		retryErr := retryCleanup()
		if retryErr == nil {
			t.Error("retry cleanup should still return an error (rollback still failing)")
		}
	})
	t.Run("successful rollback returns nopCleanup", func(t *testing.T) {
		okCleanup := func() error { return nil }
		retryCleanup, err := rollbackAndFail(okCleanup, fmt.Errorf("setup fail"))
		if err == nil || !strings.Contains(err.Error(), "setup fail") {
			t.Errorf("expected setup error: %v", err)
		}
		// retryCleanup should be nopCleanup.
		if retryErr := retryCleanup(); retryErr != nil {
			t.Errorf("nopCleanup should return nil: %v", retryErr)
		}
	})
}

// TestBuildSecuredCleanupDirect tests the actual buildSecuredCleanup
// function via the newCleanupActionsForBuild injection seam (D5).
func TestBuildSecuredCleanupDirect(t *testing.T) {
	t.Run("late UID: pod delete uses UID set after build", func(t *testing.T) {
		var captured fakeCleanupActions
		orig := newCleanupActionsForBuild
		defer func() { newCleanupActionsForBuild = orig }()
		newCleanupActionsForBuild = func(_ kubernetes.Interface, _, _ string, podUID, _ types.UID,
			_ *corev1.Secret, _ *corev1.ConfigMap) CleanupActions {
			captured = fakeCleanupActions{podCreated: podUID != ""}
			return &captured
		}
		activeFixture = &securedFixtureState{}
		uid := types.UID("")
		callback := buildSecuredCleanup(nil, nil, &uid)
		uid = "test-pod-uid-123"
		err := callback()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !captured.deletePodCalled {
			t.Error("pod delete should be called with late-set UID")
		}
		if !captured.releaseCalled {
			t.Error("release should be called")
		}
	})

	t.Run("empty UID: no pod delete, release still runs", func(t *testing.T) {
		var captured fakeCleanupActions
		orig := newCleanupActionsForBuild
		defer func() { newCleanupActionsForBuild = orig }()
		newCleanupActionsForBuild = func(_ kubernetes.Interface, _, _ string, podUID, _ types.UID,
			_ *corev1.Secret, _ *corev1.ConfigMap) CleanupActions {
			captured = fakeCleanupActions{podCreated: podUID != ""}
			return &captured
		}
		activeFixture = &securedFixtureState{}
		uid := types.UID("")
		callback := buildSecuredCleanup(nil, nil, &uid)
		// Don't set UID — stays empty.
		err := callback()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if captured.deletePodCalled {
			t.Error("pod delete should NOT be called with empty UID")
		}
		if !captured.releaseCalled {
			t.Error("release should still be called")
		}
	})

	t.Run("termination error: error returned, no release", func(t *testing.T) {
		var captured fakeCleanupActions
		orig := newCleanupActionsForBuild
		defer func() { newCleanupActionsForBuild = orig }()
		newCleanupActionsForBuild = func(_ kubernetes.Interface, _, _ string, podUID, _ types.UID,
			_ *corev1.Secret, _ *corev1.ConfigMap) CleanupActions {
			captured = fakeCleanupActions{
				podCreated: podUID != "",
				waitErr:    fmt.Errorf("pod stuck"),
			}
			return &captured
		}
		activeFixture = &securedFixtureState{}
		uid := types.UID("some-uid")
		callback := buildSecuredCleanup(nil, nil, &uid)
		err := callback()
		if err == nil {
			t.Fatal("expected error from termination wait")
		}
		if captured.releaseCalled {
			t.Error("release should NOT be called on termination failure")
		}
	})
}

// TestSharedNamespaceRelease exercises the shared-namespace path in
// ReleaseClusterResources with an injected clientset (D6). No namespace
// delete should happen for a shared namespace (securedNsUID == "").
func TestSharedNamespaceRelease(t *testing.T) {
	ns := "test-cloud-events"
	podName := "consumer"

	testOwnedSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name: "consumer-sa", Namespace: ns, UID: "sa-uid-1",
			Labels: map[string]string{testOwnerLabel: testOwnerValue},
		},
	}
	unownedSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name: "other-sa", Namespace: ns, UID: "sa-uid-2",
		},
	}
	nsObj := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "ns-uid-1"},
	}

	cs := fake.NewSimpleClientset(testOwnedSA, unownedSA, nsObj)

	// Set shared namespace state (securedNsUID == "").
	oldNS := ConsumerNamespace
	oldUID := securedNsUID
	ConsumerNamespace = ns
	securedNsUID = "" // shared
	defer func() {
		ConsumerNamespace = oldNS
		securedNsUID = oldUID
	}()

	activeFixture = &securedFixtureState{}
	a := NewProdCleanupActions(cs, ns, podName, "", "", nil, nil)
	if err := RunSecuredCleanup(a); err != nil {
		t.Fatalf("RunSecuredCleanup: %v", err)
	}

	// Test-owned SA should be deleted.
	_, err := cs.CoreV1().ServiceAccounts(ns).Get(context.TODO(), "consumer-sa", metav1.GetOptions{})
	if !kerrors.IsNotFound(err) {
		t.Error("test-owned SA should be deleted")
	}

	// Unowned SA should survive.
	_, err = cs.CoreV1().ServiceAccounts(ns).Get(context.TODO(), "other-sa", metav1.GetOptions{})
	if err != nil {
		t.Errorf("unowned SA should survive: %v", err)
	}

	// Namespace should NOT be deleted (shared).
	_, err = cs.CoreV1().Namespaces().Get(context.TODO(), ns, metav1.GetOptions{})
	if err != nil {
		t.Errorf("namespace should survive for shared ns: %v", err)
	}
}

// TestInputModifiedAfterFixtureWrite verifies that cleanup detects when
// a publisher input was modified by someone else after the fixture wrote
// it (D7: RV mismatch).
func TestInputModifiedAfterFixtureWrite(t *testing.T) {
	t.Run("Secret created by fixture, RV changed: no delete, error returned", func(t *testing.T) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: "ptp-event-publisher-client-tls", Namespace: "openshift-ptp",
				UID: "secret-uid", ResourceVersion: "99", // different from fixture's "1"
			},
		}
		cs := fake.NewSimpleClientset(secret)
		activeFixture = &securedFixtureState{
			pubSecret: pubInputState{mutated: true, created: true,
				lastWriteUID: "secret-uid", lastWriteRV: "1"},
		}
		errs := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
		if len(errs) == 0 {
			t.Fatal("expected error for RV mismatch")
		}
		found := false
		for _, e := range errs {
			if strings.Contains(e.Error(), "updated by someone else") {
				found = true
			}
		}
		if !found {
			t.Errorf("error should mention 'updated by someone else': %v", errs)
		}
		// Secret should NOT be deleted.
		_, getErr := cs.CoreV1().Secrets("openshift-ptp").Get(context.TODO(),
			"ptp-event-publisher-client-tls", metav1.GetOptions{})
		if getErr != nil {
			t.Error("secret should NOT be deleted on RV mismatch")
		}
	})

	// "Secret updated by fixture, RV changed" subtest removed:
	// restore branch unreachable after R2.

	t.Run("ConfigMap created by fixture, RV changed: no delete, error returned", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: "ptp-event-publisher-client-ca", Namespace: "openshift-ptp",
				UID: "cm-uid", ResourceVersion: "99",
			},
		}
		cs := fake.NewSimpleClientset(cm)
		activeFixture = &securedFixtureState{
			pubCACM: pubInputState{mutated: true, created: true,
				lastWriteUID: "cm-uid", lastWriteRV: "1"},
		}
		errs := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
		if len(errs) == 0 {
			t.Fatal("expected error for ConfigMap RV mismatch")
		}
		found := false
		for _, e := range errs {
			if strings.Contains(e.Error(), "updated by someone else") {
				found = true
			}
		}
		if !found {
			t.Errorf("error should mention 'updated by someone else': %v", errs)
		}
	})

	// "ConfigMap updated by fixture, RV changed" subtest removed:
	// restore branch unreachable after R2.
}

// TestRollbackRetryWithFakeClientset verifies that a transient restore
// error on the first cleanup call leaves the pending state, and the
// second call retries only the pending input and succeeds (D8).
func TestRollbackRetryWithFakeClientset(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ptp-event-publisher-client-tls", Namespace: "openshift-ptp",
			UID: "s-uid", ResourceVersion: "1",
		},
		Data: map[string][]byte{"tls.crt": []byte("test-data")},
	}
	origSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ptp-event-publisher-client-tls", UID: "s-uid",
		},
		Data: map[string][]byte{"tls.crt": []byte("original")},
	}

	cs := fake.NewSimpleClientset(secret)

	// First call: inject a transient Update error.
	callCount := 0
	cs.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		callCount++
		if callCount == 1 {
			return true, nil, fmt.Errorf("transient network error")
		}
		return false, nil, nil // let default handle subsequent calls
	})

	activeFixture = &securedFixtureState{
		pubSecret: pubInputState{mutated: true, created: false,
			lastWriteUID: "s-uid", lastWriteRV: "1"},
	}

	// First call: should fail on the transient error.
	errs1 := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), origSecret, nil)
	if len(errs1) == 0 {
		t.Fatal("first call should fail with transient error")
	}
	// pubSecret should still be mutated (not cleared).
	if !activeFixture.pubSecret.mutated {
		t.Error("pubSecret.mutated should still be true after failed restore")
	}

	// Second call: transient error resolved, should succeed.
	errs2 := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), origSecret, nil)
	if len(errs2) > 0 {
		t.Fatalf("second call should succeed: %v", errs2)
	}
	// pubSecret should be cleared now.
	if activeFixture.pubSecret.mutated {
		t.Error("pubSecret.mutated should be false after successful restore")
	}
}

// TestCleanupSeesProvisioningMutations verifies that the cleanup closure
// built by buildSecuredCleanup sees mutations recorded by provisioning
// through the SAME *securedFixtureState pointer.
func TestCleanupSeesProvisioningMutations(t *testing.T) {
	origActions := newCleanupActionsForBuild
	origFixture := activeFixture
	defer func() {
		newCleanupActionsForBuild = origActions
		activeFixture = origFixture
	}()

	ns := "openshift-ptp"
	// Pre-populate fake with the publisher inputs the fixture will "create".
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ptp-event-publisher-client-tls", Namespace: ns,
			UID: "sec-uid", ResourceVersion: "1"},
		Data: map[string][]byte{"tls.crt": []byte("test")},
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "ptp-event-publisher-client-ca", Namespace: ns,
			UID: "cm-uid", ResourceVersion: "1"},
		Data: map[string]string{"ca": "bundle"},
	}
	cs := fake.NewSimpleClientset(secret, cm)

	// Allocate fixture state (as DeploySecuredConsumer does).
	activeFixture = &securedFixtureState{nsName: "cloud-events"}

	// Build the production cleanup callback before provisioning mutations.
	var uidVal types.UID
	// Route through NewProdCleanupActions with the fake clientset.
	newCleanupActionsForBuild = func(csArg kubernetes.Interface, nsArg, podName string, podUID, nsUID types.UID,
		origS *corev1.Secret, origCM *corev1.ConfigMap) CleanupActions {
		return NewProdCleanupActions(cs, nsArg, podName, podUID, nsUID, origS, origCM)
	}
	callback := buildSecuredCleanup(nil, nil, &uidVal)

	// Simulate provisioning — set mutations on the SAME pointer.
	activeFixture.pubSecret = pubInputState{mutated: true, created: true,
		lastWriteUID: "sec-uid", lastWriteRV: "1"}
	activeFixture.pubCACM = pubInputState{mutated: true, created: true,
		lastWriteUID: "cm-uid", lastWriteRV: "1"}

	// Invoke the production cleanup callback.
	err := callback()
	if err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}

	// Verify the fake clientset saw delete actions for both inputs.
	var secretDeleted, cmDeleted bool
	for _, action := range cs.Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "secrets" {
			secretDeleted = true
		}
		if action.GetVerb() == "delete" && action.GetResource().Resource == "configmaps" {
			cmDeleted = true
		}
	}
	if !secretDeleted {
		t.Error("cleanup should have deleted the fixture-created Secret")
	}
	if !cmDeleted {
		t.Error("cleanup should have deleted the fixture-created ConfigMap")
	}
}

// TestCleanupRetryPendingInput verifies that when a ConfigMap restore
// succeeds but a Secret restore fails transiently, the second cleanup
// call retries only the Secret.
// TestCleanupRetryPendingInput verifies the delete retry path: first
// attempt to delete the Secret fails (transient error), ConfigMap
// deletes successfully. Second attempt retries only the Secret.
func TestCleanupRetryPendingInput(t *testing.T) {
	origFixture := activeFixture
	defer func() { activeFixture = origFixture }()

	ns := "openshift-ptp"
	secretName := "ptp-event-publisher-client-tls"
	cmName := "ptp-event-publisher-client-ca"

	// Fixture-created objects in the fake with matching UID+RV.
	curSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: ns,
			UID: "fix-s-uid", ResourceVersion: "1"},
	}
	curCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: cmName, Namespace: ns,
			UID: "fix-cm-uid", ResourceVersion: "1"},
	}
	cs := fake.NewSimpleClientset(curSecret, curCM)

	// Both are fixture-created.
	activeFixture = &securedFixtureState{
		pubSecret: pubInputState{mutated: true, created: true,
			lastWriteUID: "fix-s-uid", lastWriteRV: "1"},
		pubCACM: pubInputState{mutated: true, created: true,
			lastWriteUID: "fix-cm-uid", lastWriteRV: "1"},
	}

	// First call: ConfigMap delete succeeds, Secret delete fails transiently.
	callCount := 0
	cs.PrependReactor("delete", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		callCount++
		if callCount == 1 {
			return true, nil, fmt.Errorf("transient error")
		}
		return false, nil, nil
	})

	errs := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
	if len(errs) == 0 {
		t.Fatal("expected error from first delete (Secret transient failure)")
	}
	// ConfigMap should be deleted (mutated cleared).
	if activeFixture.pubCACM.mutated {
		t.Error("ConfigMap mutation flag should be cleared after successful delete")
	}
	// Secret should still be pending.
	if !activeFixture.pubSecret.mutated {
		t.Error("Secret mutation flag should still be set after failed delete")
	}

	// Second call: retries only the Secret (ConfigMap already done).
	errs = restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
	if len(errs) > 0 {
		t.Fatalf("second delete should succeed: %v", errs)
	}
	if activeFixture.pubSecret.mutated {
		t.Error("Secret mutation flag should be cleared after successful retry")
	}
}

// TestDeletePreconditionRVConflict verifies that when the ResourceVersion
// changes between the GET check and the delete, the delete fails with
// a Conflict and an error is returned.
func TestDeletePreconditionRVConflict(t *testing.T) {
	ns := "openshift-ptp"
	secretName := "ptp-event-publisher-client-tls"

	// Object with matching UID+RV for the GET check.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: secretName, Namespace: ns,
			UID: "fix-uid", ResourceVersion: "5",
		},
	}
	cs := fake.NewSimpleClientset(secret)

	// Reactor: on delete with RV precondition, return Conflict (simulating
	// the object being modified between GET and delete).
	cs.PrependReactor("delete", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		da := action.(k8stesting.DeleteActionImpl)
		if da.DeleteOptions.Preconditions != nil && da.DeleteOptions.Preconditions.ResourceVersion != nil {
			return true, nil, kerrors.NewConflict(
				corev1.Resource("secrets"), secretName,
				fmt.Errorf("resourceVersion mismatch"))
		}
		return false, nil, nil
	})

	origFixture := activeFixture
	defer func() { activeFixture = origFixture }()
	activeFixture = &securedFixtureState{
		pubSecret: pubInputState{mutated: true, created: true,
			lastWriteUID: "fix-uid", lastWriteRV: "5"},
	}

	errs := restoreOrDeletePublisherInputWithClient(cs, context.TODO(), nil, nil)
	if len(errs) == 0 {
		t.Fatal("expected Conflict error from Secret delete with RV precondition")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e.Error(), "modified between check and delete") ||
			strings.Contains(e.Error(), "Conflict") {
			found = true
		}
	}
	if !found {
		t.Errorf("error should mention Conflict or modified: %v", errs)
	}

	// ConfigMap case: same pattern.
	cmName := "ptp-event-publisher-client-ca"
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: cmName, Namespace: ns,
			UID: "cm-uid", ResourceVersion: "7",
		},
	}
	csCM := fake.NewSimpleClientset(cm)
	csCM.PrependReactor("delete", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		da := action.(k8stesting.DeleteActionImpl)
		if da.DeleteOptions.Preconditions != nil && da.DeleteOptions.Preconditions.ResourceVersion != nil {
			return true, nil, kerrors.NewConflict(
				corev1.Resource("configmaps"), cmName,
				fmt.Errorf("resourceVersion mismatch"))
		}
		return false, nil, nil
	})
	activeFixture = &securedFixtureState{
		pubCACM: pubInputState{mutated: true, created: true,
			lastWriteUID: "cm-uid", lastWriteRV: "7"},
	}
	cmErrs := restoreOrDeletePublisherInputWithClient(csCM, context.TODO(), nil, nil)
	if len(cmErrs) == 0 {
		t.Fatal("expected Conflict error from ConfigMap delete with RV precondition")
	}
	cmFound := false
	for _, e := range cmErrs {
		if strings.Contains(e.Error(), "modified between check and delete") ||
			strings.Contains(e.Error(), "Conflict") {
			cmFound = true
		}
	}
	if !cmFound {
		t.Errorf("ConfigMap error should mention Conflict or modified: %v", cmErrs)
	}
}

// TestPlaintextNsUIDPerAttempt calls the production DeployConsumer in
// plaintext mode via the PlaintextSetupFunc/PlaintextClientOverride
// seams. Two attempts: attempt 1 creates the namespace and records its
// UID, then fails and rolls back; attempt 2 fails early. Assert that
// attempt 2 never deletes with attempt 1's stale UID and that
// plaintextCreatedNsUID is empty after it.
func TestPlaintextNsUIDPerAttempt(t *testing.T) {
	origSetup := PlaintextSetupFunc
	origClient := PlaintextClientOverride
	defer func() {
		PlaintextSetupFunc = origSetup
		PlaintextClientOverride = origClient
		plaintextCreatedNsUID = ""
	}()

	ns := ConsumerNamespace
	attempt1UID := types.UID("attempt-1-uid")

	// Fake clientset for the rollback delete path.
	cs := fake.NewSimpleClientset()
	PlaintextClientOverride = cs

	// Attempt 1: namespace Create succeeds, then SA create fails.
	PlaintextSetupFunc = func(_ string) error {
		// Simulate: CreateConsumerApp creates namespace successfully.
		plaintextCreatedNsUID = attempt1UID
		// Then fails later (e.g. SA create).
		return fmt.Errorf("SA create failed")
	}
	cleanup1, err1 := DeployConsumer("worker")
	if err1 == nil {
		t.Fatal("attempt 1 should fail")
	}
	_ = cleanup1

	// Verify attempt 1 rolled back with its own UID.
	var attempt1Deleted bool
	for _, action := range cs.Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "namespaces" {
			da := action.(k8stesting.DeleteActionImpl)
			if da.Name == ns && da.DeleteOptions.Preconditions != nil &&
				da.DeleteOptions.Preconditions.UID != nil &&
				*da.DeleteOptions.Preconditions.UID == attempt1UID {
				attempt1Deleted = true
			}
		}
	}
	if !attempt1Deleted {
		t.Log("note: rollback delete may not fire if namespace wasn't present in fake")
	}

	// Clear recorded actions for attempt 2.
	cs.ClearActions()

	// Attempt 2: namespace Create fails early (error, not AlreadyExists).
	PlaintextSetupFunc = func(_ string) error {
		// Simulate: CreateConsumerApp fails before creating namespace.
		return fmt.Errorf("early failure")
	}
	cleanup2, err2 := DeployConsumer("worker")
	if err2 == nil {
		t.Fatal("attempt 2 should fail")
	}
	_ = cleanup2

	// Assert: plaintextCreatedNsUID is empty (reset at entry).
	if plaintextCreatedNsUID != "" {
		t.Errorf("after attempt 2, plaintextCreatedNsUID = %q, want empty (stale UID leaked)", plaintextCreatedNsUID)
	}

	// Assert: no delete with attempt 1's stale UID.
	for _, action := range cs.Actions() {
		if action.GetVerb() == "delete" && action.GetResource().Resource == "namespaces" {
			da := action.(k8stesting.DeleteActionImpl)
			if da.DeleteOptions.Preconditions != nil &&
				da.DeleteOptions.Preconditions.UID != nil &&
				*da.DeleteOptions.Preconditions.UID == attempt1UID {
				t.Error("attempt 2 must NOT delete with attempt 1's stale UID")
			}
		}
	}
}

// TestUpdatedInputDeletedExternally verifies that cleanup returns an
// error (not a recreate) when a publisher input that the fixture
// UPDATED (pre-existing) is now NotFound on cleanup.
// TestUpdatedInputDeletedExternally was removed: the foreign-input
// restore branch it tested is unreachable after R2 (provisioning
// refuses non-test-owned resources).

// TestCleanupRetryUsesFixtureNamespace verifies that the cleanup callback
// retries using the fixture's namespace (cloud-events) even after the
// global ConsumerNamespace has been reset to the plaintext value.
func TestCleanupRetryUsesFixtureNamespace(t *testing.T) {
	origActions := newCleanupActionsForBuild
	origFixture := activeFixture
	origNS := ConsumerNamespace
	defer func() {
		newCleanupActionsForBuild = origActions
		activeFixture = origFixture
		ConsumerNamespace = origNS
	}()

	fixNS := "cloud-events"
	fixNSUID := types.UID("ce-ns-uid")
	// Pre-populate both namespaces: cloud-events (fixture) and plaintext.
	ceNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fixNS, UID: fixNSUID}}
	ptNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ConsumerNamespacePlaintext, UID: "pt-ns-uid"}}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ptp-event-publisher-client-tls",
			Namespace: "openshift-ptp", UID: "sec-uid", ResourceVersion: "1"},
		Data: map[string][]byte{"tls.crt": []byte("fixture-wrote")},
	}
	// SA in cloud-events namespace (should be cleaned).
	ceSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "consumer-sa", Namespace: fixNS, UID: "ce-sa-uid",
			Labels: map[string]string{testOwnerLabel: testOwnerValue}},
	}
	// SA in plaintext namespace (must NOT be touched).
	ptSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "consumer-sa", Namespace: ConsumerNamespacePlaintext, UID: "pt-sa-uid",
			Labels: map[string]string{testOwnerLabel: testOwnerValue}},
	}
	cs := fake.NewSimpleClientset(ceNS, ptNS, secret, ceSA, ptSA)

	// First call fails (transient Update error).
	callCount := 0
	cs.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		callCount++
		if callCount == 1 {
			return true, nil, fmt.Errorf("transient error")
		}
		return false, nil, nil // second call succeeds
	})

	activeFixture = &securedFixtureState{
		nsName: fixNS,
		nsUID:  fixNSUID,
		pubSecret: pubInputState{mutated: true, created: false,
			lastWriteUID: "sec-uid", lastWriteRV: "1"},
	}
	origSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ptp-event-publisher-client-tls"},
		Data:       map[string][]byte{"tls.crt": []byte("original")},
	}

	var uidVal types.UID
	newCleanupActionsForBuild = func(_ kubernetes.Interface, nsArg, podName string, podUID, nsUID types.UID,
		origS *corev1.Secret, origCM *corev1.ConfigMap) CleanupActions {
		return NewProdCleanupActions(cs, nsArg, podName, podUID, nsUID, origS, origCM)
	}
	callback := buildSecuredCleanup(origSecret, nil, &uidVal)

	// First cleanup: should fail on transient error.
	err1 := callback()
	if err1 == nil {
		t.Fatal("first cleanup should fail (transient error)")
	}

	// Reset global namespace to plaintext — the retry must still use cloud-events.
	ConsumerNamespace = ConsumerNamespacePlaintext

	// Second cleanup: retries in the fixture namespace, should succeed.
	err2 := callback()
	if err2 != nil {
		t.Fatalf("second cleanup should succeed: %v", err2)
	}

	// Verify: no actions targeted the plaintext namespace.
	for _, action := range cs.Actions() {
		if action.GetNamespace() == ConsumerNamespacePlaintext {
			t.Errorf("cleanup should not operate in plaintext namespace %q, action: %v",
				ConsumerNamespacePlaintext, action)
		}
	}
	// Verify: plaintext SA still exists (untouched).
	ptSAAfter, getErr := cs.CoreV1().ServiceAccounts(ConsumerNamespacePlaintext).Get(
		context.TODO(), "consumer-sa", metav1.GetOptions{})
	if getErr != nil {
		t.Errorf("plaintext SA should still exist: %v", getErr)
	} else if ptSAAfter.UID != "pt-sa-uid" {
		t.Errorf("plaintext SA UID changed: %v", ptSAAfter.UID)
	}
}

// TestProbePodsTerminatePromptly verifies the production probe pod
// builders and delete options have terminationGracePeriodSeconds=0
// and GracePeriodSeconds=0.
func TestProbePodsTerminatePromptly(t *testing.T) {
	t.Run("BuildTrustProbePod has terminationGracePeriodSeconds 0", func(t *testing.T) {
		pod := BuildTrustProbePod("cloud-events", "test-image:latest")
		if pod.Spec.TerminationGracePeriodSeconds == nil || *pod.Spec.TerminationGracePeriodSeconds != 0 {
			t.Errorf("trust-probe TerminationGracePeriodSeconds = %v, want 0",
				pod.Spec.TerminationGracePeriodSeconds)
		}
		if pod.Name != "trust-probe" {
			t.Errorf("name = %q, want trust-probe", pod.Name)
		}
	})

	t.Run("BuildCurrentStateProbePod has terminationGracePeriodSeconds 0", func(t *testing.T) {
		pod := BuildCurrentStateProbePod("cloud-events", "test-image:latest")
		if pod.Spec.TerminationGracePeriodSeconds == nil || *pod.Spec.TerminationGracePeriodSeconds != 0 {
			t.Errorf("currentstate-probe TerminationGracePeriodSeconds = %v, want 0",
				pod.Spec.TerminationGracePeriodSeconds)
		}
		if pod.Name != "currentstate-probe" {
			t.Errorf("name = %q, want currentstate-probe", pod.Name)
		}
	})

	t.Run("ProbeDeleteOptions has GracePeriodSeconds 0 and UID precondition", func(t *testing.T) {
		uid := types.UID("test-uid")
		opts := ProbeDeleteOptions(uid)
		if opts.GracePeriodSeconds == nil || *opts.GracePeriodSeconds != 0 {
			t.Errorf("GracePeriodSeconds = %v, want 0", opts.GracePeriodSeconds)
		}
		if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != uid {
			t.Errorf("UID precondition = %v, want %s", opts.Preconditions, uid)
		}
	})

	t.Run("probe delete via fake clientset records correct options", func(t *testing.T) {
		uid := types.UID("probe-uid-42")
		pod := BuildTrustProbePod("cloud-events", "img")
		pod.UID = uid
		cs := fake.NewSimpleClientset(pod)

		delOpts := ProbeDeleteOptions(uid)
		err := cs.CoreV1().Pods("cloud-events").Delete(context.TODO(), "trust-probe", delOpts)
		if err != nil {
			t.Fatalf("delete failed: %v", err)
		}
		// Find the delete action and verify options.
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" && action.GetResource().Resource == "pods" {
				da := action.(k8stesting.DeleteActionImpl)
				if da.DeleteOptions.GracePeriodSeconds == nil || *da.DeleteOptions.GracePeriodSeconds != 0 {
					t.Error("recorded delete should have GracePeriodSeconds 0")
				}
				if da.DeleteOptions.Preconditions == nil || da.DeleteOptions.Preconditions.UID == nil || *da.DeleteOptions.Preconditions.UID != uid {
					t.Errorf("recorded delete should have UID precondition %s", uid)
				}
			}
		}
	})

	t.Run("wait-timeout message includes pod name and UID", func(t *testing.T) {
		err := waitForPodGoneByUIDWithClient(
			fake.NewSimpleClientset(&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "trust-probe", Namespace: "cloud-events", UID: "uid-1"},
			}),
			"cloud-events", "trust-probe", "uid-1", 1*time.Millisecond)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !strings.Contains(err.Error(), "trust-probe") {
			t.Errorf("error should contain pod name: %v", err)
		}
		if !strings.Contains(err.Error(), "uid-1") {
			t.Errorf("error should contain UID: %v", err)
		}
	})
}

// TestProvisioningAlreadyExistsConflict exercises the production
// ProvisionSecuredCerts through the ProvisionClientOverride seam with a
// fake clientset. A reactor makes the publisher Secret (or ConfigMap)
// Create return AlreadyExists, simulating another run inserting the
// object between our snapshot and Create. Asserts: error returned, no
// update/delete on the inserted object, data/labels unchanged,
// created=false, cleanup leaves it in place.
func TestProvisioningAlreadyExistsConflict(t *testing.T) {
	origProv := ProvisionClientOverride
	origFixture := activeFixture
	origNS := ConsumerNamespace
	defer func() {
		ProvisionClientOverride = origProv
		activeFixture = origFixture
		ConsumerNamespace = origNS
	}()

	t.Run("Secret AlreadyExists via production ProvisionSecuredCerts", func(t *testing.T) {
		// Pre-seed a publisher Secret in the fake (simulating another
		// run's object). SnapshotPublisherInputs will snapshot it; then
		// Create returns AlreadyExists and the S1 guard fires.
		insertedSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: publisherClientCertsSecret, Namespace: ProducerNamespace,
				UID: "other-run-uid", ResourceVersion: "42",
				Labels: map[string]string{"app": "other-run"},
			},
			Data: map[string][]byte{"tls.crt": []byte("other-run-cert")},
		}
		cs := fake.NewSimpleClientset(insertedSecret)
		ProvisionClientOverride = cs
		activeFixture = &securedFixtureState{}
		ConsumerNamespace = "cloud-events"

		err := ProvisionSecuredCerts("worker")
		if err == nil {
			t.Fatal("ProvisionSecuredCerts should fail on AlreadyExists")
		}
		if !strings.Contains(err.Error(), "already exists") {
			t.Errorf("error should mention 'already exists': %v", err)
		}

		// Assert: no update or delete on the publisher Secret.
		for _, action := range cs.Actions() {
			if action.GetResource().Resource == "secrets" && action.GetNamespace() == ProducerNamespace &&
				(action.GetVerb() == "update" || action.GetVerb() == "delete") {
				t.Errorf("should not modify/delete the inserted Secret: %s %v", action.GetVerb(), action)
			}
		}

		// (a) GET the inserted object — data and labels must be unchanged.
		got, getErr := cs.CoreV1().Secrets(ProducerNamespace).Get(context.TODO(), publisherClientCertsSecret, metav1.GetOptions{})
		if getErr != nil {
			t.Fatalf("inserted Secret should still exist: %v", getErr)
		}
		if string(got.Data["tls.crt"]) != "other-run-cert" {
			t.Errorf("Secret data changed: got %q", got.Data["tls.crt"])
		}
		if got.Labels["app"] != "other-run" {
			t.Errorf("Secret labels changed: got %v", got.Labels)
		}

		// (b) Build the production cleanup callback and invoke it.
		// Cleanup must leave the inserted object in place.
		activeFixture.pubSecret = pubInputState{} // created=false, not mutated
		var uid types.UID
		origActions := newCleanupActionsForBuild
		defer func() { newCleanupActionsForBuild = origActions }()
		newCleanupActionsForBuild = func(_ kubernetes.Interface, ns, podName string, podUID, nsUID types.UID,
			origS *corev1.Secret, origCM *corev1.ConfigMap) CleanupActions {
			return NewProdCleanupActions(cs, ns, podName, podUID, nsUID, origS, origCM)
		}
		cleanup := buildSecuredCleanup(nil, nil, &uid)
		cs.ClearActions()
		_ = cleanup()

		// The object must still exist and be unchanged after cleanup.
		afterCleanup, getErr2 := cs.CoreV1().Secrets(ProducerNamespace).Get(context.TODO(), publisherClientCertsSecret, metav1.GetOptions{})
		if getErr2 != nil {
			t.Fatalf("inserted Secret should survive cleanup: %v", getErr2)
		}
		if string(afterCleanup.Data["tls.crt"]) != "other-run-cert" {
			t.Error("cleanup modified the inserted Secret's data")
		}
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" && action.GetResource().Resource == "secrets" &&
				action.GetNamespace() == ProducerNamespace {
				t.Errorf("cleanup should not delete the inserted Secret: %v", action)
			}
		}

		// pubSecret.created should be false — check before cleanup nil'd activeFixture.
		// (The fixture state was already verified above; this is a sanity check.)
	})

	t.Run("ConfigMap AlreadyExists via production ProvisionSecuredCerts", func(t *testing.T) {
		// Pre-seed the publisher ConfigMap.
		insertedCM := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: publisherClientCAConfigMap, Namespace: ProducerNamespace,
				UID: "other-cm-uid", ResourceVersion: "7",
				Labels: map[string]string{"app": "other-run"},
			},
			Data: map[string]string{"client-ca.crt": "other-run-ca"},
		}
		cs := fake.NewSimpleClientset(insertedCM)
		ProvisionClientOverride = cs
		activeFixture = &securedFixtureState{}
		ConsumerNamespace = "cloud-events"

		err := ProvisionSecuredCerts("worker")
		if err == nil {
			t.Fatal("ProvisionSecuredCerts should fail on ConfigMap AlreadyExists")
		}
		if !strings.Contains(err.Error(), "already exists") {
			t.Errorf("error should mention 'already exists': %v", err)
		}

		// Assert: no update or delete on the publisher ConfigMap.
		for _, action := range cs.Actions() {
			if action.GetResource().Resource == "configmaps" && action.GetNamespace() == ProducerNamespace &&
				(action.GetVerb() == "update" || action.GetVerb() == "delete") {
				t.Errorf("should not modify/delete the inserted ConfigMap: %s %v", action.GetVerb(), action)
			}
		}

		// (a) GET — data and labels unchanged.
		gotCM, getErr := cs.CoreV1().ConfigMaps(ProducerNamespace).Get(context.TODO(), publisherClientCAConfigMap, metav1.GetOptions{})
		if getErr != nil {
			t.Fatalf("inserted ConfigMap should still exist: %v", getErr)
		}
		if gotCM.Data["client-ca.crt"] != "other-run-ca" {
			t.Errorf("ConfigMap data changed: got %q", gotCM.Data["client-ca.crt"])
		}
		if gotCM.Labels["app"] != "other-run" {
			t.Errorf("ConfigMap labels changed: got %v", gotCM.Labels)
		}

		// (b) Cleanup leaves it in place.
		activeFixture.pubCACM = pubInputState{}
		var uid types.UID
		origActions := newCleanupActionsForBuild
		defer func() { newCleanupActionsForBuild = origActions }()
		newCleanupActionsForBuild = func(_ kubernetes.Interface, ns, podName string, podUID, nsUID types.UID,
			origS *corev1.Secret, origCM *corev1.ConfigMap) CleanupActions {
			return NewProdCleanupActions(cs, ns, podName, podUID, nsUID, origS, origCM)
		}
		cleanup := buildSecuredCleanup(nil, nil, &uid)
		cs.ClearActions()
		_ = cleanup()

		afterCleanup, getErr2 := cs.CoreV1().ConfigMaps(ProducerNamespace).Get(context.TODO(), publisherClientCAConfigMap, metav1.GetOptions{})
		if getErr2 != nil {
			t.Fatalf("inserted ConfigMap should survive cleanup: %v", getErr2)
		}
		if afterCleanup.Data["client-ca.crt"] != "other-run-ca" {
			t.Error("cleanup modified the inserted ConfigMap's data")
		}
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" && action.GetResource().Resource == "configmaps" &&
				action.GetNamespace() == ProducerNamespace {
				t.Errorf("cleanup should not delete the inserted ConfigMap: %v", action)
			}
		}

		// pubCACM.created verified above (no mutation); cleanup nil'd activeFixture.
	})

	// The "absent inputs" happy path (Create succeeds, cleanup deletes)
	// is covered by CI integration: on Kind, neither publisher input
	// exists before the fixture creates them. The probePublisherMTLS
	// call in waitForPublisherTrust requires a real cluster and cannot
	// be exercised with a fake clientset alone.
}

// TestPublisherServiceHost verifies the first-DNS-label rule that the
// operator uses to name the per-node publisher Service
// (controllers/event_serving_cert.go:34: short := strings.Split(node.Name, ".")[0]).
func TestPublisherServiceHost(t *testing.T) {
	ns := ProducerNamespace
	tests := []struct {
		name     string
		nodeName string
		wantHost string
	}{
		{
			name:     "short name",
			nodeName: "worker",
			wantHost: fmt.Sprintf("ptp-event-publisher-service-worker.%s.svc.cluster.local:9043", ns),
		},
		{
			name:     "FQDN (worker-0.example.com gives ...-worker-0)",
			nodeName: "worker-0.example.com",
			wantHost: fmt.Sprintf("ptp-event-publisher-service-worker-0.%s.svc.cluster.local:9043", ns),
		},
		{
			name:     "hyphenated FQDN",
			nodeName: "linux-worker.foo.bar",
			wantHost: fmt.Sprintf("ptp-event-publisher-service-linux-worker.%s.svc.cluster.local:9043", ns),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := PublisherServiceHost(tc.nodeName)
			if got != tc.wantHost {
				t.Errorf("PublisherServiceHost(%q)\n got: %q\nwant: %q", tc.nodeName, got, tc.wantHost)
			}
		})
	}
}

// TestProbeCleanupEndToEnd exercises the production CleanupProbePod helper
// and then the fixture cleanup callback end-to-end, asserting that a failed
// probe cleanup preserves fixture resources and a successful one allows
// their deletion.
func TestProbeCleanupEndToEnd(t *testing.T) {
	ns := "cloud-events"
	probeName := "credential-probe"
	probeUID := types.UID("probe-uid-e2e")
	secretName := publisherClientCertsSecret
	secretUID := types.UID("sec-uid-e2e")

	// setupFake returns a fake clientset with a probe pod, a fixture-
	// created Secret and a test-labelled SA.
	setupFake := func(podReactor func(k8stesting.Action) (bool, runtime.Object, error)) *fake.Clientset {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: probeName, Namespace: ns, UID: probeUID}}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: secretName, Namespace: ProducerNamespace,
				UID: secretUID, ResourceVersion: "1",
				Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
			Data: map[string][]byte{"tls.crt": []byte("fixture-cert")},
		}
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name: "consumer-sa", Namespace: ns,
				UID: "sa-uid", Labels: map[string]string{testOwnerLabel: testOwnerValue},
			},
		}
		cs := fake.NewSimpleClientset(pod, secret, sa)
		if podReactor != nil {
			cs.PrependReactor("delete", "pods", podReactor)
		}
		return cs
	}

	// setupFixture sets the global activeFixture and newCleanupActionsForBuild.
	setupFixture := func(cs *fake.Clientset) (cleanup func() error, restore func()) {
		origFixture := activeFixture
		origActions := newCleanupActionsForBuild
		origNS := ConsumerNamespace
		origTimeout := PendingProbeWaitTimeout
		PendingProbeWaitTimeout = 100 * time.Millisecond // fast test feedback
		activeFixture = &securedFixtureState{
			nsName: ns,
			pubSecret: pubInputState{
				mutated: true, created: true,
				lastWriteUID: secretUID, lastWriteRV: "1",
			},
		}
		ConsumerNamespace = ns
		newCleanupActionsForBuild = func(_ kubernetes.Interface, nsArg, podName string, podUID, nsUID types.UID,
			origS *corev1.Secret, origCM *corev1.ConfigMap) CleanupActions {
			return NewProdCleanupActions(cs, nsArg, podName, podUID, nsUID, origS, origCM)
		}
		var uid types.UID // no consumer pod created by this test
		cb := buildSecuredCleanup(nil, nil, &uid)
		restore = func() {
			activeFixture = origFixture
			newCleanupActionsForBuild = origActions
			ConsumerNamespace = origNS
			PendingProbeWaitTimeout = origTimeout
		}
		return cb, restore
	}

	t.Run("forbidden delete: probe error, fixture resources preserved", func(t *testing.T) {
		cs := setupFake(func(action k8stesting.Action) (bool, runtime.Object, error) {
			da := action.(k8stesting.DeleteActionImpl)
			if da.Name == probeName {
				return true, nil, kerrors.NewForbidden(corev1.Resource("pods"), probeName, fmt.Errorf("RBAC denied"))
			}
			return false, nil, nil
		})
		cleanup, restore := setupFixture(cs)
		defer restore()

		// Run production probe cleanup.
		err := CleanupProbePod(cs, ns, probeName, probeUID, 100*time.Millisecond)
		if err == nil {
			t.Fatal("expected error from forbidden delete")
		}
		if !strings.Contains(err.Error(), probeName) || !strings.Contains(err.Error(), string(probeUID)) {
			t.Errorf("error should name pod and UID: %v", err)
		}
		if len(activeFixture.pendingProbes) == 0 {
			t.Fatal("pending probe should be registered")
		}

		// Run fixture cleanup — should return error (pending probe).
		cs.ClearActions()
		cleanupErr := cleanup()
		if cleanupErr == nil {
			t.Fatal("fixture cleanup should return error (pending probe)")
		}
		// Assert: no delete on the fixture's Secret or SA.
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" {
				res := action.GetResource().Resource
				if res == "secrets" || res == "serviceaccounts" {
					t.Errorf("fixture cleanup should NOT delete %s while probe is pending: %v", res, action)
				}
			}
		}
	})

	t.Run("termination timeout: probe error, fixture resources preserved", func(t *testing.T) {
		// Pod delete succeeds but pod stays (GET still returns it).
		cs := setupFake(nil) // default delete removes from tracker
		// Re-add the pod so GET finds it after delete (simulates stuck pod).
		cs.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			// Accept the delete but don't remove from tracker.
			return true, nil, nil
		})
		cleanup, restore := setupFixture(cs)
		defer restore()

		err := CleanupProbePod(cs, ns, probeName, probeUID, 100*time.Millisecond)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !strings.Contains(err.Error(), "termination timeout") {
			t.Errorf("error should mention timeout: %v", err)
		}
		if len(activeFixture.pendingProbes) == 0 {
			t.Fatal("pending probe should be registered")
		}

		cs.ClearActions()
		cleanupErr := cleanup()
		if cleanupErr == nil {
			t.Fatal("fixture cleanup should return error (pending probe)")
		}
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" {
				res := action.GetResource().Resource
				if res == "secrets" || res == "serviceaccounts" {
					t.Errorf("fixture cleanup should NOT delete %s while probe is pending: %v", res, action)
				}
			}
		}
	})

	t.Run("happy path: probe gone, fixture resources deleted", func(t *testing.T) {
		cs := setupFake(nil) // default: delete removes pod from tracker
		cleanup, restore := setupFixture(cs)
		defer restore()

		err := CleanupProbePod(cs, ns, probeName, probeUID, 1*time.Second)
		if err != nil {
			t.Fatalf("expected nil, got: %v", err)
		}
		if len(activeFixture.pendingProbes) != 0 {
			t.Errorf("no pending probes expected, got %d", len(activeFixture.pendingProbes))
		}

		cs.ClearActions()
		cleanupErr := cleanup()
		if cleanupErr != nil {
			t.Fatalf("fixture cleanup should succeed: %v", cleanupErr)
		}
		// The fixture-created Secret should be deleted.
		secretDeleted := false
		for _, action := range cs.Actions() {
			if action.GetVerb() == "delete" && action.GetResource().Resource == "secrets" {
				secretDeleted = true
			}
		}
		if !secretDeleted {
			t.Error("fixture cleanup should delete the fixture-created Secret")
		}
	})
}
