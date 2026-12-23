package testconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	ptpv1 "github.com/k8snetworkplumbingwg/ptp-operator/api/v1"
	ptptestconfig "github.com/k8snetworkplumbingwg/ptp-operator/test/conformance/config"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/clean"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/client"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/k8sutil"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/metrics"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/nodes"
	"github.com/k8snetworkplumbingwg/ptp-operator/test/pkg/ptphelper"
	l2lib "github.com/redhat-cne/l2discovery-lib"
	solver "github.com/redhat-cne/l2discovery-lib/pkg/graphsolver"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
	v1core "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

var PtpLinuxDaemonNamespace = pkg.PtpNamespace

const (

	// DualNICBoundaryClockString matches the Discovery clock mode in Environement
	DiscoveryString = "Discovery"
	// legacyDiscoveryString matches the legacy Discovery clock mode in Environement
	legacyDiscoveryString = "true"
	// NoneString matches empty environment variable
	NoneString = ""
	// StartString Stringer value for the start status
	StartString = "Start"
	// InitStatusString Stringer value for the init status
	InitStatusString = "init"
	// ConfiguredStatusString Stringer value for the configured status
	ConfiguredStatusString = "configured"
	// DiscoverySuccessStatusString Stringer value for the Discovery Success status
	DiscoverySuccessStatusString = "discoverySuccess"
	// DiscoveryFailureStatusString Stringer value for the Discovery failure status
	DiscoveryFailureStatusString = "discoveryFailure"
	defaultSchedulingPriority    = 65
	defaultPriority              = 5
	defaultHoldOverTimeout       = 5
	// OrdinaryClockString matches the OC clock mode in Environement
	OrdinaryClockString = "OC"
	// DualFollowerClocktring matches the DualFollower clock mode in Environement
	DualFollowerClockString = "DualFollower"
	// BoundaryClockString matches the BC clock mode in Environement
	BoundaryClockString = "BC"
	// DualNICBoundaryClockString matches the DualNICBC clock mode in Environement
	DualNICBoundaryClockString = "DualNICBC"
	// DualNICBoundaryClockHAString matches the DualNICBC HA clock mode in Environment
	DualNICBoundaryClockHAString = "DualNICBCHA"
	// TelcoGrandMasterClockString matches the T-GM clock mode in Environement
	TelcoGrandMasterClockString = "TGM"
	// TelcoBoundaryClockString matches the T-BC clock mode in Environement
	TelcoBoundaryClockString = "TBC"
	// TelcoGMOCString matches the T-GM + OC clock mode
	TelcoGMOCString = "TGMOC"
	// TelcoGMBCString matches the T-GM + BC clock mode
	TelcoGMBCString    = "TGMBC"
	ptp4lEthernet      = "-2 --summary_interval -4"
	ptp4lEthernetSlave = "-2 -s --summary_interval -4"
	phc2sysGM          = "-a -r -r -n 24" // use phc2sys to sync phc to system clock
	phc2sysSlave       = "-a -r -n 24 -m -N 8 -R 16"
	phc2sysDualNicBCHA = "-a -r -m -l 7 -n 24 "
	SCHED_OTHER        = "SCHED_OTHER"
	SCHED_FIFO         = "SCHED_FIFO"
	L2_DISCOVERY_IMAGE = "quay.io/redhat-cne/l2discovery:v18"
)

// Mirrors graphsolver step constants.
// Kept local to avoid vendor/replace mismatches during tests.
const (
	solverStepClockClassLessThanInDomain = 0
	solverOneIfaceTwoValues              = 11
)

// stepClockClassLessThanInDomain creates a combined step that checks both clock class < threshold
// AND domain number on the SAME announce message. This prevents false matches where clock class
// passes on one GM's announce but domain passes on a different GM's announce.
func stepClockClassLessThanInDomain(ifParam, clockClassThreshold, domain int) []int {
	return []int{solverStepClockClassLessThanInDomain, solverOneIfaceTwoValues, ifParam, clockClassThreshold, domain, solver.Positive}
}

func getL2DiscoveryImage() string {
	if img := os.Getenv("L2_DISCOVERY_IMAGE"); img != "" {
		return img
	}
	return L2_DISCOVERY_IMAGE
}

type ConfigStatus int64

const (
	// Start starting status when object is created
	Start ConfigStatus = iota
	// InitStatus the configuration environment variable was read
	InitStatus
	// ConfiguredStatus for OC/BC/DuallinkBC modes this is set after the ptp clock is configured
	ConfiguredStatus
	// DiscoverySuccessStatus for all modes, indicates a successful discovery
	DiscoverySuccessStatus
	// DiscoveryFailureStatus for all modes, indicates a discovery failure
	DiscoveryFailureStatus
)

type PTPMode int64

const (
	// OrdinaryClock OrdinaryClock mode
	OrdinaryClock PTPMode = iota
	// BoundaryClock Boundary Clock mode
	BoundaryClock
	// DualNICBoundaryClock DualNIC Boundary Clock mode
	DualNICBoundaryClock
	// DualNICBoundaryClockHA DualNIC Boundary Clock HA mode
	DualNICBoundaryClockHA
	// GrandMaster mode
	TelcoGrandMasterClock
	// TelcoBoundary Clock mode
	TelcoBoundaryClock
	// Discovery Discovery mode
	Discovery
	// None initial empty mode
	None
	//Dual Follower mode
	DualFollowerClock
	// TelcoGMOC: T-GM as grandmaster with downstream OC
	TelcoGMOC
	// TelcoGMBC: T-GM as grandmaster with downstream BC (and optional downstream OC)
	TelcoGMBC
)

type TestConfig struct {
	PtpModeDesired    PTPMode
	PtpModeDiscovered PTPMode
	Status            ConfigStatus
	DiscoveredGrandMasterPtpConfig,
	DiscoveredSlave1PtpConfig,
	DiscoveredSlave2PtpConfig,
	DiscoveredClockUnderTestPtpConfig,
	DiscoveredClockUnderTestSecondaryPtpConfig *ptpDiscoveryRes
	DiscoveredClockUnderTestPod  *v1core.Pod
	DiscoveredMasterInterfaces   []string
	DiscoveredFollowerInterfaces []string
	L2Config                     l2lib.L2Info
	FoundSolutions               map[string]bool
	PtpEventsIsConsumerReady     bool
}

// ClockNodeInfo returns the discovered PTP configs and the nodes running them.
func (obj TestConfig) ClockNodeInfo() (map[string]string, error) {
	clocks := []struct {
		role   string
		config *ptpDiscoveryRes
	}{
		{"Grandmaster Clock", obj.DiscoveredGrandMasterPtpConfig},
		{"Clock Under Test", obj.DiscoveredClockUnderTestPtpConfig},
		{"Secondary Clock Under Test", obj.DiscoveredClockUnderTestSecondaryPtpConfig},
		{"Slave Clock 1", obj.DiscoveredSlave1PtpConfig},
		{"Slave Clock 2", obj.DiscoveredSlave2PtpConfig},
	}

	info := make(map[string]string)
	for _, clock := range clocks {
		if clock.config == nil {
			continue
		}
		config := (*ptpv1.PtpConfig)(clock.config)
		pod, err := ptphelper.GetPTPPodWithPTPConfig(config)
		if err != nil {
			return info, fmt.Errorf("failed to find node for clock %s: %w", config.Name, err)
		}
		info[clock.role] = pod.Spec.NodeName
	}
	return info, nil
}

type solverData struct {
	// Mapping between clock role and port depending on the algo
	testClockRolesAlgoMapping map[string]*[]int
	// map storing solutions
	solutions map[string]*[][]int

	problems map[string]*[][][]int
}

var enabledProblems = []string{AlgoOCString,
	AlgoBCString,
	AlgoBCWithSlavesString,
	AlgoDualNicBCString,
	AlgoDualNicBCWithSlavesString,
	AlgoTelcoGMString,
	AlgoTelcoBCString,
	AlgoTelcoBCWithSlavesString,
	AlgoTelcoBCExtGMString,
	AlgoTelcoBCWithSlavesExtGMString,
	AlgoTGMOCString,
	AlgoTGMBCString,
	AlgoTGMBCWithSlavesString,
	AlgoOCExtGMString,
	AlgoBCExtGMString,
	AlgoBCWithSlavesExtGMString,
	AlgoDualNicBCExtGMString,
	AlgoDualNicBCWithSlavesExtGMString,
	AlgoDualFollowerString,
	AlgoDualFollowerExtGMString,
}

const FirstSolution = 0

var data solverData

// indicates the clock roles in the algotithms
type TestIfClockRoles int

const NumTestClockRoles = 8
const (
	Grandmaster TestIfClockRoles = iota
	GrandmasterSibling
	Slave1
	Slave2
	BC1Master
	BC1Slave
	BC2Master
	BC2Slave
)

const (
	AlgoOCString                       = "OC"
	AlgoDualFollowerString             = "DualFollower"
	AlgoBCString                       = "BC"
	AlgoBCWithSlavesString             = "BCWithSlaves"
	AlgoDualNicBCString                = "DualNicBC"
	AlgoTelcoGMString                  = "TGM"
	AlgoTelcoBCString                  = "TBC"
	AlgoTelcoBCWithSlavesString        = "TBCWithSlaves"
	AlgoDualNicBCWithSlavesString      = "DualNicBCWithSlaves"
	AlgoTelcoBCExtGMString             = "TBCExtGM"
	AlgoTelcoBCWithSlavesExtGMString   = "TBCWithSlavesExtGM"
	AlgoOCExtGMString                  = "OCExtGM"
	AlgoDualFollowerExtGMString        = "DualFollowerExtGM"
	AlgoBCExtGMString                  = "BCExtGM"
	AlgoDualNicBCExtGMString           = "DualNicBCExtGM"
	AlgoBCWithSlavesExtGMString        = "BCWithSlavesExtGM"
	AlgoDualNicBCWithSlavesExtGMString = "DualNicBCWithSlavesExtGM"
	AlgoTGMOCString                    = "TGMOC"
	AlgoTGMBCString                    = "TGMBC"
	AlgoTGMBCWithSlavesString          = "TGMBCWithSlaves"
)

type ptpDiscoveryRes ptpv1.PtpConfig

// BasePtp4lConfig is the base ptp4l configuration template
const BasePtp4lConfig = `[global]
#
# Default Data Set
#
twoStepFlag 1
domainNumber 24
#utc_offset 37
clockAccuracy 0xFE
offsetScaledLogVariance 0xFFFF
free_running 0
freq_est_interval 1
dscp_event 0
dscp_general 0
dataset_comparison G.8275.x
G.8275.defaultDS.localPriority 128
#
# Port Data Set
#
logAnnounceInterval -3
logSyncInterval -4
logMinDelayReqInterval -4
logMinPdelayReqInterval -4
announceReceiptTimeout 6
syncReceiptTimeout 0
delayAsymmetry 0
fault_reset_interval -4
neighborPropDelayThresh 20000000
G.8275.portDS.localPriority 128
#
# Run time options
#
assume_two_step 0
logging_level 6
path_trace_enabled 0
follow_up_info 0
hybrid_e2e 0
inhibit_multicast_service 0
net_sync_monitor 0
tc_spanning_tree 0
tx_timestamp_timeout 50
unicast_listen 0
unicast_master_table 0
unicast_req_duration 3600
use_syslog 1
verbose 1
summary_interval -4
kernel_leap 1
check_fup_sync 0
clock_class_threshold 7
#
# Servo Options
#
pi_proportional_const 0.0
pi_integral_const 0.0
pi_proportional_scale 0.0
pi_proportional_exponent -0.3
pi_proportional_norm_max 0.7
pi_integral_scale 0.0
pi_integral_exponent 0.4
pi_integral_norm_max 0.3
step_threshold 2.0
first_step_threshold 0.00002
max_frequency 900000000
clock_servo pi
sanity_freq_limit 200000000
ntpshm_segment 0
#
# Transport options
#
transportSpecific 0x0
ptp_dst_mac 01:1B:19:00:00:00
p2p_dst_mac 01:80:C2:00:00:0E
udp_ttl 1
udp6_scope 0x0E
uds_address /var/run/ptp4l
#
# Default interface options
#
network_transport L2
delay_mechanism E2E
time_stamping hardware
tsproc_mode filter
delay_filter moving_median
delay_filter_length 10
egressLatency 0
ingressLatency 0
#
# Clock description
#
productDescription ;;
revisionData ;;
manufacturerIdentity 00:00:00
userDescription ;
timeSource 0xA0
`

// GetPtp4lConfigWithAuth returns the base config with optional auth settings
// When auth is enabled:
// - [global] gets sa_file + spp -1 (auth disabled by default, including UDS sockets)
// - Per-interface sections should get spp + active_key_id via AddInterfaceWithAuth()
func GetPtp4lConfigWithAuth(baseConfig string) string {
	authEnabled := os.Getenv("PTP_AUTH_ENABLED")
	if authEnabled == "true" {
		// Add auth settings to [global] section
		// spp -1 disables auth by default (allows phc2sys/pmc to use UDS without auth)
		// Per-interface auth is added via AddInterfaceWithAuth()
		authSettings := `sa_file /etc/ptp-secret-mount/ptp-security-conf/ptp-security.conf
spp -1
`
		// Insert auth settings after the [global] line
		lines := strings.Split(baseConfig, "\n")
		result := []string{}
		for i, line := range lines {
			result = append(result, line)
			// After [global] line and comments, insert auth
			if line == "[global]" && i+3 < len(lines) {
				// Skip comment lines, insert before twoStepFlag
				result = append(result, authSettings)
			}
		}
		return strings.Join(result, "\n")
	}
	return baseConfig
}

// IsAuthEnabled returns true if PTP_AUTH_ENABLED environment variable is set to "true"
func IsAuthEnabled() bool {
	return os.Getenv("PTP_AUTH_ENABLED") == "true"
}

// PrepareAuthNegativeSAD returns a copy of the test SAD with only SPP 1/key 1
// removed. The upstream signs with key 1, so without it the receiver cannot
// verify incoming messages; key 2 stays so the receiver can keep signing its
// own messages. Everything else is preserved verbatim.
func PrepareAuthNegativeSAD(sad string) (string, error) {
	lines := strings.SplitAfter(sad, "\n")
	currentSection := ""
	currentSPP := ""
	sp1Sections := 0
	key1Lines := 0
	key2Lines := 0
	removed := make([]bool, len(lines))

	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			currentSection = line
			currentSPP = ""
			continue
		}
		if currentSection != "[security_association]" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "spp" {
			currentSPP = fields[1]
			if currentSPP == "1" {
				sp1Sections++
			}
			continue
		}
		if currentSPP != "1" || len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "1":
			key1Lines++
			removed[i] = true
		case "2":
			key2Lines++
		}
	}

	if sp1Sections != 1 {
		return "", fmt.Errorf("expected exactly one SPP 1 security association, found %d", sp1Sections)
	}
	if key1Lines != 1 {
		return "", fmt.Errorf("expected exactly one SPP 1 key 1 line, found %d", key1Lines)
	}
	if key2Lines != 1 {
		return "", fmt.Errorf("expected exactly one SPP 1 key 2 line, found %d", key2Lines)
	}

	var result strings.Builder
	for i, line := range lines {
		if !removed[i] {
			result.WriteString(line)
		}
	}
	return result.String(), nil
}

