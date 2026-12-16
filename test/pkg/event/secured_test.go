package event

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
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

func TestShouldRestoreSnapshot(t *testing.T) {
	t.Run("nil Secret — resource did not pre-exist, should delete", func(t *testing.T) {
		if ShouldRestoreSecret(nil) {
			t.Error("ShouldRestoreSecret(nil) = true, want false")
		}
	})
	t.Run("non-nil Secret — resource pre-existed, should restore", func(t *testing.T) {
		if !ShouldRestoreSecret(&corev1.Secret{}) {
			t.Error("ShouldRestoreSecret(&Secret{}) = false, want true")
		}
	})
	t.Run("nil ConfigMap — delete", func(t *testing.T) {
		if ShouldRestoreConfigMap(nil) {
			t.Error("ShouldRestoreConfigMap(nil) = true, want false")
		}
	})
	t.Run("non-nil ConfigMap — restore", func(t *testing.T) {
		if !ShouldRestoreConfigMap(&corev1.ConfigMap{}) {
			t.Error("ShouldRestoreConfigMap(&ConfigMap{}) = false, want true")
		}
	})
}
