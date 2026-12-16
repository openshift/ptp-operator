package pkg

import (
	"os"
	"time"
)

// PtpNamespace is the namespace of the PTP operator. Set PTP_NAMESPACE to change it.
var PtpNamespace = func() string {
	if ns := os.Getenv("PTP_NAMESPACE"); ns != "" {
		return ns
	}
	return "openshift-ptp"
}()

var (
	PtpLinuxDaemonNamespace = PtpNamespace
	NodePtpDeviceAPIPath    = "/apis/ptp.openshift.io/v1/namespaces/" + PtpNamespace + "/nodeptpdevices/"
	ConfigPtpAPIPath        = "/apis/ptp.openshift.io/v1/namespaces/" + PtpNamespace + "/ptpconfigs"
)

const (
	ETHTOOL_HARDWARE_RECEIVE_CAP   = "hardware-receive"
	ETHTOOL_HARDWARE_TRANSMIT_CAP  = "hardware-transmit"
	ETHTOOL_HARDWARE_RAW_CLOCK_CAP = "hardware-raw-clock"
	PtpLinuxDaemonPodsLabel        = "app=linuxptp-daemon"
	PtpOperatorDeploymentName      = "ptp-operator"
	PtPOperatorPodsLabel           = "name=ptp-operator"
	PtpDaemonsetName               = "linuxptp-daemon"
	PtpOperatorLeaseID             = "ptp.openshift.io"

	PtpResourcesGroupVersionPrefix  = "ptp.openshift.io/v"
	PtpResourcesNameOperatorConfigs = "ptpoperatorconfigs"
	PtpContainerName                = "linuxptp-daemon-container"
	EventProxyContainerName         = "cloud-event-proxy"

	// policy name
	PtpGrandMasterPolicyName    = "test-grandmaster"
	PtpWPCGrandMasterPolicyName = "test-wpc-grandmaster"
	PtpBcMaster1PolicyName      = "test-bc-master1"
	PtpSlave1PolicyName         = "test-slave1"
	PtpBcMaster2PolicyName      = "test-bc-master2"
	PtpSlave2PolicyName         = "test-slave2"
	PTPWPCTBCPolicyName         = "test-wpc-tbc"
	PtpDualNicBCHAPolicyName    = "test-dual-nic-bc-ha"
	PtpTempPolicyName           = "temp"

	PtpUnderscoreTestPolicyName   = "test-underscore-profile"
	PtpVolumeMountCleanPolicyName = "test-volume-mount-cleanup"

	// test secret names
	PtpTestVolumeSecretName   = "ptp-test-volume-secret"
	PtpSecurityConfSecretName = "ptp-security-conf"

	// node labels
	PtpGrandmasterNodeLabel    = "ptp/test-grandmaster"
	PtpClockUnderTestNodeLabel = "ptp/clock-under-test"
	PtpSlave1NodeLabel         = "ptp/test-slave1"
	PtpSlave2NodeLabel         = "ptp/test-slave2"
	TimeoutIn30Seconds         = 30 * time.Second
	TimeoutIn1Minute           = 1 * time.Minute
	TimeoutIn2Minutes          = 2 * time.Minute
	TimeoutIn3Minutes          = 3 * time.Minute
	TimeoutIn5Minutes          = 5 * time.Minute
	TimeoutIn10Minutes         = 10 * time.Minute
	Timeout10Seconds           = 10 * time.Second
	Timeout1Seconds            = 1 * time.Second
	TimeoutInterval2Seconds    = 2 * time.Second
	TimeoutInterval5Seconds    = 5 * time.Second

	MasterOffsetLowerBound  = -100
	MasterOffsetHigherBound = 100

	MetricsEndPoint       = "127.0.0.1:9091/metrics"
	PtpConfigOperatorName = "default"

	RebootDaemonSetNamespace     = "ptp-reboot"
	RebootDaemonSetName          = "ptp-reboot"
	RebootDaemonSetContainerName = "container-00"

	RecoveryNetworkOutageDaemonSetNamespace     = "ptp-network-outage-recovery"
	RecoveryNetworkOutageDaemonSetName          = "ptp-network-outage-recovery"
	RecoveryNetworkOutageDaemonSetContainerName = "container-00"

	// L2DiscoveryNamespace is the namespace used by l2discovery-lib / privileged-daemonset (must match l2discovery-lib).
	L2DiscoveryNamespace = "l2discovery"
)

const (
	// NodePtpDevices contains the name of the node ptp devices CRD
	NodePtpDevicesCRD = "nodeptpdevices.ptp.openshift.io"
	// PtpConfigs contains the name of the ptp configs CRD
	PtpConfigsCRD = "ptpconfigs.ptp.openshift.io"
	// PtpOperatorConfigs contains the name of the ptp operator config CRD
	PtpOperatorConfigsCRD = "ptpoperatorconfigs.ptp.openshift.io"
)