// PrepareAuthNegativePtp4lConf points a profile at an isolated SAD and sets
// active_key_id 2 on every SPP 1 interface so they keep signing with key 2.
// The receive interface must be one of those SPP 1 interfaces. Other config
// lines are kept verbatim.
func PrepareAuthNegativePtp4lConf(ptp4lConf, originalSAFile, isolatedSAFile, receiveInterface string) (string, []string, error) {
	lines := strings.Split(ptp4lConf, "\n")
	currentSection := ""
	saFileSeen := false
	loggingLevel6 := false
	interfaceSPP := map[string]string{}
	interfaceKeyLine := map[string]int{}

	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			currentSection = strings.TrimSuffix(strings.TrimPrefix(line, "["), "]")
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if currentSection == "global" {
			switch fields[0] {
			case "sa_file":
				if fields[1] != originalSAFile {
					return "", nil, fmt.Errorf("global sa_file is %q, expected shared SAD %q", fields[1], originalSAFile)
				}
				saFileSeen = true
				lines[i] = replacePtp4lOptionValue(rawLine, "sa_file", isolatedSAFile)
			case "logging_level":
				if fields[1] == "6" {
					loggingLevel6 = true
				}
			}
			continue
		}
		if currentSection == "" {
			continue
		}
		switch fields[0] {
		case "spp":
			interfaceSPP[currentSection] = fields[1]
		case "active_key_id":
			interfaceKeyLine[currentSection] = i
		}
	}

	if !saFileSeen {
		return "", nil, fmt.Errorf("global sa_file %q is missing from ptp4l config", originalSAFile)
	}
	if !loggingLevel6 {
		return "", nil, fmt.Errorf("global logging_level must stay at 6 so the auth error is logged")
	}
	if interfaceSPP[receiveInterface] != "1" {
		return "", nil, fmt.Errorf("receive interface %q is missing from ptp4l config or does not use SPP 1", receiveInterface)
	}

	var transmitInterfaces []string
	for interfaceName, spp := range interfaceSPP {
		if spp != "1" {
			continue
		}
		lineIndex, ok := interfaceKeyLine[interfaceName]
		if !ok {
			return "", nil, fmt.Errorf("SPP 1 interface %q has no active_key_id to switch to key 2", interfaceName)
		}
		lines[lineIndex] = replacePtp4lOptionValue(lines[lineIndex], "active_key_id", "2")
		transmitInterfaces = append(transmitInterfaces, interfaceName)
	}

	sort.Strings(transmitInterfaces)
	return strings.Join(lines, "\n"), transmitInterfaces, nil
}

// replacePtp4lOptionValue replaces the value of option on a single
// "option value" line, keeping the option name and indentation.
func replacePtp4lOptionValue(line, option, value string) string {
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != option {
		return line
	}
	return strings.TrimSuffix(strings.TrimRight(line, " \t\r"), fields[1]) + value
}

const BaseTs2PhcConfig = `[nmea]
ts2phc.master 1
[global]
use_syslog  0
verbose 1
logging_level 6
ts2phc.pulsewidth 100000000
leapfile  /usr/share/zoneinfo/leap-seconds.list
`

func (obj *ptpDiscoveryRes) String() string {
	if obj == nil {
		return "nil"
	}
	return obj.Name
}
func (obj *TestConfig) String() (out string) {
	if obj == nil {
		return "nil"
	}
	out += fmt.Sprintf("PtpModeDesired= %s, PtpModeDiscovered= %s, Status= %s, DiscoveredClockUnderTestPtpConfig= %s, DiscoveredClockUnderTestSecondaryPtpConfig= %s, DiscoveredGrandMasterPtpConfig= %s, DiscoveredSlave1PtpConfig= %s, DiscoveredSlave2PtpConfig= %s, PtpEventsIsConsumerReady= %t, DiscoveredFollowerInterfaces=%v, DiscoveredMasterInterfaces=%v",
		obj.PtpModeDesired,
		obj.PtpModeDiscovered,
		obj.Status,
		obj.DiscoveredClockUnderTestPtpConfig,
		obj.DiscoveredClockUnderTestSecondaryPtpConfig,
		obj.DiscoveredGrandMasterPtpConfig,
		obj.DiscoveredSlave1PtpConfig,
		obj.DiscoveredSlave2PtpConfig,
		obj.PtpEventsIsConsumerReady,
		obj.DiscoveredFollowerInterfaces,
		obj.DiscoveredMasterInterfaces)
	if obj.DiscoveredClockUnderTestPod != nil {
		out += fmt.Sprintf("DiscoveredClockUnderTestPodName=%s, DiscoveredClockUnderTestNodeName=%s",
			obj.DiscoveredClockUnderTestPod.Name,
			obj.DiscoveredClockUnderTestPod.Spec.NodeName)
	}

	return out
}

func (status ConfigStatus) String() string {
	switch status {
	case Start:
		return StartString
	case InitStatus:
		return InitStatusString
	case ConfiguredStatus:
		return ConfiguredStatusString
	case DiscoverySuccessStatus:
		return DiscoverySuccessStatusString
	case DiscoveryFailureStatus:
		return DiscoveryFailureStatusString
	default:
		return StartString
	}
}

func (mode PTPMode) String() string {
	switch mode {
	case OrdinaryClock:
		return OrdinaryClockString
	case DualFollowerClock:
		return DualFollowerClockString
	case BoundaryClock:
		return BoundaryClockString
	case DualNICBoundaryClock:
		return DualNICBoundaryClockString
	case DualNICBoundaryClockHA:
		return DualNICBoundaryClockHAString
	case TelcoGrandMasterClock:
		return TelcoGrandMasterClockString
	case TelcoBoundaryClock:
		return TelcoBoundaryClockString
	case TelcoGMOC:
		return TelcoGMOCString
	case TelcoGMBC:
		return TelcoGMBCString
	case Discovery:
		return DiscoveryString
	case None:
		return NoneString
	default:
		return OrdinaryClockString
	}
}

// isTelcoGMMode is true for tgm / tgmoc / tgmbc. The gnss-sim WPC L2 overlay
// must run only in these modes; otherwise DualNICBC solves onto worker1 GNSS
// NICs (ens1f*) and CLOCK_REALTIME never locks on the BC.
func isTelcoGMMode(mode PTPMode) bool {
	switch mode {
	case TelcoGrandMasterClock, TelcoGMOC, TelcoGMBC:
		return true
	default:
		return false
	}
}

func StringToMode(aString string) PTPMode {
	switch strings.ToLower(aString) {
	case strings.ToLower(OrdinaryClockString):
		return OrdinaryClock
	case strings.ToLower(DualFollowerClockString):
		return DualFollowerClock
	case strings.ToLower(BoundaryClockString):
		return BoundaryClock
	case strings.ToLower(DualNICBoundaryClockString):
		return DualNICBoundaryClock
	case strings.ToLower(DualNICBoundaryClockHAString):
		return DualNICBoundaryClockHA
	case strings.ToLower(TelcoGrandMasterClockString):
		return TelcoGrandMasterClock
	case strings.ToLower(TelcoBoundaryClockString):
		return TelcoBoundaryClock
	case strings.ToLower(TelcoGMOCString):
		return TelcoGMOC
	case strings.ToLower(TelcoGMBCString):
		return TelcoGMBC
	case strings.ToLower(DiscoveryString), strings.ToLower(legacyDiscoveryString):
		return Discovery
	case strings.ToLower(NoneString):
		return OrdinaryClock
	default:
		return OrdinaryClock
	}
}

var GlobalConfig TestConfig

func init() {
	Reset()
}

// resets the test configuration
func Reset() {
	GlobalConfig.PtpModeDesired = None
	GlobalConfig.PtpModeDiscovered = None
	GlobalConfig.Status = Start
}
func initFoundSolutions() {
	GlobalConfig.FoundSolutions = make(map[string]bool)
	for _, name := range enabledProblems {
		if len(*data.solutions[name]) > 0 {
			GlobalConfig.FoundSolutions[name] = true
		}
	}
}

// Gets te desired configuration from the environment
func GetDesiredConfig(forceUpdate bool) TestConfig {
	defer logrus.Infof("Current PTP test config=%s", &GlobalConfig)
	if GlobalConfig.Status == InitStatus && !forceUpdate {
		return GlobalConfig
	}
	legacyDiscoveryModeString := os.Getenv("DISCOVERY_MODE")
	modeString := os.Getenv("PTP_TEST_MODE")

	mode := StringToMode(legacyDiscoveryModeString)

	if mode != Discovery {
		mode = StringToMode(modeString)
	}

	switch mode {
	case OrdinaryClock, BoundaryClock, DualNICBoundaryClock, DualNICBoundaryClockHA, TelcoGrandMasterClock, TelcoGMOC, TelcoGMBC, DualFollowerClock, Discovery, TelcoBoundaryClock:
		logrus.Infof("%s mode detected", mode)
		GlobalConfig.PtpModeDesired = mode
		GlobalConfig.Status = InitStatus
		return GlobalConfig
	case None:
		logrus.Infof("No test mode specified using, %s mode. Specify the env variable PTP_TEST_MODE with one of %s, %s, %s, %s, %s, %s, %s, %s, %s, %s", OrdinaryClock, Discovery, OrdinaryClock, BoundaryClock, DualFollowerClockString, TelcoGrandMasterClock, TelcoGMOCString, TelcoGMBCString, DualNICBoundaryClockString, DualNICBoundaryClockHAString, TelcoBoundaryClockString)
		GlobalConfig.PtpModeDesired = OrdinaryClock
		GlobalConfig.Status = InitStatus
		return GlobalConfig
	default:
		logrus.Infof("%s is not a supported mode, assuming %s", mode, OrdinaryClock)
		GlobalConfig.PtpModeDesired = OrdinaryClock
		GlobalConfig.Status = InitStatus
		return GlobalConfig
	}
}

// createPtpConfigurations sets up PTP configs using the given context for cancellation-aware waits.
func createPtpConfigurations(ctx context.Context) error {
	// Initialize environment variables early so they're available for PtpConfig creation
	err := metrics.InitEnvIntParamConfig("MAX_OFFSET_IN_NS", metrics.MaxOffsetDefaultNs, &metrics.MaxOffsetNs)
	if err != nil {
		logrus.Errorf("Error initializing MAX_OFFSET_IN_NS: %v", err)
		return err
	}
	err = metrics.InitEnvIntParamConfig("MIN_OFFSET_IN_NS", metrics.MinOffsetDefaultNs, &metrics.MinOffsetNs)
	if err != nil {
		logrus.Errorf("Error initializing MIN_OFFSET_IN_NS: %v", err)
		return err
	}
	err = metrics.InitEnvIntParamConfig("MAX_IN_SPEC_OFFSET_NS", metrics.MaxInSpecOffsetDefaultNs, &metrics.MaxInSpecOffsetNs)
	if err != nil {
		logrus.Errorf("Error initializing MAX_IN_SPEC_OFFSET_NS: %v", err)
		return err
	}

	if GlobalConfig.PtpModeDesired != Discovery && strings.EqualFold(os.Getenv("KEEP_PTPCONFIG"), "true") {
		// Force a fresh discovery here. The cached success can survive after
		// tests that delete all PtpConfigs (e.g. the event suite), which then
		// makes the next BeforeEach skip recreation and fail discovery.
		existing := GetFullDiscoveredConfig(pkg.PtpLinuxDaemonNamespace, true)
		if existing.Status == DiscoverySuccessStatus && existing.PtpModeDiscovered == GlobalConfig.PtpModeDesired {
			logrus.Infof("KEEP_PTPCONFIG=true: using existing %s configuration", GlobalConfig.PtpModeDesired)
			// The reuse path returns before the L2 discovery block below, but
			// specs call methods on GlobalConfig.L2Config unconditionally.
			l2lib.GlobalL2DiscoveryConfig.SetL2Client(client.Client, client.Client.Config)
			_, useContainerCmds := os.LookupEnv("USE_CONTAINER_CMDS")
			config, err := l2lib.GlobalL2DiscoveryConfig.GetL2DiscoveryConfig(true, false, useContainerCmds, getL2DiscoveryImage())
			if err != nil {
				return fmt.Errorf("getting L2 discovery info failed with err=%s", err)
			}
			GlobalConfig.L2Config = config
			return nil
		}
	}

	if GlobalConfig.PtpModeDesired != Discovery {
		// KEEP_PTPCONFIG=true reuses a configuration whose discovered mode
		// already matches (handled above). Reaching this point means the mode
		// changed or discovery failed, so stale configs and role labels must be
		// dropped even when the configuration is otherwise kept.
		if !strings.EqualFold(os.Getenv("KEEP_PTPCONFIG"), "true") {
			// for external grand master, clean previous configuration so that it is not detected as a external grandmaster
			err := clean.All()
			if err != nil {
				logrus.Errorf("Error deleting labels and configuration, err=%s", err)
			}
		} else {
			// Drop stale PtpConfigs and node role labels. A matching mode is
			// reused above and returns early, so reaching this branch means the
			// mode changed (or discovery failed) and labels left by the previous
			// mode must not make the new PtpConfig match the wrong node.
			clean.Configs()
			if err := clean.Labels(); err != nil {
				return fmt.Errorf("error deleting node role labels: %w", err)
			}
		}
		ptphelper.RestartPTPDaemon()
		ptphelper.WaitForPtpDaemonToExist()
	}
	// Initialize desired ptp config for all configs
	GetDesiredConfig(true)
	ptphelper.ResetGnssSimNmeaMode()

	// in multi node configuration create ptp configs

	// Initialize l2 library
	l2lib.GlobalL2DiscoveryConfig.SetL2Client(client.Client, client.Client.Config)

	// if USE_CONTAINER_CMDS environment variable is present, use container commands (lspci, ethtool, ...)
	_, useContainerCmds := os.LookupEnv("USE_CONTAINER_CMDS")

	// Wait for stuck Terminating namespace before L2 init (vendor privileged-daemonset only waits 2m).
	if err := k8sutil.PreWaitPrivilegedDSNamespaceIfTerminating(
		ctx, pkg.L2DiscoveryNamespace, k8sutil.PrivilegedDaemonsetNamespaceStuckDeleteWait,
	); err != nil {
		return fmt.Errorf("waiting for %s namespace: %w", pkg.L2DiscoveryNamespace, err)
	}

	// Collect L2 info
	config, err := l2lib.GlobalL2DiscoveryConfig.GetL2DiscoveryConfig(true, false, useContainerCmds, getL2DiscoveryImage())
	if err != nil {
		return fmt.Errorf("getting L2 discovery info failed with err=%s", err)
	}
	logrus.Tracef("L2DiscoveryConfig: %s\n", config)
	logrus.Tracef("L2 ifListFiltered=%+v, ifListUnfiltered=%+v", config.GetPtpIfList(), config.GetPtpIfListUnfiltered())
	GlobalConfig.L2Config = config
	// WPC overlay is T-GM-only so DualNICBC still solves on worker2 ens3f*
	// instead of worker1 GNSS NICs (ens1f*) whenever gnss-sim env is set.
	// Hardware-only: normalize integrated-GNSS (GNRD) PCI identity for StepIsWPCNic.
	// Simulation: skip that rewrite; the sim overlay supplies virtual topology + GnssDevice.
	if isTelcoGMMode(GlobalConfig.PtpModeDesired) {
		if ptphelper.IsGnssSimConfigured() {
			ptphelper.ApplyIntegratedGnssSimWPCPCIOverlay()
		} else {
			ptphelper.NormalizeL2IntegratedGnssNICsForTelcoGM()
		}
	} else if GlobalConfig.PtpModeDesired == TelcoBoundaryClock &&
		ptphelper.IsGnssSimConfigured() {
		// T-BC now uses the current WPC T-GM placement (worker2) on netdevsim.
		// The sim overlay supplies the per-interface WPC/GNSS caps for the CUT
		// and GM NICs; no behavior change for TGM/TGMBC.
		ptphelper.ApplyIntegratedGnssSimWPCPCIOverlay()
	}

	if GlobalConfig.PtpModeDesired != Discovery {
		// initialize L2 config in solver
		solver.GlobalConfig.SetL2Config(config)
		logrus.Infof("Ports getting PTP frames=%+v", config.GetPortsGettingPTP())
		for _, ptpIf := range config.GetPortsGettingPTP() {
			if len(ptpIf.Announces) == 0 {
				logrus.Infof("PTP announce missing iface=%s node=%s", ptpIf.IfName, ptpIf.NodeName)
				continue
			}
			for gmID, announce := range ptpIf.Announces {
				logrus.Infof("PTP announce iface=%s node=%s domain=%d clockClass=%d gmId=%s priority1=%d priority2=%d stepsRemoved=%d timeSource=%d",
					ptpIf.IfName, ptpIf.NodeName, announce.DomainNumber, announce.ClockClass,
					gmID, announce.GrandmasterPriority1, announce.GrandmasterPriority2,
					announce.StepsRemoved, announce.TimeSource)
			}
		}
		initAndSolveProblems()

		if len(data.solutions) == 0 {
			return fmt.Errorf("could not find a solution")
		}
		isExternalMaster := ptphelper.IsExternalGM()
		switch GlobalConfig.PtpModeDesired {
		case Discovery, None:
			logrus.Errorf("error creating ptpconfig Discovery, None not supported")
		case OrdinaryClock:
			return PtpConfigOC(isExternalMaster)
		case DualFollowerClock:
			return PtpConfigDualFollower(isExternalMaster)
		case BoundaryClock:
			return PtpConfigBC(isExternalMaster)
		case DualNICBoundaryClock:
			return PtpConfigDualNicBC(isExternalMaster, false)
		case DualNICBoundaryClockHA:
			return PtpConfigDualNicBC(isExternalMaster, true)
		case TelcoGrandMasterClock:
			isExternalMaster = false // WPC GM is the only GM under test
			return PtpConfigTelcoGM(isExternalMaster)
		case TelcoBoundaryClock:
			return PtpConfigTelcoBC(isExternalMaster)
		case TelcoGMOC:
			return PtpConfigTGMOC()
		case TelcoGMBC:
			return PtpConfigTGMBC()
		}
	}
	return nil
}

