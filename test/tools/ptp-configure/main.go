// Command ptp-configure deploys a PTP scenario the same way the conformance
// suite does, but runs NO test specs/assertions.
// The scenario is selected by PTP_TEST_MODE (oc, bc, tgm, ...)

// On success, it prints the clock-under-test pod and node:
//
//	CLOCK_UNDER_TEST_POD=<pod-name>
//	CLOCK_UNDER_TEST_NODE=<node-name>
//
// Prerequisites: the cluster, ptp-operator, and linuxptp-daemon must already be
// deployed; run this afterward. Env:
//
//	KUBECONFIG            kube config for cluster to test on
//	PTP_TEST_MODE         scenario, e.g. oc | bc | tgm (required)
//	PTP_TEST_CONFIG_FILE  absolute path to test/conformance/config/ptptestconfig.yaml
//	                      (required unless run from test/conformance/serial, since
//	                      the default is the relative ../config/ptptestconfig.yaml)
//	L2_DISCOVERY_IMAGE    optional override (defaults to the upstream image)
package main

import (
	"fmt"
	"os"

	"github.com/onsi/gomega"

	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/testconfig"
)

func main() {
	mode := os.Getenv("PTP_TEST_MODE")
	if mode == "" {
		fmt.Fprintln(os.Stderr, "ERROR: PTP_TEST_MODE must be set (e.g. oc, bc, tgm)")
		os.Exit(2)
	}

	gomega.RegisterFailHandler(func(message string, _ ...int) {
		fmt.Fprintf(os.Stderr, "ERROR: setup assertion failed: %s\n", message)
		os.Exit(1)
	})

	client.Client = client.New("")
	if client.Client == nil {
		fmt.Fprintln(os.Stderr, "ERROR: failed to build k8s client (check KUBECONFIG)")
		os.Exit(1)
	}

	// Resolve PTP_TEST_MODE into GlobalConfig.PtpModeDesired (the e2e suite does this
	// via a package-level var); createPtpConfigurations reads that field.
	desired := testconfig.GetDesiredConfig(true).PtpModeDesired
	fmt.Printf("ptp-configure: deploying PTP scenario for PTP_TEST_MODE=%s (resolved mode=%s, no test specs)\n", mode, desired)

	fullConfig, err := testconfig.SetupPtpScenario(3)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: SetupPtpScenario failed: %v\n", err)
		os.Exit(1)
	}

	pod := fullConfig.DiscoveredClockUnderTestPod
	fmt.Println("ptp-configure: scenario deployed successfully")
	fmt.Printf("CLOCK_UNDER_TEST_POD=%s\n", pod.Name)
	fmt.Printf("CLOCK_UNDER_TEST_NODE=%s\n", pod.Spec.NodeName)
}