const retryDelay = 45 * time.Second

// CreatePtpConfigurationsWithRetry runs createPtpConfigurations up to maxAttempts when the error
// is likely transient (namespace stuck in Terminating during privileged-daemonset / L2 init).
func CreatePtpConfigurationsWithRetry(maxAttempts int) error {
	return CreatePtpConfigurationsWithRetryContext(context.Background(), maxAttempts)
}

// CreatePtpConfigurationsWithRetryContext is like CreatePtpConfigurationsWithRetry but allows
// the caller to pass a context for cancellation-aware retry delays.
func CreatePtpConfigurationsWithRetryContext(ctx context.Context, maxAttempts int) error {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var last error
	for i := 0; i < maxAttempts; i++ {
		last = createPtpConfigurations(ctx)
		if last == nil {
			return nil
		}
		if i < maxAttempts-1 && k8sutil.IsRetryableConfigError(last) {
			logrus.Warnf("CreatePtpConfigurations attempt %d/%d failed (transient): %v; retrying after %v", i+1, maxAttempts, last, retryDelay)
			timer := time.NewTimer(retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
				timer.Stop()
			}
			continue
		}
		break
	}
	return last
}

// ErrNoTopologySolution wraps a CreatePtpConfigurations failure that is caused by
// the cluster topology not admitting the requested scenario (no L2/role solution),
// as opposed to an operator/API/apply failure. Ginkgo callers Skip on this and
// Fail on everything else; non-test callers can treat it as a soft failure.
type ErrNoTopologySolution struct{ Err error }

func (e *ErrNoTopologySolution) Error() string { return e.Err.Error() }
func (e *ErrNoTopologySolution) Unwrap() error { return e.Err }

// SetupPtpScenario performs the scenario deployment that the conformance suite's
// ordered BeforeAll runs, with no Ginkgo/Gomega assertions of its own: it creates
// the PtpConfigs (with retry), discovers the full config, and — unless in Discovery
// mode — restarts the daemon so it picks up the new config. It returns the
// discovered TestConfig (including DiscoveredClockUnderTestPod, the clock under
// test) or an error.
// Note: RestartPTPDaemon uses Gomega, so a fail handler must be registered before
// calling this (Ginkgo registers one automatically; standalone callers must call
// gomega.RegisterFailHandler).
func SetupPtpScenario(retries int) (TestConfig, error) {
	if err := CreatePtpConfigurationsWithRetry(retries); err != nil {
		if strings.Contains(err.Error(), "no solution found") ||
			strings.Contains(err.Error(), "no T-BC solution found") {
			return TestConfig{Status: DiscoveryFailureStatus}, &ErrNoTopologySolution{Err: err}
		}
		return TestConfig{Status: DiscoveryFailureStatus}, fmt.Errorf("could not create a ptp config: %w", err)
	}

	fullConfig := GetFullDiscoveredConfig(pkg.PtpLinuxDaemonNamespace, false)
	if fullConfig.Status != DiscoverySuccessStatus {
		return fullConfig, fmt.Errorf("ptpconfigs were not properly discovered; check that "+
			"the ptpconfig has a %s label only in the recommend section (no node section) and "+
			"that the node running the clock under test is labeled with %s",
			pkg.PtpClockUnderTestNodeLabel, pkg.PtpClockUnderTestNodeLabel)
	}

	if fullConfig.PtpModeDesired != Discovery {
		ptphelper.RestartPTPDaemon()
		// RestartPTPDaemon deletes and recreates the daemon pods, so the pod
		// captured by the discovery above is stale. Re-discover (forceUpdate) so
		// DiscoveredClockUnderTestPod points at the live pod, which matters for
		// callers that act on the pod by name (exec, port-forward). forceUpdate
		// re-reads the deployed PtpConfigs and pods; it does not re-run L2
		// discovery.
		fullConfig = GetFullDiscoveredConfig(pkg.PtpLinuxDaemonNamespace, true)
		if fullConfig.Status != DiscoverySuccessStatus {
			return fullConfig, fmt.Errorf("ptpconfigs were not properly discovered after daemon restart")
		}
	}

	if fullConfig.DiscoveredClockUnderTestPod == nil {
		return fullConfig, fmt.Errorf("DiscoveredClockUnderTestPod is nil - check that the node "+
			"is labeled with %s", pkg.PtpClockUnderTestNodeLabel)
	}

	return fullConfig, nil
}

func initAndSolveProblems() {

	// create maps
	data.problems = make(map[string]*[][][]int)
	data.solutions = make(map[string]*[][]int)
	data.testClockRolesAlgoMapping = make(map[string]*[]int)

	// initialize problems
	// The number of step must be equal to the number of interfaces (e.g. p0, p1, ...)
	// TODO: add the number of interface separately in the solver to dimension the results slice independently from
	// the number of constraints.
	data.problems[AlgoOCString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2
	}

	// Dual follower with local GM: the grandmaster needs 2 ports, each directly
	// connected to one of the follower ports (p0/p2 on the same NIC, p1/p3 on the
	// same node and NIC).
	data.problems[AlgoDualFollowerString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2: GM port 1 on follower port 1's LAN
		{{int(solver.StepSameNic), 2, 0, 2}},  // step3: follower port 2 on same NIC as follower port 1
		{{int(solver.StepSameLan2), 2, 2, 3}, // step4: GM port 2 on follower port 2's LAN
			{int(solver.StepSameNode), 2, 1, 3}, // step4: GM port 2 on same node as GM port 1
			{int(solver.StepSameNic), 2, 1, 3}}, // step4: GM port 2 on same NIC as GM port 1

	}

	// BC without slaves: GM must be on the BC slave port's LAN so that PTP sync
	// works over a direct connection (GM shares a LAN with the BC slave, not
	// the master/downstream port).
	data.problems[AlgoBCString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameNic), 2, 0, 1}},  // step2: slave+master same NIC
		{{int(solver.StepSameLan2), 2, 0, 2}}, // step3: slave + GM same LAN
	}
	data.problems[AlgoBCWithSlavesString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2
		{{int(solver.StepSameNic), 2, 1, 2}},  // step3
		{{int(solver.StepSameLan2), 2, 2, 3}, // step4
			{int(solver.StepSameNic), 2, 0, 3, solver.Negative},
			{int(solver.StepSameLan2), 2, 0, 3, solver.Negative}}, // step4 - downstream slaves and grandmaster must be on different nics
	}
	// Dual NIC BC without slaves: the grandmaster needs 2 ports (one per BC slave
	// port), each directly connected to one of the BC slave ports.
	data.problems[AlgoDualNicBCString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameNic), 2, 0, 1}},  // step2: BC1 ports on the same NIC
		{{int(solver.StepSameLan2), 2, 0, 2}}, // step3: GM port 1 on BC1 slave port's LAN
		{{int(solver.StepSameNode), 2, 2, 3}, // step4: GM port 2 on same node as GM port 1
			{int(solver.StepSameNic), 2, 2, 3}}, // step4: and on the same NIC
		{{int(solver.StepSameNode), 2, 0, 4}, // step5: BC2 slave port on the BC node
			{int(solver.StepSameLan2), 2, 3, 4},                  // step5: on GM port 2's LAN
			{int(solver.StepSameNic), 2, 0, 4, solver.Negative}}, // step5: and on a different NIC than the BC1 slave port
		{{int(solver.StepSameNic), 2, 4, 5}, // step6: BC2 ports on the same NIC
			{int(solver.StepSameNic), 2, 1, 5, solver.Negative}}, // step6: BC1 and BC2 master ports on different NICs
	}
	data.problems[AlgoTelcoGMString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}, // step1: first iface is WPC with connected GNSS
			{int(solver.StepHasGNSSDevice), 1, 0}},
		{{int(solver.StepIsWPCNic), 1, 1}, // step2: second iface is WPC
			{int(solver.StepSameNic), 2, 0, 1}}, //        and on the same NIC
	}

	// T-BC with local T-GM: the T-BC (receiver + two transmitters) needs a WPC NIC.
	// The local GM is a WPC T-GM, like the TGMBC profile: it needs a GNSS device to
	// discipline its PHC and a second port on the same WPC NIC for ts2phc. It must
	// share a LAN with the T-BC receiver and sit on a different node from the CUT.
	data.problems[AlgoTelcoBCString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}},   // step1: T-BC receiver must be on WPC NIC
		{{int(solver.StepSameNic), 2, 0, 1}}, // step2: transmitter 1 on same NIC as receiver
		{{int(solver.StepSameNic), 2, 0, 2}}, // step3: transmitter 2 on same NIC as receiver
		{{int(solver.StepIsWPCNic), 1, 3}, // step4: local T-GM anchor is WPC
			{int(solver.StepHasGNSSDevice), 1, 3}}, //        with a GNSS device
		{{int(solver.StepSameNic), 2, 3, 4}}, // step5: T-GM sibling port on the same NIC
		{{int(solver.StepSameLan2), 2, 0, 3}, // step6: T-GM on the receiver's LAN
			{int(solver.StepSameNode), 2, 0, 3, solver.Negative}}, // but not on the T-BC node (CUT)
	}

	// T-BC with external GM: WPC NIC required, PTP receiver, two transmitters on same NIC
	data.problems[AlgoTelcoBCExtGMString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}},           // step1: T-BC receiver must be on WPC NIC
		{{int(solver.StepIsPTP), 1, 0}},              // step2: receiver gets PTP from external GM
		{stepClockClassLessThanInDomain(0, 135, 24)}, // step3: receiver sees GM with clock class < 135 on domain 24
		{{int(solver.StepSameNic), 2, 0, 1}},         // step4: transmitter 1 on same NIC as receiver
		{{int(solver.StepSameNic), 2, 0, 2}},         // step5: transmitter 2 on same NIC as receiver
	}

	// T-BC with slaves and local GM: WPC NIC required, slave, receiver, two transmitters on same NIC, local GM
	// CUT is the T-BC. Downstream OC may share the GM node.
	data.problems[AlgoTelcoBCWithSlavesString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1: slave interface (can be anything)
		{{int(solver.StepSameLan2), 2, 0, 2}}, // step2: Slave on the same lan as transmitters
		{{int(solver.StepSameLan2), 2, 0, 3}}, // step3: Slave on the same lan as transmitters
		{{int(solver.StepIsWPCNic), 1, 1}},    // step4: T-BC receiver must be on WPC NIC
		{{int(solver.StepSameNic), 2, 1, 2}},  // step5: transmitter 1 on same NIC as receiver
		{{int(solver.StepSameNic), 2, 1, 3}},  // step6: transmitter 2 on same NIC as receiver
		{{int(solver.StepSameLan2), 2, 1, 4}, // step7: local grandmaster on same LAN as receiver
			{int(solver.StepSameNode), 2, 1, 4, solver.Negative}}, // but on a different node from T-BC (CUT)
	}

	// T-BC with slaves and external GM: WPC NIC required, slave, receiver, two transmitters on same NIC
	data.problems[AlgoTelcoBCWithSlavesExtGMString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},                // step1: slave interface (can be anything)
		{{int(solver.StepSameLan2), 2, 0, 2}},        // step2: Slave on the same lan as transmitters
		{{int(solver.StepSameLan2), 2, 0, 3}},        // step3: Slave on the same lan as transmitters
		{{int(solver.StepIsWPCNic), 1, 1}},           // step4: T-BC receiver must be on WPC NIC
		{{int(solver.StepIsPTP), 1, 1}},              // step5: receiver gets PTP from external GM
		{stepClockClassLessThanInDomain(1, 135, 24)}, // step6: receiver sees GM with clock class < 135 on domain 24
		{{int(solver.StepSameNic), 2, 1, 2}},         // step7: transmitter 1 on same NIC as receiver
		{{int(solver.StepSameNic), 2, 1, 3}},         // step8: transmitter 2 on same NIC as receiver
	}

	// TGM + OC: WPC GM on slots 0+1 (same NIC, GNSS required), downstream OC slave on slot 2.
	// CUT is the OC; keep T-GM off that node so priority-override tests cannot wipe the GM.
	// GrandmasterSibling matches AlgoTelcoGM / PR #328 so both GM ports are solver-selected.
	data.problems[AlgoTGMOCString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}, // step1: first GM iface is WPC with connected GNSS
			{int(solver.StepHasGNSSDevice), 1, 0}},
		{{int(solver.StepIsWPCNic), 1, 1}, // step2: second GM iface is WPC
			{int(solver.StepSameNic), 2, 0, 1}}, //        and on the same NIC
		{{int(solver.StepSameLan2), 2, 0, 2}, // step3: OC slave on same LAN as GM
			{int(solver.StepSameNode), 2, 0, 2, solver.Negative}}, // but on a different node from OC (CUT)
	}

	// TGM + BC: WPC GM on slots 0+1, BC slave on slot 2, BC master on slot 3.
	// CUT is the BC; keep T-GM off that node so priority-override tests cannot wipe the GM.
	data.problems[AlgoTGMBCString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}, // step1: first GM iface is WPC with connected GNSS
			{int(solver.StepHasGNSSDevice), 1, 0}},
		{{int(solver.StepIsWPCNic), 1, 1}, // step2: second GM iface is WPC
			{int(solver.StepSameNic), 2, 0, 1}},
		{{int(solver.StepSameLan2), 2, 0, 2}, // step3: BC slave on same LAN as GM
			{int(solver.StepSameNode), 2, 0, 2, solver.Negative}}, // but BC (CUT) on a different node
		{{int(solver.StepSameNic), 2, 2, 3}}, // step4: BC slave + master on same NIC
	}

	// TGM + BC + downstream OC: WPC GM slots 0+1, BC slave slot 2, BC master slot 3, OC slot 4.
	// CUT is the BC. The downstream OC must not share the GM node: a GNSS PHC and an OC
	// follower on the same node produce a garbage offset and never publish clock_state.
	data.problems[AlgoTGMBCWithSlavesString] = &[][][]int{
		{{int(solver.StepIsWPCNic), 1, 0}, // step1: first GM iface is WPC with connected GNSS
			{int(solver.StepHasGNSSDevice), 1, 0}},
		{{int(solver.StepIsWPCNic), 1, 1}, // step2: second GM iface is WPC
			{int(solver.StepSameNic), 2, 0, 1}},
		{{int(solver.StepSameLan2), 2, 0, 2}, // step3: BC slave on same LAN as GM
			{int(solver.StepSameNode), 2, 0, 2, solver.Negative}}, // but BC (CUT) on a different node
		{{int(solver.StepSameNic), 2, 2, 3}}, // step4: BC slave + master on same NIC
		{{int(solver.StepSameLan2), 2, 3, 4}, // step5: downstream OC on BC master LAN
			{int(solver.StepSameNic), 2, 0, 4, solver.Negative},   // GM and downstream OC on different NICs
			{int(solver.StepSameLan2), 2, 0, 4, solver.Negative},  // GM and downstream OC on different LANs
			{int(solver.StepSameNode), 2, 0, 4, solver.Negative}}, // and on a different node from the GNSS GM
	}

	// Dual NIC BC with slaves: the grandmaster needs 2 ports (one per BC slave
	// port), each directly connected to one of the BC slave ports
	data.problems[AlgoDualNicBCWithSlavesString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2: slave 1 on BC1 master port's LAN
		{{int(solver.StepSameNic), 2, 1, 2}},  // step3: BC1 ports on the same NIC
		{{int(solver.StepSameLan2), 2, 2, 3}}, // step4: GM port 1 on BC1 slave port's LAN
		{{int(solver.StepSameNode), 2, 3, 4}, // step5: GM port 2 on same node as GM port 1
			{int(solver.StepSameNic), 2, 3, 4}}, // step5: and on the same NIC
		{{int(solver.StepSameNode), 2, 2, 5}, // step6: BC2 slave port on the BC node
			{int(solver.StepSameLan2), 2, 4, 5},                  // step6: on GM port 2's LAN
			{int(solver.StepSameNic), 2, 2, 5, solver.Negative}}, // step6: dual nic BC uses 2 different NICs
		{{int(solver.StepSameNic), 2, 5, 6}}, // step7: BC2 ports on the same NIC
		{{int(solver.StepSameLan2), 2, 6, 7}, // step8: slave 2 on BC2 master port's LAN
			{int(solver.StepSameNic), 2, 0, 3, solver.Negative},   // downstream slaves and grandmaster must be on different nics
			{int(solver.StepSameNic), 2, 7, 3, solver.Negative},   // downstream slaves and grandmaster must be on different nics
			{int(solver.StepSameNic), 2, 0, 7, solver.Negative},   // OC slave ports must be on different nics
			{int(solver.StepSameLan2), 2, 5, 7, solver.Negative},  // downstream slaves use different lans to not share same clock
			{int(solver.StepSameLan2), 2, 0, 7, solver.Negative}}, // downstream slaves use different lans to not share same clock

	}
	data.problems[AlgoOCExtGMString] = &[][][]int{
		{{int(solver.StepIsPTP), 1, 0}}, // step1
	}
	data.problems[AlgoDualFollowerExtGMString] = &[][][]int{
		{{int(solver.StepIsPTP), 1, 0}}, // step1
		{{int(solver.StepSameNic), 2, 0, 1}, // step1
			{int(solver.StepIsPTP), 1, 1}},
	}
	data.problems[AlgoBCExtGMString] = &[][][]int{
		{{int(solver.StepIsPTP), 1, 0}},      // step1
		{{int(solver.StepSameNic), 2, 0, 1}}, // step2
	}
	data.problems[AlgoBCWithSlavesExtGMString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2
		{{int(solver.StepSameNic), 2, 1, 2}, // step3
			{int(solver.StepIsPTP), 1, 2}},
	}
	data.problems[AlgoDualNicBCExtGMString] = &[][][]int{
		{{int(solver.StepIsPTP), 1, 0}},      // step1
		{{int(solver.StepSameNic), 2, 0, 1}}, // step2
		{{int(solver.StepIsPTP), 1, 2}, // step3
			{int(solver.StepSameNode), 2, 0, 2}}, // step3
		{{int(solver.StepSameNic), 2, 2, 3},
			{int(solver.StepSameNic), 2, 0, 2, solver.Negative}}, // step4
	}
	data.problems[AlgoDualNicBCWithSlavesExtGMString] = &[][][]int{
		{{int(solver.StepNil), 0, 0}},         // step1
		{{int(solver.StepSameLan2), 2, 0, 1}}, // step2
		{{int(solver.StepSameNic), 2, 1, 2}},  // step3
		{{int(solver.StepSameNode), 2, 2, 4}, // step4
			{int(solver.StepIsPTP), 1, 2},
			{int(solver.StepIsPTP), 1, 4}},
		{{int(solver.StepSameNic), 2, 4, 5}}, // step5
		{{int(solver.StepSameLan2), 2, 5, 6}, // step6
			{int(solver.StepSameNic), 2, 0, 3, solver.Negative},  // downstream slaves and grandmaster must be on different nics
			{int(solver.StepSameNic), 2, 6, 3, solver.Negative}}, // downstream slaves and grandmaster must be on different nics
		{{int(solver.StepSameNic), 2, 2, 4, solver.Negative}, // step 7 dual nic BC uses 2 different NICs
			{int(solver.StepSameNic), 2, 0, 6, solver.Negative}}, // OC slave ports must be on different nics
	}
	// Initializing Solution decoding and mapping
	// allocating all slices
	for _, name := range enabledProblems {
		alloc := make([]int, NumTestClockRoles)
		data.testClockRolesAlgoMapping[name] = &alloc
	}

	// OC
	(*data.testClockRolesAlgoMapping[AlgoOCString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoOCString])[Grandmaster] = 1

	// Dual Follower
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerString])[Grandmaster] = 1
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerString])[Slave2] = 2
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerString])[GrandmasterSibling] = 3

	// BC

	(*data.testClockRolesAlgoMapping[AlgoBCString])[BC1Slave] = 0
	(*data.testClockRolesAlgoMapping[AlgoBCString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoBCString])[Grandmaster] = 2

	// BC with slaves

	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesString])[BC1Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesString])[Grandmaster] = 3

	// Dual NIC BC
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[BC1Slave] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[Grandmaster] = 2
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[GrandmasterSibling] = 3
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[BC2Slave] = 4
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCString])[BC2Master] = 5

	// Dual NIC BC with slaves

	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[BC1Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[Grandmaster] = 3
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[GrandmasterSibling] = 4
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[BC2Slave] = 5
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[BC2Master] = 6
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesString])[Slave2] = 7

	// GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoGMString])[Grandmaster] = 0
	(*data.testClockRolesAlgoMapping[AlgoTelcoGMString])[GrandmasterSibling] = 1

	// T-BC with local T-GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCString])[BC1Slave] = 0           // receiver
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCString])[BC1Master] = 1          // transmitter 1
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCString])[BC2Master] = 2          // transmitter 2
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCString])[Grandmaster] = 3        // local T-GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCString])[GrandmasterSibling] = 4 // T-GM sibling port

	// T-BC with external GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCExtGMString])[BC1Slave] = 0  // receiver
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCExtGMString])[BC1Master] = 1 // transmitter 1
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCExtGMString])[BC2Master] = 2 // transmitter 2

	// T-BC with slaves and local GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesString])[Slave1] = 0      // downstream slave
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesString])[BC1Slave] = 1    // receiver
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesString])[BC1Master] = 2   // transmitter 1
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesString])[BC2Master] = 3   // transmitter 2
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesString])[Grandmaster] = 4 // local GM

	// T-BC with slaves and external GM
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesExtGMString])[Slave1] = 0    // downstream slave
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesExtGMString])[BC1Slave] = 1  // receiver
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesExtGMString])[BC1Master] = 2 // transmitter 1
	(*data.testClockRolesAlgoMapping[AlgoTelcoBCWithSlavesExtGMString])[BC2Master] = 3 // transmitter 2

	// TGM + OC
	(*data.testClockRolesAlgoMapping[AlgoTGMOCString])[Grandmaster] = 0
	(*data.testClockRolesAlgoMapping[AlgoTGMOCString])[GrandmasterSibling] = 1
	(*data.testClockRolesAlgoMapping[AlgoTGMOCString])[Slave1] = 2

	// TGM + BC
	(*data.testClockRolesAlgoMapping[AlgoTGMBCString])[Grandmaster] = 0
	(*data.testClockRolesAlgoMapping[AlgoTGMBCString])[GrandmasterSibling] = 1
	(*data.testClockRolesAlgoMapping[AlgoTGMBCString])[BC1Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoTGMBCString])[BC1Master] = 3

	// TGM + BC with downstream OC
	(*data.testClockRolesAlgoMapping[AlgoTGMBCWithSlavesString])[Grandmaster] = 0
	(*data.testClockRolesAlgoMapping[AlgoTGMBCWithSlavesString])[GrandmasterSibling] = 1
	(*data.testClockRolesAlgoMapping[AlgoTGMBCWithSlavesString])[BC1Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoTGMBCWithSlavesString])[BC1Master] = 3
	(*data.testClockRolesAlgoMapping[AlgoTGMBCWithSlavesString])[Slave1] = 4

	// OC, External GM
	(*data.testClockRolesAlgoMapping[AlgoOCExtGMString])[Slave1] = 0

	// Dual Follower, External GM
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerExtGMString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualFollowerExtGMString])[Slave2] = 1

	// BC, External GM
	(*data.testClockRolesAlgoMapping[AlgoBCExtGMString])[BC1Slave] = 0
	(*data.testClockRolesAlgoMapping[AlgoBCExtGMString])[BC1Master] = 1

	// BC with slaves, External GM

	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesExtGMString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesExtGMString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoBCWithSlavesExtGMString])[BC1Slave] = 2

	// Dual NIC BC, External GM

	(*data.testClockRolesAlgoMapping[AlgoDualNicBCExtGMString])[BC1Slave] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCExtGMString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCExtGMString])[BC2Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCExtGMString])[BC2Master] = 3

	// Dual NIC BC with slaves, External GM
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[Slave1] = 0
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[BC1Master] = 1
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[BC1Slave] = 2
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[BC2Slave] = 4
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[BC2Master] = 5
	(*data.testClockRolesAlgoMapping[AlgoDualNicBCWithSlavesExtGMString])[Slave2] = 6

	for _, name := range enabledProblems {
		// Initializing problems
		solver.GlobalConfig.InitProblem(
			name,
			*data.problems[name],
			*data.testClockRolesAlgoMapping[name],
		)

		// Solve problem
		solver.GlobalConfig.Run(name)
	}

	// print first solution
	solver.GlobalConfig.PrintFirstSolution()

	// store the solutions
	data.solutions = solver.GlobalConfig.GetSolutions()

	// update testconfig found solutions
	initFoundSolutions()
}

// Gets the discovered configuration
func GetFullDiscoveredConfig(namespace string, forceUpdate bool) TestConfig {
	logrus.Infof("Getting ptp configuration for namespace:%s", namespace)
	defer logrus.Infof("Current PTP test config=%s", &GlobalConfig)

	// forceUpdate must rediscover even after a prior failure; otherwise a single
	// discoveryFailure permanently poisons later BeforeEach refreshes.
	if !forceUpdate &&
		(GlobalConfig.Status == DiscoveryFailureStatus || GlobalConfig.Status == DiscoverySuccessStatus) {
		return GlobalConfig
	}

	discoverPTPConfiguration(namespace)
	return GlobalConfig
}

// CreatePtpConfigGrandMaster creates the grandmaster PtpConfig. A single-port
// grandmaster passes one interface name; a dual-port grandmaster (e.g. feeding
// a dual follower clock or the two slave ports of a dual NIC BC) passes two
// interface names, which must belong to the same NIC (single PHC).
func CreatePtpConfigGrandMaster(nodeName string, ifNames ...string) error {
	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}
	// Labeling the grandmaster node
	_, err = nodes.LabelNode(nodeName, pkg.PtpGrandmasterNodeLabel, "")
	if err != nil {
		return fmt.Errorf("error setting Grandmaster node role label: %w", err)
	}

	// Grandmaster - add interface section with auth settings
	gmConfig := GetPtp4lConfigWithAuth(BasePtp4lConfig) + "\npriority1 0\npriority2 0\nclockClass 6"
	for _, ifName := range ifNames {
		gmConfig = AddAuthSettings(AddInterface(gmConfig, ifName, 1))
	}
	ptp4lsysOpts := ptp4lEthernet
	phc2sysOpts := phc2sysGM

	// With a single interface the profile interface is set explicitly; with
	// multiple interfaces the ports are defined by the ptp4lConf sections only.
	var ifNamePtr *string
	if len(ifNames) == 1 {
		ifNamePtr = &ifNames[0]
	}
	return createConfig(pkg.PtpGrandMasterPolicyName,
		ifNamePtr,
		&ptp4lsysOpts,
		gmConfig,
		&phc2sysOpts,
		pkg.PtpGrandmasterNodeLabel,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(defaultSchedulingPriority)),
	)
}

// gnssSerialPort returns the full serial port path for ts2phc.nmea_serialport.
// If deviceID is already an absolute path (e.g. /var/run/ptp/ttyGNSS_TS2PHC
// set by the simulation environment) it is used as-is; otherwise /dev/ is
// prepended for real hardware device names (e.g. gnss0).
func gnssSerialPort(deviceID string) string {
	if strings.HasPrefix(deviceID, "/") {
		return deviceID
	}
	return "/dev/" + deviceID
}

// stripPhc2sysRealtimeOpts removes -r flags so phc2sys does not drive CLOCK_REALTIME.
// Used only when DisableAllSlaveRTUpdate is set (non-VRT Kind). VRT CI keeps -r
// so every profile — including simulated T-GM — disciplines CLOCK_REALTIME.
func stripPhc2sysRealtimeOpts(opts string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(opts, "-r", "")), " ")
}

func CreatePtpConfigWPCGrandMaster(policyName string, nodeName string, ifList []string, deviceID string, label string) error {
	if len(ifList) < 2 {
		return fmt.Errorf("WPC GrandMaster requires at least 2 interfaces on the WPC NIC, found %d (%v) on node %s", len(ifList), ifList, nodeName)
	}
	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}
	_, err = nodes.LabelNode(nodeName, label, "")
	if err != nil {
		return fmt.Errorf("error setting WPC GM node role label %s: %w", label, err)
	}
	_, err = nodes.LabelNode(nodeName, pkg.PtpGrandmasterNodeLabel, "")
	if err != nil {
		return fmt.Errorf("error setting WPC GM grandmaster node role label: %w", err)
	}

	ts2phcConfig := BaseTs2PhcConfig + fmt.Sprintf("\nts2phc.nmea_serialport  %s\n", gnssSerialPort(deviceID))
	ts2phcConfig = fmt.Sprintf("%s\n[%s]\nts2phc.extts_polarity rising\nts2phc.extts_correction 0\n", ts2phcConfig, ifList[0])
	ptp4lConfig := GetPtp4lConfigWithAuth(BasePtp4lConfig) + "boundary_clock_jbod 1\npriority1 0\npriority2 0\nclockClass 6\n"
	ptp4lConfig = AddAuthSettings(AddInterface(ptp4lConfig, ifList[0], 1))
	ptp4lConfig = AddAuthSettings(AddInterface(ptp4lConfig, ifList[1], 1))
	ptp4lsysOpts := ptp4lEthernet
	ts2phcOpts := "--ts2phc.holdover 600"
	ph2sysOpts := fmt.Sprintf("-r -u 0 -m -N 8 -R 16 -s %s -n 24", ifList[0])

	// Hardware T-GM: restore E810 holdover thresholds from main. Simulation leaves
	// settings out and uses the daemon DPLL path (gnss-sim holdover timeout).
	var settingsBlock string
	if !ptphelper.UseGnssSimulation() {
		testParameters, cfgErr := ptptestconfig.GetPtpTestConfig()
		if cfgErr != nil {
			return fmt.Errorf("failed to get test config: %v", cfgErr)
		}
		settingsBlock = fmt.Sprintf(`
    settings:
      LocalMaxHoldoverOffSet: %d
      LocalHoldoverTimeout: %d
      MaxInSpecOffset: %d`,
			metrics.MaxOffsetNs,
			testParameters.GlobalConfig.HoldOverTimeout,
			metrics.MaxInSpecOffsetNs)
	}

	var plugins map[string]*apiextensions.JSON
	yamlData := fmt.Sprintf(`
  e810:
    enableDefaultConfig: false%s
    pins:
      "$iface_master":
         "U.FL2": "0 2"
         "U.FL1": "0 1"
         "SMA2": "0 2"
         "SMA1": "0 1"
    ublxCmds:
      - args:
          - "-P"
          - "29.20"
          - "-z"
          - "CFG-HW-ANT_CFG_VOLTCTRL,1"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-e"
          - "GPS"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-d"
          - "Galileo"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-d"
          - "GLONASS"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-d"
          - "BeiDou"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-d"
          - "SBAS"
        reportOutput: false
      - args:
          - "-P"
          - "29.20"
          - "-t"
          - "-w"
          - "5"
          - "-v"
          - "1"
          - "-e"
          - "SURVEYIN,600,50000"
        reportOutput: true
      - args:
          - "-P"
          - "29.20"
          - "-p"
          - "MON-HW"
        reportOutput: true
      - args:
          - "-P"
          - "29.20"
          - "-p"
          - "CFG-MSG,1,38,248"
        reportOutput: true
`, settingsBlock)

	// Unmarshal the YAML data into a generic map
	var genericMap map[string]interface{}
	err = yaml.Unmarshal([]byte(strings.Replace(yamlData, "$iface_master", ifList[0], -1)), &genericMap)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}

	// Marshal the generic map to JSON
	jsonData, err := json.Marshal(genericMap)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}

	// Unmarshal the JSON data into a map[string]*apiextensions.JSON
	result := make(map[string]*apiextensions.JSON)
	err = json.Unmarshal(jsonData, &result)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}
	plugins = result

	if err := createConfigWithTs2PhcAndPlugins(policyName,
		nil,
		&ptp4lsysOpts,
		ptp4lConfig,
		ts2phcConfig,
		&ph2sysOpts,
		label,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(defaultSchedulingPriority)),
		&ts2phcOpts,
		plugins); err != nil {
		return err
	}
	return nil
}

func CreatePtpConfigTelcoBoundaryClock(configName, nodeName, ifSlaveName string, ifMasterNames []string, firstNicInterface string, deviceID string) error {
	ptpSchedulingPolicy := SCHED_FIFO
	// Sleep for a second to allow previous label on the same node to complete
	time.Sleep(time.Second)
	_, err := nodes.LabelNode(nodeName, pkg.PtpClockUnderTestNodeLabel, "")
	if err != nil {
		logrus.Errorf("Error setting T-BC node role label: %s", err)
	}

	tbcBase := BasePtp4lConfig
	tbcBase = strings.Replace(tbcBase, "announceReceiptTimeout 6", "announceReceiptTimeout 3", 1)
	tbcBase = strings.Replace(tbcBase, "verbose 1", "verbose 0", 1)
	tbcBase = strings.Replace(tbcBase, "summary_interval -4", "summary_interval 0", 1)
	tbcBase = strings.Replace(tbcBase, "clock_class_threshold 7", "clock_class_threshold 135", 1)
	// Leave pi_*_const at 0.0 so linuxptp scales kp/ki to logSyncInterval -4.
	// Fixed 0.60/0.0003 disables that scaling; at 16 Hz the integral is ~300x too small to hold the offset under 10 ns.
	tbcBase = strings.Replace(tbcBase, "neighborPropDelayThresh 20000000", "neighborPropDelayThresh 20000000\nmasterOnly 0", 1)

	// T-BC receiver profile (tbc-tr)
	receiverConfig := tbcBase +
		"\nslaveOnly 0\npriority1 128\npriority2 128\ndomainNumber 24\nclockClass 248" +
		"\nboundary_clock_jbod 1\nclock_type OC\n"
	receiverConfig += fmt.Sprintf("[%s]\nmasterOnly 0\n", ifSlaveName)

	// T-BC transmitter profile (tbc-tt) - multiple transmitter interfaces
	transmitterConfig := tbcBase +
		"\nslaveOnly 0\npriority1 128\npriority2 128\ndomainNumber 24\nclockClass 248" +
		"\nboundary_clock_jbod 1\nclock_type BC\n"
	for _, ifMasterName := range ifMasterNames {
		transmitterConfig += fmt.Sprintf("[%s]\nmasterOnly 1\n", ifMasterName)
	}

	ptp4lsysOpts := ptp4lEthernet
	phc2sysOpts := fmt.Sprintf("-r -n 24 -N 8 -R 16 -u 0 -m -s %s", ifSlaveName)
	ts2phcOpts := "-s generic -a --ts2phc.rh_external_pps 1"

	// T-BC ts2phc configuration - use first port of the NIC
	ts2phcConfig := fmt.Sprintf(`[global]
use_syslog  0
verbose 1
logging_level 7
ts2phc.pulsewidth 100000000
leapfile  /usr/share/zoneinfo/leap-seconds.list
domainNumber 24
uds_address /var/run/ptp4l.0.socket
[%s]
ts2phc.extts_polarity rising
ts2phc.extts_correction -10
ts2phc.master 0
ts2phc.pin_index 1`, firstNicInterface)

	// Match telco-reference PtpConfigTBCWpc.yaml. These are DPLL phase gates,
	// not the suite's PTP offset threshold (MAX_OFFSET_IN_NS, default 100 ns).
	// A 0 s holdover timeout prevents the T-BC from returning to clock class 6.
	localMaxHoldoverOffset := 1500
	localHoldoverTimeout := 14400
	maxInSpecOffset := 100

	// E810 plugin configuration for T-BC
	var plugins map[string]*apiextensions.JSON
	yamlData := fmt.Sprintf(`
  e810:
    enableDefaultConfig: false
    interconnections:
    - gnssInput: false
      id: "$iface_master"
      part: E810-XXVDA4T
      phaseOutputConnectors:
      - SMA1
      upstreamPort: "$iface_slave"
    settings:
      LocalMaxHoldoverOffSet: %d
      LocalHoldoverTimeout: %d
      MaxInSpecOffset: %d
    pins:
      "$iface_master":
         "U.FL2": "0 2"
         "U.FL1": "0 1"
         "SMA2": "0 2"
         "SMA1": "0 1"
`, localMaxHoldoverOffset, localHoldoverTimeout, maxInSpecOffset)

	// Unmarshal the YAML data into a generic map
	var genericMap map[string]interface{}
	interconnectYaml := strings.Replace(yamlData, "$iface_master", firstNicInterface, -1)
	interconnectYaml = strings.Replace(interconnectYaml, "$iface_slave", ifSlaveName, -1)
	err = yaml.Unmarshal([]byte(interconnectYaml), &genericMap)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}

	// Marshal the generic map to JSON
	jsonData, err := json.Marshal(genericMap)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}

	// Unmarshal the JSON data into a map[string]*apiextensions.JSON
	result := make(map[string]*apiextensions.JSON)
	err = json.Unmarshal(jsonData, &result)
	if err != nil {
		logrus.Fatalf("error: %v", err)
	}
	plugins = result

	if err := createTelcoBCConfig(configName,
		receiverConfig,
		transmitterConfig,
		firstNicInterface,
		ifSlaveName,
		&ptp4lsysOpts,
		&phc2sysOpts,
		pkg.PtpClockUnderTestNodeLabel,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(10)),
		ts2phcConfig,
		&ts2phcOpts,
		plugins); err != nil {
		return err
	}
	return nil
}

func CreatePtpConfigBC(policyName, nodeName, ifMasterName, ifSlaveName string, phc2sys bool) (err error) {
	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}
	_, err = nodes.LabelNode(nodeName, pkg.PtpClockUnderTestNodeLabel, "")
	if err != nil {
		return fmt.Errorf("error setting BC node role label: %w", err)
	}

	bcConfig := GetPtp4lConfigWithAuth(BasePtp4lConfig) + "\nboundary_clock_jbod 1\ngmCapable 0"
	// TGMBC cascading-holdover needs the BC to accept upstream announces when the
	// GM clock class is above the default threshold of 7 ("Master clock quality
	// received is greater than configured, ignoring master!"). DualNicBC/HA keep
	// the default 7 so freerun-class GMs are not silently accepted.
	if GlobalConfig.PtpModeDesired == TelcoGMBC {
		bcConfig = strings.Replace(bcConfig, "clock_class_threshold 7", "clock_class_threshold 248", 1)
	}
	bcConfig = AddAuthSettings(AddInterface(bcConfig, ifSlaveName, 0))
	bcConfig = AddAuthSettings(AddInterface(bcConfig, ifMasterName, 1))
	ptp4lsysOpts := ptp4lEthernet

	var phc2sysOpts *string
	temp := phc2sysSlave
	if phc2sys {
		phc2sysOpts = &temp
	} else {
		phc2sysOpts = nil
	}
	return createConfig(policyName,
		nil,
		&ptp4lsysOpts,
		bcConfig,
		phc2sysOpts,
		pkg.PtpClockUnderTestNodeLabel,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(defaultSchedulingPriority)))
}

func CreatePtpConfigOC(profileName, nodeName, ifSlaveName string, phc2sys bool, label string) (err error) {
	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}
	_, err = nodes.LabelNode(nodeName, label, "")
	if err != nil {
		return fmt.Errorf("error setting Slave node role label: %w", err)
	}
	ptp4lsysOpts := ptp4lEthernetSlave
	var phc2sysOpts *string
	temp := phc2sysSlave
	if phc2sys {
		phc2sysOpts = &temp
	} else {
		phc2sysOpts = nil
	}

	// Slave OC - add interface section with auth settings
	slaveConfig := GetPtp4lConfigWithAuth(BasePtp4lConfig)
	// TGMBC: BC may announce freerun class 248 while the WPC GM is still
	// locking. The default threshold of 7 makes the downstream OC ignore the
	// BC ("Master clock quality received is greater than configured"), then
	// start delay measurement against a PHC that is still stepping — which
	// poisons path delay and prevents openshift_ptp_clock_state from ever
	// appearing (parser historically dropped negative path-delay lines).
	if GlobalConfig.PtpModeDesired == TelcoGMBC {
		slaveConfig = strings.Replace(slaveConfig, "clock_class_threshold 7", "clock_class_threshold 248", 1)
	}
	slaveConfig = AddAuthSettings(AddInterface(slaveConfig, ifSlaveName, 0))
	return createConfig(profileName,
		&ifSlaveName,
		&ptp4lsysOpts,
		slaveConfig,
		phc2sysOpts,
		label,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(defaultSchedulingPriority)))
}

func CreatePtpConfigDualFollower(profileName, nodeName, ifSlave1Name, ifSlave2Name string, phc2sys bool, label string) (err error) {
	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}
	_, err = nodes.LabelNode(nodeName, label, "")
	if err != nil {
		return fmt.Errorf("error setting Slave node role label: %w", err)
	}
	ptp4lsysOpts := ptp4lEthernetSlave
	var phc2sysOpts *string
	temp := phc2sysSlave
	if phc2sys {
		phc2sysOpts = &temp
	} else {
		phc2sysOpts = nil
	}

	ptp4lDualFollowerConfig := GetPtp4lConfigWithAuth(BasePtp4lConfig) + "\nslaveOnly 1"
	ptp4lDualFollowerConfig = AddAuthSettings(AddInterface(ptp4lDualFollowerConfig, ifSlave1Name, 0))
	ptp4lDualFollowerConfig = AddAuthSettings(AddInterface(ptp4lDualFollowerConfig, ifSlave2Name, 0))

	return createConfig(profileName,
		nil,
		&ptp4lsysOpts,
		ptp4lDualFollowerConfig,
		phc2sysOpts,
		label,
		ptr.To(int64(defaultPriority)),
		ptpSchedulingPolicy,
		ptr.To(int64(defaultSchedulingPriority)))
}

func PtpConfigOC(isExtGM bool) error {
	var grandmaster, slave1 int

	BestSolution := ""

	if isExtGM {
		if len(*data.solutions[AlgoOCExtGMString]) != 0 {
			BestSolution = AlgoOCExtGMString
		} else {
			return fmt.Errorf("no solution found for OC configuration in External GM mode")
		}
	} else {
		if len(*data.solutions[AlgoOCString]) != 0 {
			BestSolution = AlgoOCString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for OC configuration in Local GM mode")
		}
	}
	logrus.Infof("Configuring best solution= %s", BestSolution)
	switch BestSolution {
	case AlgoOCString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, Slave1)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]

		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave1]]

		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, true, pkg.PtpClockUnderTestNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}

	case AlgoOCExtGMString:

		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]

		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave1]]

		err := CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, true, pkg.PtpClockUnderTestNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}
	}
	return nil
}
func PtpConfigDualFollower(isExtGM bool) error {
	var grandmaster, grandmasterSibling, slave1, slave2 int

	BestSolution := ""

	if isExtGM {
		if len(*data.solutions[AlgoDualFollowerExtGMString]) != 0 {
			BestSolution = AlgoDualFollowerExtGMString
		} else {
			return fmt.Errorf("no solution found for Dual Follower configuration in External GM mode")
		}
	} else {
		if len(*data.solutions[AlgoDualFollowerString]) != 0 {
			BestSolution = AlgoDualFollowerString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for Dual Follower configuration in Local GM mode")
		}
	}
	logrus.Infof("Configuring best solution= %s", BestSolution)
	switch BestSolution {
	case AlgoDualFollowerString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, Slave1)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		grandmasterSibling = (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]
		slave2 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave2]
		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		gmSiblingIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmasterSibling]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave1]]
		slave2If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave2]]

		// The grandmaster needs 2 ports to feed both follower ports directly
		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName, gmSiblingIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigDualFollower(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, slave2If.IfName, true, pkg.PtpClockUnderTestNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}

	case AlgoDualFollowerExtGMString:

		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]
		slave2 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave2]

		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave1]]
		slave2If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave2]]

		err := CreatePtpConfigDualFollower(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, slave2If.IfName, true, pkg.PtpClockUnderTestNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}
	}
	return nil
}

func PtpConfigBC(isExtGM bool) error {
	var grandmaster, bc1Master, bc1Slave, slave1 int

	BestSolution := ""

	if isExtGM {
		if len(*data.solutions[AlgoBCExtGMString]) != 0 {
			BestSolution = AlgoBCExtGMString
		}
		if len(*data.solutions[AlgoBCWithSlavesExtGMString]) != 0 {
			BestSolution = AlgoBCWithSlavesExtGMString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for BC configuration in External GM mode")
		}

	} else {
		if len(*data.solutions[AlgoBCString]) != 0 {
			BestSolution = AlgoBCString
		}
		if len(*data.solutions[AlgoBCWithSlavesString]) != 0 {
			BestSolution = AlgoBCWithSlavesString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for BC configuration in Local GM mode")
		}
	}

	logrus.Infof("Configuring best solution= %s", BestSolution)
	switch BestSolution {
	case AlgoBCWithSlavesString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave, Slave1)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]

		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Slave]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave1]]

		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, true)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, false, pkg.PtpSlave1NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}

	case AlgoBCString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]

		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Slave]]

		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, true)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

	case AlgoBCExtGMString:

		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]

		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Slave]]

		err := CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, true)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}
	case AlgoBCWithSlavesExtGMString:
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]

		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Slave]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave1]]

		err := CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, true)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, false, pkg.PtpSlave1NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}
	}
	return nil
}

// createPtpConfigPhc2SysHA creates a PTP configuration that only handles phc2sys for HA profile management
func createPtpConfigPhc2SysHA(policyName string, nodeName string, haProfiles []string) error {
	// Sleep for a second to allow previous label on the same node to complete
	time.Sleep(time.Second)

	clockUnderTestNodeLabel := pkg.PtpClockUnderTestNodeLabel
	_, err := nodes.LabelNode(nodeName, clockUnderTestNodeLabel, "")
	if err != nil {
		return fmt.Errorf("error setting HA node role label: %w", err)
	}

	ptpSchedulingPolicy := SCHED_OTHER
	configureFifo, err := strconv.ParseBool(os.Getenv("CONFIGURE_FIFO"))
	if err == nil && configureFifo {
		ptpSchedulingPolicy = SCHED_FIFO
	}

	phc2sysOpts := phc2sysDualNicBCHA
	testParameters, errTestParam := ptptestconfig.GetPtpTestConfig()
	if errTestParam == nil && testParameters.GlobalConfig.DisableAllSlaveRTUpdate {
		phc2sysOpts = stripPhc2sysRealtimeOpts(phc2sysOpts)
	}
	ptp4lOpts := "" // no ptp4l options
	phc2sysOptsPtr := &phc2sysOpts

	ptpProfile := ptpv1.PtpProfile{
		Name:                  &policyName,
		Phc2sysOpts:           phc2sysOptsPtr,
		Ptp4lOpts:             &ptp4lOpts,
		PtpSchedulingPolicy:   &ptpSchedulingPolicy,
		PtpSchedulingPriority: ptr.To(int64(65)),
		PtpSettings:           map[string]string{"haProfiles": strings.Join(haProfiles, ",")},
	}

	ptpRecommend := ptpv1.PtpRecommend{
		Profile:  &policyName,
		Priority: ptr.To(int64(5)),
		Match:    []ptpv1.MatchRule{{NodeLabel: &clockUnderTestNodeLabel}},
	}

	policy := ptpv1.PtpConfig{ObjectMeta: metav1.ObjectMeta{Name: policyName, Namespace: PtpLinuxDaemonNamespace},
		Spec: ptpv1.PtpConfigSpec{Profile: []ptpv1.PtpProfile{ptpProfile},
			Recommend: []ptpv1.PtpRecommend{ptpRecommend}}}

	_, err = client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Create(context.Background(), &policy, metav1.CreateOptions{})
	return err
}

// CreatePtpConfigWithUnderscoreProfileNames creates a PtpConfig with profile names containing underscores
// to verify that the webhook accepts underscores in profile names, especially for HA profiles.
// The metadata.name uses hyphens (Kubernetes requirement), but spec.profile[].name uses underscores.
func CreatePtpConfigWithUnderscoreProfileNames() error {
	policyName := pkg.PtpUnderscoreTestPolicyName
	// Profile names with underscores (this is what we're testing)
	profileName1 := "test_profile_bc1"
	profileName2 := "test_profile_bc2"
	haProfileName := "test_ha_profile"

	ptpSchedulingPolicy := SCHED_OTHER
	phc2sysOpts := "-a -r -n 24"
	ptp4lOpts := ""

	// Create HA profile with underscore names in haProfiles setting
	haProfile := ptpv1.PtpProfile{
		Name:                  &haProfileName,
		Phc2sysOpts:           &phc2sysOpts,
		Ptp4lOpts:             &ptp4lOpts,
		PtpSchedulingPolicy:   &ptpSchedulingPolicy,
		PtpSchedulingPriority: ptr.To(int64(65)),
		// haProfiles contains profile names with underscores
		PtpSettings: map[string]string{"haProfiles": profileName1 + "," + profileName2},
	}

	ptpRecommend := ptpv1.PtpRecommend{
		Profile:  &haProfileName,
		Priority: ptr.To(int64(5)),
	}

	policy := ptpv1.PtpConfig{
		ObjectMeta: metav1.ObjectMeta{Name: policyName, Namespace: PtpLinuxDaemonNamespace},
		Spec: ptpv1.PtpConfigSpec{
			Profile:   []ptpv1.PtpProfile{haProfile},
			Recommend: []ptpv1.PtpRecommend{ptpRecommend},
		},
	}

	_, err := client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Create(context.Background(), &policy, metav1.CreateOptions{})
	return err
}

// DeletePtpConfigWithUnderscoreProfileNames deletes the test PtpConfig created for underscore profile name testing
func DeletePtpConfigWithUnderscoreProfileNames() error {
	policyName := pkg.PtpUnderscoreTestPolicyName
	err := client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Delete(context.Background(), policyName, metav1.DeleteOptions{})
	return err
}

func PtpConfigDualNicBC(isExtGM bool, phc2SysHaEnabled bool) error {
	var grandmaster, grandmasterSibling, bc1Master, bc1Slave, slave1, bc2Master, bc2Slave, slave2 int

	BestSolution := ""
	if isExtGM {
		if len(*data.solutions[AlgoDualNicBCExtGMString]) != 0 {
			BestSolution = AlgoDualNicBCExtGMString
		}
		if len(*data.solutions[AlgoDualNicBCWithSlavesExtGMString]) != 0 {
			BestSolution = AlgoDualNicBCWithSlavesExtGMString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for Dual NIC BC configuration in External GM mode")
		}
	} else {
		if len(*data.solutions[AlgoDualNicBCString]) != 0 {
			BestSolution = AlgoDualNicBCString
		}
		if len(*data.solutions[AlgoDualNicBCWithSlavesString]) != 0 {
			BestSolution = AlgoDualNicBCWithSlavesString
		}
		if BestSolution == "" {
			return fmt.Errorf("no solution found for Dual NIC BC configuration in Local GM mode")
		}
	}

	logrus.Infof("Configuring best solution= %s", BestSolution)
	switch BestSolution {
	case AlgoDualNicBCWithSlavesString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave, Slave1)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		grandmasterSibling = (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]
		bc2Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Master]
		bc2Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Slave]
		slave2 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave2]

		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		gmSiblingIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmasterSibling]]
		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Slave]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave1]]
		bc2MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc2Master]]
		bc2SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc2Slave]]
		slave2If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][slave2]]

		// The grandmaster needs 2 ports to feed both BC slave ports directly
		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName, gmSiblingIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, !phc2SysHaEnabled)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster2PolicyName, bc2MasterIf.NodeName,
			bc2MasterIf.IfName, bc2SlaveIf.IfName, false)
		if err != nil {
			logrus.Errorf("Error creating bc2master ptpconfig: %s", err)
		}

		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, false, pkg.PtpSlave1NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}
		err = CreatePtpConfigOC(pkg.PtpSlave2PolicyName, slave2If.NodeName,
			slave2If.IfName, false, pkg.PtpSlave2NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave2 ptpconfig: %s", err)
		}

	case AlgoDualNicBCString:
		solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave)
		grandmaster = (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		grandmasterSibling = (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		bc2Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Master]
		bc2Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Slave]

		gmIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		gmSiblingIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmasterSibling]]
		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Slave]]
		bc2MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc2Master]]
		bc2SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc2Slave]]

		// The grandmaster needs 2 ports to feed both BC slave ports directly
		err := CreatePtpConfigGrandMaster(gmIf.NodeName,
			gmIf.IfName, gmSiblingIf.IfName)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, !phc2SysHaEnabled)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster2PolicyName, bc2MasterIf.NodeName,
			bc2MasterIf.IfName, bc2SlaveIf.IfName, false)
		if err != nil {
			logrus.Errorf("Error creating bc2master ptpconfig: %s", err)
		}

	case AlgoDualNicBCExtGMString:

		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		bc2Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Master]
		bc2Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Slave]

		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Slave]]
		bc2MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc2Master]]
		bc2SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc2Slave]]

		err := CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, !phc2SysHaEnabled)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster2PolicyName, bc2MasterIf.NodeName,
			bc2MasterIf.IfName, bc2SlaveIf.IfName, false)
		if err != nil {
			logrus.Errorf("Error creating bc2master ptpconfig: %s", err)
		}

	case AlgoDualNicBCWithSlavesExtGMString:
		bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
		bc1Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
		slave1 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]
		bc2Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Master]
		bc2Slave = (*data.testClockRolesAlgoMapping[BestSolution])[BC2Slave]
		slave2 = (*data.testClockRolesAlgoMapping[BestSolution])[Slave2]

		bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
		bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Slave]]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave1]]
		bc2MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc2Master]]
		bc2SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc2Slave]]
		slave2If := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][slave2]]

		err := CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
			bc1MasterIf.IfName, bc1SlaveIf.IfName, !phc2SysHaEnabled)
		if err != nil {
			logrus.Errorf("Error creating bc1master ptpconfig: %s", err)
		}

		err = CreatePtpConfigBC(pkg.PtpBcMaster2PolicyName, bc2MasterIf.NodeName,
			bc2MasterIf.IfName, bc2SlaveIf.IfName, false)
		if err != nil {
			logrus.Errorf("Error creating bc2master ptpconfig: %s", err)
		}

		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, false, pkg.PtpSlave1NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
		}
		err = CreatePtpConfigOC(pkg.PtpSlave2PolicyName, slave2If.NodeName,
			slave2If.IfName, false, pkg.PtpSlave2NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Slave2 ptpconfig: %s", err)
		}
	}

	// Create the third HA-specific phc2sys config if HA is enabled
	if phc2SysHaEnabled {
		logrus.Infof("Creating HA ptpconfig")
		// Determine the node for the HA config - use the same node as BC1
		var haNodeName string
		switch BestSolution {
		case AlgoDualNicBCWithSlavesString, AlgoDualNicBCString:
			bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
			bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
			haNodeName = bc1MasterIf.NodeName
		case AlgoDualNicBCExtGMString, AlgoDualNicBCWithSlavesExtGMString:
			bc1Master = (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
			bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[FirstSolution][bc1Master]]
			haNodeName = bc1MasterIf.NodeName
		}

		// Create HA config with profiles from the two BC configs
		haProfiles := []string{pkg.PtpBcMaster1PolicyName, pkg.PtpBcMaster2PolicyName}
		err := createPtpConfigPhc2SysHA(pkg.PtpDualNicBCHAPolicyName, haNodeName, haProfiles)
		if err != nil {
			return fmt.Errorf("failed to create HA ptpconfig: %v", err)
		}
	}

	return nil
}

func PtpConfigTelcoGM(isExtGM bool) error {
	BestSolution := ""
	if len(*data.solutions[AlgoTelcoGMString]) != 0 {
		BestSolution = AlgoTelcoGMString
	}
	switch BestSolution {
	case AlgoTelcoGMString:
		solution := (*data.solutions[BestSolution])[FirstSolution]
		gm0 := (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		gm1 := (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]

		gmIf0 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm0]]
		gmIf1 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm1]]

		ifList := []string{gmIf0.IfName, gmIf1.IfName}

		_, _, deviceID, err := ptphelper.InterfacesByPHCAndPins(GlobalConfig.L2Config, gmIf0.NodeName, gmIf0.IfName)
		if err != nil {
			return fmt.Errorf("WPC NIC for solver GM anchor %s on %s: %w", gmIf0.IfName, gmIf0.NodeName, err)
		}
		if deviceID == "" {
			return fmt.Errorf("WPC NIC for solver GM anchor %s on %s has no GNSS device", gmIf0.IfName, gmIf0.NodeName)
		}
		if ptphelper.IsGnssSimConfigured() {
			// InterfacesByPHCAndPins found /dev/gnss* (netdevsim wpc=1);
			// mark sim mode so hardware-only WPC specs Skip and Simulated
			// T-GM specs run.
			ptphelper.MarkGnssSimNmeaActive()
		}

		err = CreatePtpConfigWPCGrandMaster(pkg.PtpWPCGrandMasterPolicyName, gmIf0.NodeName, ifList, deviceID, pkg.PtpClockUnderTestNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating Grandmaster ptpconfig: %s", err)
			return err
		}
	}
	return nil
}

// preferDiffNodeSolution selects a solver solution where the given roles are placed on
// distinct cluster nodes. Running profiles that should be independent (e.g. a Grandmaster
// and a Boundary Clock) on the same node causes operational issues such as the leap manager
// losing track of the GM ptp4l config path, or event handlers conflicting.
//
// The function iterates through all solutions found by the graph solver for problemName
// and returns the index of the first solution in which every role in roles maps to a
// different node. If no such solution exists (e.g. a single-node lab), it falls back to
// FirstSolution and logs a warning so the test can still run.
//
// Usage:
//
//	solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave)
//	solutionIdx := preferDiffNodeSolution(BestSolution, Grandmaster, BC1Slave, Slave1)
func preferDiffNodeSolution(problemName string, roles ...TestIfClockRoles) int {
	solutions := *data.solutions[problemName]
	roleMapping := *data.testClockRolesAlgoMapping[problemName]
	ifList := GlobalConfig.L2Config.GetPtpIfList()

	roleIndices := make([]int, len(roles))
	for i, r := range roles {
		roleIndices[i] = roleMapping[int(r)]
	}

	for idx, sol := range solutions {
		nodes := make(map[string]bool)
		allDifferent := true
		for _, ri := range roleIndices {
			nodeName := ifList[sol[ri]].NodeName
			if nodes[nodeName] {
				allDifferent = false
				break
			}
			nodes[nodeName] = true
		}
		if allDifferent {
			logrus.Infof("%s: selected solution %d with roles on different nodes", problemName, idx)
			return idx
		}
	}

	logrus.Warnf("%s: no solution with all specified roles on different nodes, using first solution as fallback", problemName)
	return FirstSolution
}

func PtpConfigTelcoBC(isExtGM bool) error {
	// Select the appropriate solution based on whether external GM is used
	BestSolution := AlgoTelcoBCString
	if isExtGM {
		BestSolution = AlgoTelcoBCExtGMString
	}

	if len(*data.solutions[BestSolution]) == 0 {
		return fmt.Errorf("no T-BC solution found for %s", BestSolution)
	}

	// The solver's StepSameNode/Negative constraint already guarantees that the
	// T-BC receiver and local GM are on different nodes, so no soft preference needed.
	solutionIdx := FirstSolution

	// Get interface indices
	bc1Slave := (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
	bc1Master := (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
	bc2Master := (*data.testClockRolesAlgoMapping[BestSolution])[BC2Master]

	bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Slave]]
	bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc1Master]]
	bc2MasterIf := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][bc2Master]]

	// Ensure the leading (first) interface is on the same NIC as the slave interface,
	// using PTP capabilities collected by l2discovery-lib.
	IfList, firstNicInterface, deviceID, err := ptphelper.InterfacesByPHCAndPins(GlobalConfig.L2Config, bc1SlaveIf.NodeName, bc1SlaveIf.IfName)
	if err != nil {
		return err
	}

	if len(IfList) < 2 {
		logrus.Error("T-BC requires at least 2 interfaces on WPC NIC for slave interface")
		return fmt.Errorf("T-BC requires at least 2 interfaces on WPC NIC for slave interface, found %d", len(IfList))
	}

	// Verify all interfaces are on the same NIC
	if bc1SlaveIf.NodeName != bc1MasterIf.NodeName || bc1SlaveIf.NodeName != bc2MasterIf.NodeName {
		return fmt.Errorf("all T-BC interfaces must be on the same node")
	}

	// Create T-BC configuration
	transmitterIfs := []string{bc1MasterIf.IfName, bc2MasterIf.IfName}
	err = CreatePtpConfigTelcoBoundaryClock(pkg.PTPWPCTBCPolicyName,
		bc1SlaveIf.NodeName, bc1SlaveIf.IfName, transmitterIfs, firstNicInterface, deviceID)
	if err != nil {
		logrus.Errorf("Error creating T-BC ptpconfig: %s", err)
		return err
	}

	// Create a local WPC T-GM if not using an external GM. A software ptp4l GM
	// cannot feed the T-BC a phase of sufficient quality: the WPC NIC needs a
	// GNSS-disciplined PHC, same as the TGMBC profile.
	if !isExtGM {
		grandmaster := (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
		grandmasterSibling := (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
		gmIf0 := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmaster]]
		gmIf1 := GlobalConfig.L2Config.GetPtpIfList()[(*data.solutions[BestSolution])[solutionIdx][grandmasterSibling]]

		gmIfList := []string{gmIf0.IfName, gmIf1.IfName}
		_, _, gmDeviceID, gmDeviceErr := ptphelper.InterfacesByPHCAndPins(GlobalConfig.L2Config, gmIf0.NodeName, gmIf0.IfName)
		if gmDeviceErr != nil {
			return fmt.Errorf("TBC WPC T-GM anchor %s on %s: %w", gmIf0.IfName, gmIf0.NodeName, gmDeviceErr)
		}
		if gmDeviceID == "" {
			return fmt.Errorf("TBC WPC T-GM anchor %s on %s has no GNSS device", gmIf0.IfName, gmIf0.NodeName)
		}
		if ptphelper.IsGnssSimConfigured() {
			ptphelper.MarkGnssSimNmeaActive()
		}

		err = CreatePtpConfigWPCGrandMaster(pkg.PtpWPCGrandMasterPolicyName, gmIf0.NodeName, gmIfList, gmDeviceID, pkg.PtpGrandmasterNodeLabel)
		if err != nil {
			logrus.Errorf("Error creating WPC T-GM ptpconfig: %s", err)
			return err
		}
	}

	return nil
}

// PtpConfigTGMOC configures a WPC T-GM as grandmaster with a downstream OC slave.
func PtpConfigTGMOC() error {
	BestSolution := ""
	if len(*data.solutions[AlgoTGMOCString]) != 0 {
		BestSolution = AlgoTGMOCString
	}
	if BestSolution == "" {
		return fmt.Errorf("no solution found for TGMOC configuration")
	}

	solution := (*data.solutions[BestSolution])[FirstSolution]
	gm0 := (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
	gm1 := (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
	slave1 := (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]

	gmIf0 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm0]]
	gmIf1 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm1]]
	slave1If := GlobalConfig.L2Config.GetPtpIfList()[solution[slave1]]

	ifList := []string{gmIf0.IfName, gmIf1.IfName}
	_, _, deviceID, err := ptphelper.InterfacesByPHCAndPins(GlobalConfig.L2Config, gmIf0.NodeName, gmIf0.IfName)
	if err != nil {
		return fmt.Errorf("TGMOC WPC GM anchor %s on %s: %w", gmIf0.IfName, gmIf0.NodeName, err)
	}
	if deviceID == "" {
		return fmt.Errorf("TGMOC WPC GM anchor %s on %s has no GNSS device", gmIf0.IfName, gmIf0.NodeName)
	}
	if ptphelper.IsGnssSimConfigured() {
		ptphelper.MarkGnssSimNmeaActive()
	}

	err = CreatePtpConfigWPCGrandMaster(pkg.PtpWPCGrandMasterPolicyName, gmIf0.NodeName, ifList, deviceID, pkg.PtpGrandmasterNodeLabel)
	if err != nil {
		logrus.Errorf("Error creating WPC Grandmaster ptpconfig: %s", err)
		return err
	}

	err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
		slave1If.IfName, true, pkg.PtpClockUnderTestNodeLabel)
	if err != nil {
		logrus.Errorf("Error creating Slave1 ptpconfig: %s", err)
	}
	return err
}

// PtpConfigTGMBC configures a WPC T-GM as grandmaster with a downstream BC,
// and optionally a downstream OC behind the BC.
func PtpConfigTGMBC() error {
	BestSolution := ""
	if len(*data.solutions[AlgoTGMBCString]) != 0 {
		BestSolution = AlgoTGMBCString
	}
	if len(*data.solutions[AlgoTGMBCWithSlavesString]) != 0 {
		BestSolution = AlgoTGMBCWithSlavesString
	}
	if BestSolution == "" {
		return fmt.Errorf("no solution found for TGMBC configuration")
	}

	logrus.Infof("Configuring best solution= %s", BestSolution)

	solution := (*data.solutions[BestSolution])[FirstSolution]
	gm0 := (*data.testClockRolesAlgoMapping[BestSolution])[Grandmaster]
	gm1 := (*data.testClockRolesAlgoMapping[BestSolution])[GrandmasterSibling]
	gmIf0 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm0]]
	gmIf1 := GlobalConfig.L2Config.GetPtpIfList()[solution[gm1]]

	ifList := []string{gmIf0.IfName, gmIf1.IfName}
	_, _, deviceID, err := ptphelper.InterfacesByPHCAndPins(GlobalConfig.L2Config, gmIf0.NodeName, gmIf0.IfName)
	if err != nil {
		return fmt.Errorf("TGMBC WPC GM anchor %s on %s: %w", gmIf0.IfName, gmIf0.NodeName, err)
	}
	if deviceID == "" {
		return fmt.Errorf("TGMBC WPC GM anchor %s on %s has no GNSS device", gmIf0.IfName, gmIf0.NodeName)
	}
	if ptphelper.IsGnssSimConfigured() {
		ptphelper.MarkGnssSimNmeaActive()
	}

	err = CreatePtpConfigWPCGrandMaster(pkg.PtpWPCGrandMasterPolicyName, gmIf0.NodeName, ifList, deviceID, pkg.PtpGrandmasterNodeLabel)
	if err != nil {
		logrus.Errorf("Error creating WPC Grandmaster ptpconfig: %s", err)
		return err
	}

	bc1Slave := (*data.testClockRolesAlgoMapping[BestSolution])[BC1Slave]
	bc1Master := (*data.testClockRolesAlgoMapping[BestSolution])[BC1Master]
	bc1SlaveIf := GlobalConfig.L2Config.GetPtpIfList()[solution[bc1Slave]]
	bc1MasterIf := GlobalConfig.L2Config.GetPtpIfList()[solution[bc1Master]]

	err = CreatePtpConfigBC(pkg.PtpBcMaster1PolicyName, bc1MasterIf.NodeName,
		bc1MasterIf.IfName, bc1SlaveIf.IfName, true)
	if err != nil {
		logrus.Errorf("Error creating BC ptpconfig: %s", err)
		return err
	}

	if BestSolution == AlgoTGMBCWithSlavesString {
		slave1 := (*data.testClockRolesAlgoMapping[BestSolution])[Slave1]
		slave1If := GlobalConfig.L2Config.GetPtpIfList()[solution[slave1]]
		err = CreatePtpConfigOC(pkg.PtpSlave1PolicyName, slave1If.NodeName,
			slave1If.IfName, false, pkg.PtpSlave1NodeLabel)
		if err != nil {
			logrus.Errorf("Error creating downstream Slave1 ptpconfig: %s", err)
		}
	}
	return err
}

// helper function to add an interface to the ptp4l config
func AddInterface(ptpConfig, iface string, masterOnly int) (updatedPtpConfig string) {
	return fmt.Sprintf("%s\n[%s]\nmasterOnly %d", ptpConfig, iface, masterOnly)
}

// AddAuthSettings appends spp and active_key_id to the config if auth is enabled
// Use this after adding interface sections to add auth settings
func AddAuthSettings(ptpConfig string) string {
	if IsAuthEnabled() {
		return ptpConfig + "\nspp 1\nactive_key_id 1"
	}
	return ptpConfig
}

// envIntDefault returns the integer value of the named environment variable,
// or def when it is unset or invalid.
func envIntDefault(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		logrus.Warnf("Ignoring invalid %s=%q: %v", name, raw, err)
		return def
	}
	return value
}

// createTelcoBCConfig creates a multi-profile PTP config for Telco Boundary Clock
// with separate receiver (tbc-tr) and transmitter (tbc-tt) profiles
func createTelcoBCConfig(configName string, receiverConfig, transmitterConfig, leadingIface, upstreamIface string, ptp4lOpts, phc2sysOpts *string, nodeLabel string, priority *int64, ptpSchedulingPolicy string, ptpSchedulingPriority *int64, ts2phcConfig string, ts2phcOpts *string, plugins map[string]*apiextensions.JSON) error {
	// Create receiver profile (tbc-tr)
	receiverProfileName := "tbc-tr"
	receiverProfile := ptpv1.PtpProfile{
		Name:                  &receiverProfileName,
		Interface:             nil,
		Phc2sysOpts:           phc2sysOpts,
		Ptp4lOpts:             ptp4lOpts,
		PtpSchedulingPolicy:   &ptpSchedulingPolicy,
		PtpSchedulingPriority: ptpSchedulingPriority,
		Ts2PhcOpts:            ts2phcOpts,
		Plugins:               plugins,
		PtpSettings: map[string]string{
			// Without an explicit clockType the daemon falls back to the
			// ptp4l clock_type option, treating this profile as an OC/BC.
			// T-BC mode is required for the clock class state machine and
			// holdover behavior.
			"clockType":                "T-BC",
			"leadingInterface":         leadingIface,
			"upstreamPort":             upstreamIface,
			"inSyncConditionThreshold": strconv.Itoa(envIntDefault("PTP_TBC_IN_SYNC_CONDITION_THRESHOLD_NS", 10)),
			"inSyncConditionTimes":     strconv.Itoa(envIntDefault("PTP_TBC_IN_SYNC_CONDITION_TIMES", 12)),
			"logReduce":                "false",
		},
	}
	if receiverConfig != "" {
		receiverProfile.Ptp4lConf = &receiverConfig
	}
	if ts2phcConfig != "" {
		receiverProfile.Ts2PhcConf = &ts2phcConfig
	}

	// Create transmitter profile (tbc-tt)
	transmitterProfileName := "tbc-tt"
	transmitterProfile := ptpv1.PtpProfile{
		Name:                  &transmitterProfileName,
		Interface:             nil,
		Phc2sysOpts:           nil, // No phc2sys for transmitter
		Ptp4lOpts:             ptp4lOpts,
		PtpSchedulingPolicy:   &ptpSchedulingPolicy,
		PtpSchedulingPriority: ptpSchedulingPriority,
		Plugins:               nil,
		PtpSettings:           map[string]string{"logReduce": "false", "controllingProfile": receiverProfileName},
	}
	if transmitterConfig != "" {
		transmitterProfile.Ptp4lConf = &transmitterConfig
	}

	matchRule := ptpv1.MatchRule{NodeLabel: &nodeLabel}
	ptpRecommendTR := ptpv1.PtpRecommend{Profile: &receiverProfileName, Priority: priority, Match: []ptpv1.MatchRule{matchRule}}
	ptpRecommendTT := ptpv1.PtpRecommend{Profile: &transmitterProfileName, Priority: priority, Match: []ptpv1.MatchRule{matchRule}}

	ptpConfig := ptpv1.PtpConfig{
		ObjectMeta: metav1.ObjectMeta{Name: configName, Namespace: PtpLinuxDaemonNamespace},
		Spec: ptpv1.PtpConfigSpec{
			Profile:   []ptpv1.PtpProfile{receiverProfile, transmitterProfile},
			Recommend: []ptpv1.PtpRecommend{ptpRecommendTR, ptpRecommendTT},
		},
	}

	_, err := client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Create(context.Background(), &ptpConfig, metav1.CreateOptions{})
	return err
}

func createConfigWithTs2PhcAndPlugins(profileName string, ifaceName, ptp4lOpts *string, ptp4lConfig string, ts2phcConfig string, phc2sysOpts *string, nodeLabel string, priority *int64, ptpSchedulingPolicy string, ptpSchedulingPriority *int64, ts2phcOpts *string, plugins map[string]*apiextensions.JSON) error {
	thresholds := ptpv1.PtpClockThreshold{}

	testParameters, err := ptptestconfig.GetPtpTestConfig()
	if err != nil {
		return fmt.Errorf("failed to get test config: %v", err)
	}
	thresholds.MaxOffsetThreshold = int64(testParameters.GlobalConfig.MaxOffset)
	thresholds.MinOffsetThreshold = int64(testParameters.GlobalConfig.MinOffset)
	ptpSettings := map[string]string{"logReduce": "false"}
	ptpProfile := ptpv1.PtpProfile{Name: &profileName, Interface: ifaceName, Phc2sysOpts: phc2sysOpts, Ptp4lOpts: ptp4lOpts, PtpSchedulingPolicy: &ptpSchedulingPolicy, PtpSchedulingPriority: ptpSchedulingPriority,
		PtpClockThreshold: &thresholds, Ts2PhcOpts: ts2phcOpts, Plugins: plugins, PtpSettings: ptpSettings}
	if ptp4lConfig != "" {
		ptpProfile.Ptp4lConf = &ptp4lConfig
	}
	if ts2phcConfig != "" {
		ptpProfile.Ts2PhcConf = &ts2phcConfig
	}
	matchRule := ptpv1.MatchRule{NodeLabel: &nodeLabel}
	ptpRecommend := ptpv1.PtpRecommend{Profile: &profileName, Priority: priority, Match: []ptpv1.MatchRule{matchRule}}

	policy := ptpv1.PtpConfig{ObjectMeta: metav1.ObjectMeta{Name: profileName, Namespace: PtpLinuxDaemonNamespace},
		Spec: ptpv1.PtpConfigSpec{Profile: []ptpv1.PtpProfile{ptpProfile},
			Recommend: []ptpv1.PtpRecommend{ptpRecommend}}}
	_, err = client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Create(context.Background(), &policy, metav1.CreateOptions{})
	return err
}

// helper function to create a ptpconfig
func createConfig(profileName string, ifaceName, ptp4lOpts *string, ptp4lConfig string, phc2sysOpts *string, nodeLabel string, priority *int64, ptpSchedulingPolicy string, ptpSchedulingPriority *int64) error {
	thresholds := ptpv1.PtpClockThreshold{}

	testParameters, err := ptptestconfig.GetPtpTestConfig()
	if err != nil {
		return fmt.Errorf("failed to get test config: %v", err)
	}
	thresholds.MaxOffsetThreshold = int64(testParameters.GlobalConfig.MaxOffset)
	thresholds.MinOffsetThreshold = int64(testParameters.GlobalConfig.MinOffset)
	thresholds.HoldOverTimeout = defaultHoldOverTimeout

	if testParameters.GlobalConfig.DisableAllSlaveRTUpdate && nodeLabel != pkg.PtpGrandmasterNodeLabel && phc2sysOpts != nil {
		noRT := stripPhc2sysRealtimeOpts(*phc2sysOpts)
		phc2sysOpts = &noRT
	}

	ptpProfile := ptpv1.PtpProfile{Name: &profileName, Interface: ifaceName, Phc2sysOpts: phc2sysOpts, Ptp4lOpts: ptp4lOpts, PtpSchedulingPolicy: &ptpSchedulingPolicy, PtpSchedulingPriority: ptpSchedulingPriority,
		PtpClockThreshold: &thresholds}

	if ptp4lConfig != "" {
		ptpProfile.Ptp4lConf = &ptp4lConfig
	}
	matchRule := ptpv1.MatchRule{NodeLabel: &nodeLabel}
	ptpRecommend := ptpv1.PtpRecommend{Profile: &profileName, Priority: priority, Match: []ptpv1.MatchRule{matchRule}}

	policy := ptpv1.PtpConfig{ObjectMeta: metav1.ObjectMeta{Name: profileName, Namespace: PtpLinuxDaemonNamespace},
		Spec: ptpv1.PtpConfigSpec{Profile: []ptpv1.PtpProfile{ptpProfile},
			Recommend: []ptpv1.PtpRecommend{ptpRecommend}}}

	_, err = client.Client.PtpConfigs(PtpLinuxDaemonNamespace).Create(context.Background(), &policy, metav1.CreateOptions{})
	return err
}

// Discovers the PTP configuration
func discoverPTPConfiguration(namespace string) {
	var ptpConfigClockUnderTest []*ptpv1.PtpConfig

	configList, err := client.Client.PtpConfigs(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		logrus.Errorf("error getting ptpconfig list, err=%s", err)
	}
	logrus.Infof("%d ptpconfig objects recovered", len(configList.Items))
	resetConfig()
	for profileIndex := range configList.Items {
		for _, r := range configList.Items[profileIndex].Spec.Recommend {
			for _, m := range r.Match {
				if m.NodeLabel == nil {
					continue
				}
				if *m.NodeLabel == pkg.PtpClockUnderTestNodeLabel {
					ptpConfigClockUnderTest = append(ptpConfigClockUnderTest, &configList.Items[profileIndex])
				}

				// Grand master, slave 1 and slave 2 are checked as they are always created by the test program
				if GlobalConfig.PtpModeDesired != Discovery && GlobalConfig.PtpModeDesired != None {
					if *m.NodeLabel == pkg.PtpGrandmasterNodeLabel {
						GlobalConfig.DiscoveredGrandMasterPtpConfig = (*ptpDiscoveryRes)(&configList.Items[profileIndex])
					}
					if *m.NodeLabel == pkg.PtpSlave1NodeLabel {
						GlobalConfig.DiscoveredSlave1PtpConfig = (*ptpDiscoveryRes)(&configList.Items[profileIndex])
					}
					if *m.NodeLabel == pkg.PtpSlave2NodeLabel {
						GlobalConfig.DiscoveredSlave2PtpConfig = (*ptpDiscoveryRes)(&configList.Items[profileIndex])
					}
				}
			}
		}
	}
	discoverMode(ptpConfigClockUnderTest)

	if GlobalConfig.PtpModeDesired == TelcoGMOC && GlobalConfig.PtpModeDiscovered == OrdinaryClock && GlobalConfig.DiscoveredGrandMasterPtpConfig != nil {
		GlobalConfig.PtpModeDiscovered = TelcoGMOC
		GlobalConfig.DiscoveredSlave1PtpConfig = GlobalConfig.DiscoveredClockUnderTestPtpConfig
	}
	if GlobalConfig.PtpModeDesired == TelcoGMBC && GlobalConfig.PtpModeDiscovered == BoundaryClock && GlobalConfig.DiscoveredGrandMasterPtpConfig != nil {
		GlobalConfig.PtpModeDiscovered = TelcoGMBC
	}
}

func resetConfig() {
	GlobalConfig.Status = DiscoveryFailureStatus
	// Clear discovered mode so a failed rediscovery cannot leave a stale
	// PtpModeDiscovered (e.g. TGM) that lets later Its run and panic on nil pods
	// after another suite wiped PtpConfigs mid-run.
	GlobalConfig.PtpModeDiscovered = None
	GlobalConfig.DiscoveredClockUnderTestPod = nil
	GlobalConfig.DiscoveredClockUnderTestPtpConfig = nil
	GlobalConfig.DiscoveredClockUnderTestSecondaryPtpConfig = nil
	GlobalConfig.DiscoveredSlave1PtpConfig = nil
	GlobalConfig.DiscoveredSlave2PtpConfig = nil
	GlobalConfig.DiscoveredGrandMasterPtpConfig = nil
}

// Helper function analysing ptpconfig to deduce the actual ptp configuration
func discoverMode(ptpConfigClockUnderTest []*ptpv1.PtpConfig) {
	GlobalConfig.Status = DiscoveryFailureStatus

	if len(ptpConfigClockUnderTest) == 0 {
		logrus.Warnf("No Configs present, cannot discover")
		return
	}
	numBc := 0
	numSecondaryBC := 0
	numPhc2SysHa := 0
	var allMasterIfs []string
	var allFollowerIfs []string
	logrus.Infof("Number of ptpconfigs under test: %d", len(ptpConfigClockUnderTest))
	for _, ptpConfig := range ptpConfigClockUnderTest {
		logrus.Infof("Analyzing ptpconfig: %s", ptpConfig.Name)

		masterIfStrings := ptpv1.GetInterfaces(*ptpConfig, ptpv1.Master)
		masterIfCount := len(masterIfStrings)
		followerIfStrings := ptpv1.GetInterfaces(*ptpConfig, ptpv1.Slave)
		slaveIfCount := len(followerIfStrings)

		allMasterIfs = append(allMasterIfs, masterIfStrings...)
		allFollowerIfs = append(allFollowerIfs, followerIfStrings...)

		// OC
		if masterIfCount == 0 && slaveIfCount == 1 && len(ptpConfigClockUnderTest) == 1 {
			GlobalConfig.PtpModeDiscovered = OrdinaryClock
			GlobalConfig.Status = DiscoverySuccessStatus
			GlobalConfig.DiscoveredClockUnderTestPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
			break
		}
		// Dual Follower
		if masterIfCount == 0 && slaveIfCount == 2 && len(ptpConfigClockUnderTest) == 1 {
			GlobalConfig.PtpModeDiscovered = DualFollowerClock
			GlobalConfig.Status = DiscoverySuccessStatus
			GlobalConfig.DiscoveredClockUnderTestPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
			break
		}
		logrus.Infof("ptptConfig: %s, masterIfCount: %d, slaveIfCount: %d", ptpConfig.Name, masterIfCount, slaveIfCount)
		// BC, Dual NIC BC and Dual NIC BC HA
		if masterIfCount >= 1 && slaveIfCount >= 1 {
			if numBc == 0 {
				GlobalConfig.DiscoveredClockUnderTestPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
			}
			if numBc == 1 {
				GlobalConfig.DiscoveredClockUnderTestSecondaryPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
			}
			numBc++
			if ptphelper.IsSecondaryBc(ptpConfig) {
				numSecondaryBC++
			}
		} else if ptphelper.ConfigIsPhc2SysHa(ptpConfig) {
			numPhc2SysHa++
		}

		// T-BC state: Check for two profiles (tbc-tr and tbc-tt)
		if len(ptpConfig.Spec.Profile) == 2 {
			hasTbcTr := false
			hasTbcTt := false
			for _, profile := range ptpConfig.Spec.Profile {
				if profile.Name != nil {
					q := ptphelper.QualifyProfileName(ptpConfig.Name, *profile.Name)
					if q == ptphelper.QualifyProfileName(ptpConfig.Name, "tbc-tr") {
						hasTbcTr = true
					} else if q == ptphelper.QualifyProfileName(ptpConfig.Name, "tbc-tt") {
						hasTbcTt = true
					}
				}
			}
			if hasTbcTr && hasTbcTt {
				GlobalConfig.DiscoveredClockUnderTestPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
				GlobalConfig.PtpModeDiscovered = TelcoBoundaryClock
				GlobalConfig.Status = DiscoverySuccessStatus
				logrus.Info("Detected T-BC configuration with tbc-tr and tbc-tt profiles")
				continue
			}
		}

		//WPC GM state
		if masterIfCount >= 2 && slaveIfCount == 0 && !strings.EqualFold(*ptpConfig.Spec.Profile[0].Ts2PhcConf, "") {
			if numBc == 0 {
				GlobalConfig.DiscoveredClockUnderTestPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
			}
			GlobalConfig.PtpModeDiscovered = TelcoGrandMasterClock
			GlobalConfig.Status = DiscoverySuccessStatus
			GlobalConfig.DiscoveredGrandMasterPtpConfig = (*ptpDiscoveryRes)(ptpConfig)
		}
	}
	logrus.Infof("BCs found: %d, SecondaryBCs found: %d, Phc2Sys HA configs found: %d", numBc, numSecondaryBC, numPhc2SysHa)
	switch numBc {
	case 1:
		GlobalConfig.PtpModeDiscovered = BoundaryClock
		GlobalConfig.Status = DiscoverySuccessStatus
	case 2:
		switch numSecondaryBC {
		case 1:
			GlobalConfig.PtpModeDiscovered = DualNICBoundaryClock
			GlobalConfig.Status = DiscoverySuccessStatus
		case 2:
			if numPhc2SysHa == 1 {
				GlobalConfig.PtpModeDiscovered = DualNICBoundaryClockHA
				GlobalConfig.Status = DiscoverySuccessStatus
			}
		}
	}

	pod, err := ptphelper.GetPTPPodWithPTPConfig((*ptpv1.PtpConfig)(GlobalConfig.DiscoveredClockUnderTestPtpConfig))
	if err != nil {
		logrus.Errorf("Could not determine ptp daemon pod selected by ptpconfig: %s", err)
		GlobalConfig.Status = DiscoveryFailureStatus
	}
	GlobalConfig.DiscoveredClockUnderTestPod = pod
	GlobalConfig.DiscoveredFollowerInterfaces = allFollowerIfs
	GlobalConfig.DiscoveredMasterInterfaces = allMasterIfs
}

func GetPodsRunningPTP4l(fullConfig *TestConfig) (podList []*v1core.Pod, err error) {
	allPTPConfigs := []*ptpv1.PtpConfig{}

	allPTPConfigs = append(allPTPConfigs,
		(*ptpv1.PtpConfig)(fullConfig.DiscoveredClockUnderTestPtpConfig),
		(*ptpv1.PtpConfig)(fullConfig.DiscoveredClockUnderTestSecondaryPtpConfig),
		(*ptpv1.PtpConfig)(fullConfig.DiscoveredSlave1PtpConfig),
		(*ptpv1.PtpConfig)(fullConfig.DiscoveredSlave2PtpConfig),
		(*ptpv1.PtpConfig)(fullConfig.DiscoveredGrandMasterPtpConfig),
	)

	podNames := []string{}
	for _, aPTPConfig := range allPTPConfigs {
		if aPTPConfig == nil {
			continue
		}
		var aPod *v1core.Pod
		aPod, err = ptphelper.GetPTPPodWithPTPConfig(aPTPConfig)
		if err != nil {
			return podList, fmt.Errorf("could not determine pod managing this ptpconfig, err: %v", err)
		}
		if aPod == nil {
			return podList, fmt.Errorf("could not determine pod managing this ptpconfig, err: pod not found")
		}
		podList = append(podList, aPod)
		podNames = append(podNames, aPod.Name)
	}
	logrus.Infof("List of pods running ptp4l: %v", podNames)
	return podList, nil
}

// GetPodsRunningProfile returns the linuxptp-daemon pods on the nodes to which
// the named PtpConfig profile is recommended. Looking at every daemon pod is
// expensive: log-regex waits against pods that do not run the profile only
// burn their full timeout.
func GetPodsRunningProfile(configName, profileName string) ([]v1core.Pod, error) {
	ctx := context.Background()
	config, err := client.Client.PtpV1Interface.PtpConfigs(PtpLinuxDaemonNamespace).Get(ctx, configName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("could not get ptpconfig %s: %v", configName, err)
	}

	nodeNames := map[string]bool{}
	for _, recommend := range config.Spec.Recommend {
		if recommend.Profile == nil || *recommend.Profile != profileName {
			continue
		}
		for _, match := range recommend.Match {
			if match.NodeName != nil && *match.NodeName != "" {
				nodeNames[*match.NodeName] = true
				continue
			}
			if match.NodeLabel == nil || *match.NodeLabel == "" {
				continue
			}
			nodes, err := client.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{
				LabelSelector: fmt.Sprintf("%s=", *match.NodeLabel),
			})
			if err != nil {
				return nil, fmt.Errorf("could not list nodes with label %s: %v", *match.NodeLabel, err)
			}
			for _, node := range nodes.Items {
				nodeNames[node.Name] = true
			}
		}
	}
	if len(nodeNames) == 0 {
		return nil, fmt.Errorf("no recommended nodes found for profile %s/%s", configName, profileName)
	}

	pods, err := client.Client.CoreV1().Pods(PtpLinuxDaemonNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app=linuxptp-daemon",
	})
	if err != nil {
		return nil, fmt.Errorf("could not list linuxptp-daemon pods: %v", err)
	}
	result := []v1core.Pod{}
	for _, pod := range pods.Items {
		if nodeNames[pod.Spec.NodeName] {
			result = append(result, pod)
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("no linuxptp-daemon pod found on recommended nodes for profile %s/%s", configName, profileName)
	}
	return result, nil
}

// CreateTestSecretForVolumeMountTest creates a test secret for volume mount cleanup testing
func CreateTestSecretForVolumeMountTest(namespace string) *v1core.Secret {
	return &v1core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.PtpTestVolumeSecretName,
			Namespace: namespace,
		},
		StringData: map[string]string{
			"test-key.conf": `[security_association]
spp 1
seqid_window 20
1 AES128 HEX:FAF48EBA01E7C5966A76CB787AED4E7B
2 SHA256-128 HEX:F8ADC6B8B8E9AA709106BA42481EC9E29607334DE2C3C737A11A12931DB27F8C
`,
		},
	}
}

// CreatePtpConfigForVolumeMountTest creates a PtpConfig for volume mount cleanup testing
func CreatePtpConfigForVolumeMountTest(nodeName string, interfaceName string) *ptpv1.PtpConfig {
	name := pkg.PtpVolumeMountCleanPolicyName
	priority := int64(10)
	ptp4lOpts := "-2"
	phc2sysOpts := fmt.Sprintf("-a -r -r -n 24 -N 8 -R 16 -s %s -m", interfaceName)

	ptp4lConf := fmt.Sprintf(`[global]
sa_file /etc/ptp-secret-mount/%s/test-key.conf
spp -1
logging_level 6
summary_interval 0

[%s]
masterOnly 0
spp 1
active_key_id 1
`, pkg.PtpTestVolumeSecretName, interfaceName)

	return &ptpv1.PtpConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: PtpLinuxDaemonNamespace,
		},
		Spec: ptpv1.PtpConfigSpec{
			Profile: []ptpv1.PtpProfile{
				{
					Name:        &name,
					Interface:   &interfaceName,
					Ptp4lOpts:   &ptp4lOpts,
					Phc2sysOpts: &phc2sysOpts,
					Ptp4lConf:   &ptp4lConf,
				},
			},
			Recommend: []ptpv1.PtpRecommend{
				{
					Profile:  &name,
					Priority: &priority,
					Match: []ptpv1.MatchRule{
						{
							NodeName: &nodeName,
						},
					},
				},
			},
		},
	}
}
