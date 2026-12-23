package v2alpha1

import (
	"fmt"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClockChain represents the root configuration structure for clock chain configuration.
// It defines the complete system including shared definitions, subsystem structure,
// and behavioral rules for source management.
type ClockChain struct {
	// CommonDefinitions includes definitions applied to multiple entities within the chain,
	// such as ESync configurations. They can be referenced in the relevant entities by name,
	// to avoid multiple copies.
	CommonDefinitions *CommonDefinitions `json:"commonDefinitions,omitempty" yaml:"commonDefinitions,omitempty"`

	// Structure defines the system structure as a list of atomic synchronization subsystems.
	// Must contain at least one subsystem.
	Structure []Subsystem `json:"structure" yaml:"structure"`

	// Behavior defines the system behavior based on synchronization sources, conditions and
	// associated actions. The conditions for the sources can be "init", "locked" or "lost".
	// The "init" condition initializes the hardware in each subsystem to allow the "Acquiring" state.
	// Bidirectional links between different subsystems can remain disconnected, as the desired link
	// direction is still unknown. The "locked" condition in one of the subsystems will configure
	// the bidirectional links to be disciplined by the locked subsystem. If more than one subsystem
	// is locked, the source with the smaller index will have higher priority. If the active source
	// is lost, and no other sources are "locked", the subsystem of the last active source may enter
	// holdover (subject to the daemon holdover decision). Other subsystems will be connected to
	// follow the DPLL in holdover.
	Behavior *Behavior `json:"behavior,omitempty" yaml:"behavior,omitempty"`
}

// CommonDefinitions contains shared definitions used across the configuration.
// This section includes definitions applied to multiple entities within the chain,
// such as ESync configurations. They can be referenced in the relevant entities by name,
// to avoid multiple copies.
type CommonDefinitions struct {
	// ESyncDefinitions is an array of named eSync configurations that can be referenced
	// by name from pin configurations throughout the system.
	ESyncDefinitions []ESyncDefinition `json:"eSyncDefinitions,omitempty" yaml:"eSyncDefinitions,omitempty"`

	// RefSyncDefinitions is an array of named reference sync configurations that can be
	// referenced by name from pin configurations throughout the system.
	// A ref-sync configuration typically ties a reference sync definition to a specific
	// related pin or board label.
	RefSyncDefinitions []RefSyncDefinition `json:"refSyncDefinitions,omitempty" yaml:"refSyncDefinitions,omitempty"`
}

// ESyncDefinition defines a named eSync configuration that can be referenced by name from pin configurations.
type ESyncDefinition struct {
	// Name is a unique identifier for this eSync configuration
	Name string `json:"name" yaml:"name"`

	// ESyncConfig contains the eSync feature configuration parameters
	ESyncConfig ESyncConfig `json:"eSyncConfig" yaml:"eSyncConfig"`
}

// RefSyncDefinition defines a named reference sync configuration that can be
// referenced by name from pin configurations. It optionally relates to a specific
// pin board label.
type RefSyncDefinition struct {
	// Name is a unique identifier for this ref-sync configuration
	Name string `json:"name" yaml:"name"`

	// RelatedPinBoardLabel is an optional label for a related pin/board
	RelatedPinBoardLabel string `json:"relatedPinBoardLabel,omitempty" yaml:"relatedPinBoardLabel,omitempty"`
}

// ESyncConfig represents eSync feature configuration.
// eSync provides a method to embed synchronization information in phase signals.
type ESyncConfig struct {
	// TransferFrequency is the configurable transfer frequency in Hz (required)
	TransferFrequency int64 `json:"transferFrequency" yaml:"transferFrequency"`

	// EmbeddedSyncFrequency is the embedded sync frequency in Hz. If omitted, set to 1Hz (1PPS). Default: 1
	EmbeddedSyncFrequency int64 `json:"embeddedSyncFrequency,omitempty" yaml:"embeddedSyncFrequency,omitempty"`

	// DutyCyclePct is the phase signal pulse duty cycle in percent. If omitted, set to 25%. Default: 25
	DutyCyclePct int64 `json:"dutyCyclePct,omitempty" yaml:"dutyCyclePct,omitempty"`
}

// Behavior defines the system behavior based on synchronization sources, conditions and associated actions.
// The conditions for the sources can be "default", "locked" or "lost".
type Behavior struct {
	// Sources of frequency, phase and time reference. Sources are identified by subsystem name and board label,
	// tying them to the specific subsystem entity. Sources are characterized by type and can be referenced
	// system-wide by the name.
	Sources []SourceConfig `json:"sources,omitempty" yaml:"sources,omitempty"`

	// Conditions define behavior rules that evaluate sources and apply desired states when triggered.
	Conditions []Condition `json:"conditions,omitempty" yaml:"conditions,omitempty"`
}

// SourceTypeID represents the types of Sources that can be defined
// +kubebuilder:validation:Enum=ptpTimeReceiver;gnss;dpllPhaseLocked
type SourceTypeID string

const (
	// SourceTypePTP is an incoming PTP timesource
	SourceTypePTP SourceTypeID = "ptpTimeReceiver"
	// SourceTypeGNSS is an incoming GNSS timesource
	SourceTypeGNSS SourceTypeID = "gnss"
	// SourceTypeDPLL represents a DPLL timesource
	SourceTypeDPLL SourceTypeID = "dpllPhaseLocked"
)

// SourceConfig defines a source of frequency, phase and time reference.
// Sources are identified by subsystem name and board label, tying them to the specific subsystem entity.
// Sources are characterized by type and can be referenced system-wide by the name.
type SourceConfig struct {
	// Name is the source name that must be unique system-wide
	Name string `json:"name" yaml:"name"`

	// Subsystem references the subsystem name from structure[].name.
	// The subsystem's network interface will be used to derive the clock ID.
	Subsystem string `json:"subsystem" yaml:"subsystem"`

	// SourceType identifies the source type. Valid values: "ptpTimeReceiver", "gnss", "dpllPhaseLocked"
	// If sourceType is ptpTimeReceiver, ptpTimeReceivers must be specified.
	// If sourceType is gnss, gnssConfig must be specified.
	SourceType SourceTypeID `json:"sourceType" yaml:"sourceType"`

	// BoardLabel and subsystem together unambiguously identify the subsystem and the DPLL pin receiving the source
	BoardLabel string `json:"boardLabel,omitempty" yaml:"boardLabel,omitempty"`

	// PTPTimeReceivers are ports configured to act as PTP time receivers
	// (required if the sourceType is set to 'ptpTimeReceiver')
	PTPTimeReceivers []string `json:"ptpTimeReceivers,omitempty" yaml:"ptpTimeReceivers,omitempty"`

	// GNSSConfig specifies the configuration for the GNSS source
	// (required if the sourceType is set to 'gnss')
	// +optional
	GNSSConfig *GNSSConfig `json:"gnssConfig,omitempty" yaml:"gnssConfig,omitempty"`
}

// GNSSConfig defines all configuration of a GNSS source
type GNSSConfig struct {
	// GNSSInit defines all user-configurable UBLX configuration commands for this GNSS source
	Init GNSSInit `json:"init" yaml:"init"`

	// Match defines a mechanism to find a GNSS device on the system.  If omitted, autodetects the best-available GNSS source
	// +optional
	Match *GNSSMatcher `json:"match,omitempty" yaml:"match,omitempty"`
}

// ConstellationID is a single GPS constellation identifier string
// +kubebuilder:validation:Enum=GPS;Galileo;GLONASS;BeiDou;SBAS
type ConstellationID string

const (
	// ConstellationGPS is the id for the GPS constellation
	ConstellationGPS ConstellationID = "GPS"
	// ConstellationGalileo is the id for the Galileo constellation
	ConstellationGalileo ConstellationID = "Galileo"
	// ConstellationGLONASS is the id for the GLONASS constellation
	ConstellationGLONASS ConstellationID = "GLONASS"
	// ConstellationBeiDou is the id for the BeiDou constellation
	ConstellationBeiDou ConstellationID = "BeiDou"
	// ConstellationSBAS is the id for the SBAS constellation
	ConstellationSBAS ConstellationID = "SBAS"
)

// GNSSInit defines the user-configurable initialization parameters for GNSS hardware
type GNSSInit struct {
	// AntennaVoltage controls whether the antenna voltage is enabled or not (CFG-HW-ANT_CFG_VOLTCTRL)
	// +kubebuilder:default=true
	AntennaVoltage bool `json:"antennaVoltage" yaml:"antennaVoltage"`

	// Constellations is the list of constellations to apply
	// +kubebuilder:default={"GPS"}
	// +optional
	// +listType=set
	Constellations []ConstellationID `json:"constellations" yaml:"constellations"`

	// SurveyIn encodes the SURVEYIN parameters to begin the initial GNSS survey at initialization
	SurveyIn GNSSSurveyParameters `json:"survey" yaml:"survey"`

	// ExtraCommands allows user addition of arbitrary ubxtool commands
	// +optional
	ExtraCommands []UBLXCommand `json:"extraCommands,omitempty" yaml:"extraCommands,omitempty"`
}

// GNSSMatcher defines a mechanism to match GNSS devices.
// Exactly one of TTYDevice, SerialDevice, EthernetInterface, EthernetDevice, or USBDevice must be provided.
// +kubebuilder:validation:XValidation:rule="has(self.ttyDevice) ? !(has(self.serialDevice) || has(self.ethernetInterface) || has(self.ethernetDevice) || has(self.usbDevice)) : has(self.serialDevice) ? !(has(self.ethernetInterface) || has(self.ethernetDevice) || has(self.usbDevice)) : has(self.ethernetInterface) ? !(has(self.ethernetDevice) || has(self.usbDevice)) : has(self.ethernetDevice) != has(self.usbDevice)", message="Exactly one of ttyDevice, serialDevice, ethernetInterface, ethernetDevice, or usbDevice must be provided."
type GNSSMatcher struct {
	// TTYDevice defines the GNSS device by its /dev/xxxx character device path
	TTYDevice string `json:"ttyDevice,omitempty" yaml:"ttyDevice,omitempty"`

	// SerialDevice defines a platform serial device by stable hardware identity.
	SerialDevice *SerialDevice `json:"serialDevice,omitempty" yaml:"serialDevice,omitempty"`

	// EthernetInterface defines the GNSS device as the one attached to the
	// physical Ethernet interface with this name.
	// Deprecated: Use EthernetDevice instead, which supports matching by name or stable hardware identity.
	EthernetInterface string `json:"ethernetInterface,omitempty" yaml:"ethernetInterface,omitempty"`

	// EthernetDevice defines the Ethernet device to which the GNSS device is
	// attached. All specified Ethernet device selectors must match.
	EthernetDevice *EthernetDevice `json:"ethernetDevice,omitempty" yaml:"ethernetDevice,omitempty"`

	// USBDevice defines the GNSS device by its USB vendor and product IDs.
	USBDevice *USBDevice `json:"usbDevice,omitempty" yaml:"usbDevice,omitempty"`
}

// SerialDevice identifies a serial device using stable platform hardware
// attributes instead of the dynamically assigned tty name.
// +kubebuilder:validation:XValidation:rule="has(self.acpi)", message="An ACPI serial device selector must be provided."
type SerialDevice struct {
	// ACPI identifies an ACPI-enumerated serial controller.
	ACPI *ACPIDevice `json:"acpi,omitempty" yaml:"acpi,omitempty"`
}

// ACPIDevice identifies an ACPI device. HID is the ACPI hardware ID, and UID
// optionally matches the Linux ACPI device instance suffix in sysfs (for example,
// the "00" in INTC10EE:00). It is not the value of the ACPI _UID attribute.
// +kubebuilder:validation:XValidation:rule="has(self.hid)", message="An ACPI hardware ID must be provided."
type ACPIDevice struct {
	// HID is the ACPI hardware ID, such as INTC10EE for the HPE EL140 GNSS UART.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+$`
	HID string `json:"hid" yaml:"hid"`

	// UID is the optional Linux ACPI device instance suffix, such as 00.
	// +optional
	UID string `json:"uid,omitempty" yaml:"uid,omitempty"`
}

// EthernetDevice identifies an Ethernet device. Name is any Linux network
// interface name (for example, eno8703, enp2s0, or ens2f0); PCIAddress is the PCI
// address (for example, "0000:86:00.0"); PermanentMACAddress is the permanent
// hardware MAC address; Slot is the firmware-reported PCI slot number; and VendorID
// and DeviceID are the PCI vendor and device/product IDs. At least one field must
// be specified. When multiple fields are supplied, they are combined as AND
// criteria.
// +kubebuilder:validation:XValidation:rule="has(self.name) || has(self.pciAddress) || has(self.permanentMACAddress) || has(self.slot) || has(self.vendorID) || has(self.deviceID)", message="At least one Ethernet device selection criterion must be provided."
type EthernetDevice struct {
	// Name is any Linux Ethernet interface name, such as eno8703, enp2s0, or ens2f0.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name,omitempty" yaml:"name,omitempty"`

	// PCIAddress is the PCI bus address of the Ethernet device, such as "0000:86:00.0".
	// +kubebuilder:validation:Pattern=`^([0-9a-fA-F]{4}:)?[0-9a-fA-F]{2}:[0-9a-fA-F]{2}\.[0-7]$`
	PCIAddress string `json:"pciAddress,omitempty" yaml:"pciAddress,omitempty"`

	// PermanentMACAddress is the Ethernet device's permanent hardware MAC address,
	// such as "00:11:22:aa:bb:cc".
	// +kubebuilder:validation:Pattern=`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`
	PermanentMACAddress string `json:"permanentMACAddress,omitempty" yaml:"permanentMACAddress,omitempty"`

	// Slot is the firmware-reported PCI slot number used by systemd for slot-based
	// interface names, such as "2" in "ens2f0". It is not the PCI bus number.
	// Multiple PCI functions in one slot may share this slot number.
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	Slot string `json:"slot,omitempty" yaml:"slot,omitempty"`

	// VendorID is the four-digit hexadecimal PCI vendor ID, such as "8086" for Intel.
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{4}$`
	VendorID string `json:"vendorID,omitempty" yaml:"vendorID,omitempty"`

	// DeviceID is the four-digit hexadecimal PCI device (product) ID, such as "159B" for Intel E810.
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{4}$`
	DeviceID string `json:"deviceID,omitempty" yaml:"deviceID,omitempty"`
}

// USBDevice identifies a USB device by its vendor and product IDs, with an
// optional topology path to distinguish identical devices. IDs are hexadecimal
// strings as reported by sysfs, for example vendor "1546" and product "01a9"
// for the u-blox GNSS receiver used on Dell GNR-D systems.
type USBDevice struct {
	// Vendor is the four-digit hexadecimal USB vendor ID, such as "1546".
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{4}$`
	Vendor string `json:"vendor" yaml:"vendor"`

	// Product is the four-digit hexadecimal USB product ID, such as "01a9".
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{4}$`
	Product string `json:"product" yaml:"product"`

	// Path is the Linux USB topology path (bus-port chain), such as "2-1.4".
	// It identifies the physical connection path, not a device serial number,
	// and can change if the device is moved to another port or topology changes.
	// +kubebuilder:validation:Pattern=`^[0-9]+-[0-9]+(\.[0-9]+)*$`
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
}

// GNSSSurveyParameters outline the GPS SURVEYIN operation
type GNSSSurveyParameters struct {
	// ObservationTime specifies the maximum time in seconds we run the GPS SURVEY operation
	// Setting to 0 disables GPS survey
	// +kubebuilder:validation:Minimum=0
	ObservationTime int `json:"observationTime" yaml:"observationTime"`

	// Accuracy is the accuracy threshold, in meters, that will end the survey
	// +kubebuilder:validation:Minimum=0
	Accuracy int `json:"accuracy" yaml:"accuracy"`
}

// UBLXCommand allows arbitrary addition of ubxtool commands.
type UBLXCommand struct {
	// Args are the actual commandline arguments to pass to ubxtool  Note: Protocol '-P' is autodetected
	Args []string `json:"args"`

	// Record will record the resulting output in the object status when true
	Record bool `json:"reportOutput,omitempty"`
}

// Condition defines a condition that evaluates an array of source states with implicit AND logic between them.
// The first trigger in the array is the primary triggering condition, while all others are supporting conditions
// (that must be true for the desired states to be applied). For example, if two different subsystems have
// two different sources, there is still only one subsystem that will activate holdover if all other sources are lost.
type Condition struct {
	// Name is a human-readable condition name
	Name string `json:"name" yaml:"name"`

	// Triggers is an array of source state conditions that must ALL be true (implicit AND operation).
	// The first trigger in the array is the primary triggering condition, while all others are supporting conditions.
	Triggers []SourceState `json:"triggers" yaml:"triggers"`

	// DesiredStates is a list of pin and connector settings that together define the desired state.
	// The configurations are applied (in the order they are listed) when the condition is triggered.
	DesiredStates []DesiredState `json:"desiredStates" yaml:"desiredStates"`
}

// SourceState represents the state of a source in a condition evaluation.
type SourceState struct {
	// SourceName is the name of the source being evaluated
	SourceName string `json:"sourceName" yaml:"sourceName"`

	// ConditionType is the state condition of the source.
	// Valid values: "default", "locked", "lost"
	ConditionType string `json:"conditionType" yaml:"conditionType"`
}

// DesiredState defines the desired configuration that is applied when a condition is triggered.
// It supports DPLL pin configurations and standardized PTP pin/period configurations.
type DesiredState struct {
	// DPLL defines DPLL pin configurations for the subsystem
	DPLL *DPLLDesiredState `json:"dpll,omitempty" yaml:"dpll,omitempty"`

	// PTPPin defines a standardized PTP pin configuration.
	PTPPin *PTPPinDesiredState `json:"ptpPin,omitempty" yaml:"ptpPin,omitempty"`

	// PTPPeriod defines a standardized PTP periodic output configuration.
	PTPPeriod *PTPPeriodDesiredState `json:"ptpPeriod,omitempty" yaml:"ptpPeriod,omitempty"`
}

// DPLLDesiredState defines the desired DPLL pin configuration for a subsystem.
type DPLLDesiredState struct {
	// Subsystem references the subsystem name from structure[].name.
	// Identifies which subsystem to configure.
	Subsystem string `json:"subsystem,omitempty" yaml:"subsystem,omitempty"`

	// BoardLabel identifies the specific DPLL pin within the subsystem,
	// together with an optional external connector, if defined.
	// If the pin is routed through an external connector, the connector settings (direction, frequency, etc.)
	// are derived from the pin configuration.
	BoardLabel string `json:"boardLabel,omitempty" yaml:"boardLabel,omitempty"`

	// EEC defines the desired state for the Enhanced Ethernet Clock pin
	EEC *PinState `json:"eec,omitempty" yaml:"eec,omitempty"`

	// PPS defines the desired state for the Pulse Per Second pin
	PPS *PinState `json:"pps,omitempty" yaml:"pps,omitempty"`
}

// PTPTimeSpec represents a time specification with seconds and nanoseconds for PTP periodic output.
type PTPTimeSpec struct {
	// Sec is the seconds component of the time specification
	Sec int64 `json:"sec" yaml:"sec"`

	// Nsec is the nanoseconds component of the time specification (0-999999999)
	Nsec int64 `json:"nsec" yaml:"nsec"`
}

// PTPPinFunction represents the function of a PTP pin.
type PTPPinFunction int64

const (
	// PTPPinFunctionDisabled represents a disabled pin (0)
	PTPPinFunctionDisabled PTPPinFunction = 0
	// PTPPinFunctionRX represents a receive (RX) pin (1)
	PTPPinFunctionRX PTPPinFunction = 1
	// PTPPinFunctionTX represents a transmit (TX) pin (2)
	PTPPinFunctionTX PTPPinFunction = 2
	// PTPPinFunctionSync represents a sync pin (3)
	PTPPinFunctionSync PTPPinFunction = 3
)

// String returns the string representation of the pin function
func (f PTPPinFunction) String() string {
	switch f {
	case PTPPinFunctionDisabled:
		return "Disabled"
	case PTPPinFunctionRX:
		return "RX"
	case PTPPinFunctionTX:
		return "TX"
	case PTPPinFunctionSync:
		return "Sync"
	default:
		return fmt.Sprintf("Unknown(%d)", int64(f))
	}
}

// MarshalText implements encoding.TextMarshaler.
// This is used by both JSON and YAML marshaling automatically.
func (f PTPPinFunction) MarshalText() ([]byte, error) {
	return []byte(f.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
// This is used by both JSON and YAML unmarshaling automatically.
func (f *PTPPinFunction) UnmarshalText(text []byte) error {
	s := strings.ToLower(string(text))
	switch s {
	case "disabled":
		*f = PTPPinFunctionDisabled
		return nil
	case "rx":
		*f = PTPPinFunctionRX
		return nil
	case "tx":
		*f = PTPPinFunctionTX
		return nil
	case "sync":
		*f = PTPPinFunctionSync
		return nil
	default:
		return fmt.Errorf("invalid PTPPinFunction value: %s (valid values: Disabled, RX, TX, Sync)", string(text))
	}
}

// PTPPinDesiredState defines a standardized PTP pin configuration.
// Derived from Linux kernel struct ptp_pin_desc (include/uapi/linux/ptp_clock.h):
//   - Name: pin name (corresponds to ptp_pin_desc.name)
//   - Func: pin function (corresponds to ptp_pin_desc.func)
//   - Chan: pin channel (corresponds to ptp_pin_desc.chan)
type PTPPinDesiredState struct {
	// Name is the pin name as appears under /sys/class/net/{interface}/device/ptp/ptp*/pins/
	// (e.g., SMA1, SMA2, SDP0, SDP2, U.FL1, U.FL2)
	Name string `json:"name" yaml:"name"`

	// Func is the pin function. Valid values: "Disabled", "RX", "TX", "Sync"
	Func PTPPinFunction `json:"func" yaml:"func"`

	// Chan is the pin channel number
	Chan int64 `json:"chan" yaml:"chan"`

	// SourceName specifies which source to use for obtaining interface names.
	// If specified, the interface names will be taken from the PTP source's ptpTimeReceivers field.
	// If not specified, all available PTP sources will be considered for interface name resolution.
	SourceName string `json:"sourceName,omitempty" yaml:"sourceName,omitempty"`

	// Description provides optional context about this PTP pin configuration
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// PTPPeriodDesiredState defines a standardized PTP periodic output configuration.
//
// Derived from Linux kernel struct ptp_perout_request (include/uapi/linux/ptp_clock.h):
//   - Index: period index (corresponds to ptp_perout_request.index)
//   - Start: start time (corresponds to ptp_perout_request.start), defaults to {sec: 0, nsec: 0} if omitted
//   - Period: period duration (corresponds to ptp_perout_request.period), defaults to {sec: 0, nsec: 0} if omitted
//
// Note: This API currently supports the basic period configuration. Advanced features like flags
// and duty cycle (on duration) are not yet exposed but may be added in the future.
type PTPPeriodDesiredState struct {
	// Index is the period index
	Index int64 `json:"index" yaml:"index"`

	// Start defines the start time for the periodic output.
	// If omitted, defaults to {sec: 0, nsec: 0} (start immediately).
	Start *PTPTimeSpec `json:"start,omitempty" yaml:"start,omitempty"`

	// Period defines the period duration.
	// If omitted, defaults to {sec: 0, nsec: 0}.
	Period *PTPTimeSpec `json:"period,omitempty" yaml:"period,omitempty"`

	// SourceName specifies which source to use for obtaining interface names.
	// If specified, the interface names will be taken from the PTP source's ptpTimeReceivers field.
	// If not specified, all available PTP sources will be considered for interface name resolution.
	SourceName string `json:"sourceName,omitempty" yaml:"sourceName,omitempty"`

	// Description provides optional context about this PTP period configuration
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// PinState represents the desired state of a pin.
// Input pins are controlled through priority.
// Output pins are controlled through state.
// Connectors, if referenced in pin config, are automatically set to the same state and frequency as the pin.
type PinState struct {
	// Priority is the pin input priority (for input pins only)
	Priority *int64 `json:"priority,omitempty" yaml:"priority,omitempty"`

	// State is the pin desired state. Valid values: "connected", "disconnected", "selectable"
	State string `json:"state,omitempty" yaml:"state,omitempty"`
}

// Subsystem defines an atomic synchronization subsystem of a single DPLL and one or more Ethernet subsystems linked together.
// Each subsystem represents a cohesive unit that can operate independently or in coordination with other subsystems.
type Subsystem struct {
	// Name is a human-readable identifier for this subsystem
	Name string `json:"name" yaml:"name"`

	// HardwareSpecificDefinitions is the hardware-specific identifier that handles default configurations
	HardwareSpecificDefinitions string `json:"hardwareSpecificDefinitions,omitempty" yaml:"hardwareSpecificDefinitions,omitempty"`

	// DPLL contains the DPLL configuration for this subsystem
	// When clockType is specified, this can be omitted and will be derived from ptpProfile and vendor defaults.
	DPLL DPLL `json:"dpll,omitempty" yaml:"dpll,omitempty"`

	// Ethernet defines one or more Ethernet subsystems associated with this synchronization subsystem
	Ethernet []Ethernet `json:"ethernet,omitempty" yaml:"ethernet,omitempty"`
}

// HoldoverParameters defines the combination of the DPLL complex hardware parameters and the holdover specification threshold.
type HoldoverParameters struct {
	// MaxInSpecOffset is the holdover specification threshold in nanoseconds. Default - 100ns
	MaxInSpecOffset uint64 `json:"maxInSpecOffset,omitempty" yaml:"maxInSpecOffset,omitempty"`

	// LocalMaxHoldoverOffset is the maximum holdover offset in nanoseconds. Default - 1500ns
	LocalMaxHoldoverOffset uint64 `json:"localMaxHoldoverOffset,omitempty" yaml:"localMaxHoldoverOffset,omitempty"`

	// LocalHoldoverTimeout is the time the clock will stay in the holdover state before reaching the
	// LocalMaxHoldoverOffset (in seconds). Default - 14400s
	LocalHoldoverTimeout uint64 `json:"localHoldoverTimeout,omitempty" yaml:"localHoldoverTimeout,omitempty"`
}

// DPLL represents generic DPLL configuration within a synchronization subsystem.
// Configuration of this section will result in DPLL device configurations through the Netlink driver.
type DPLL struct {
	// NetworkInterface identifies the network interface of the subsystem.
	// The clock ID will be derived from this interface's MAC address.
	// If omitted, the hardware must support clock ID discovery from the first ethernet port.
	NetworkInterface string `json:"networkInterface,omitempty" yaml:"networkInterface,omitempty"`

	// HoldoverParameters defines the combination of the DPLL complex hardware parameters and the holdover specification threshold.
	HoldoverParameters *HoldoverParameters `json:"holdoverParameters,omitempty" yaml:"holdoverParameters,omitempty"`

	// PhaseInputs are phase reference input pins, keyed by board label
	PhaseInputs map[string]PinConfig `json:"phaseInputs,omitempty" yaml:"phaseInputs,omitempty"`

	// PhaseOutputs are optional phase output pins, keyed by board label
	PhaseOutputs map[string]PinConfig `json:"phaseOutputs,omitempty" yaml:"phaseOutputs,omitempty"`

	// FrequencyInputs are optional frequency reference inputs, keyed by board label
	FrequencyInputs map[string]PinConfig `json:"frequencyInputs,omitempty" yaml:"frequencyInputs,omitempty"`

	// FrequencyOutputs are optional frequency outputs for other devices or measurements, keyed by board label
	FrequencyOutputs map[string]PinConfig `json:"frequencyOutputs,omitempty" yaml:"frequencyOutputs,omitempty"`
}

// Ethernet defines the Ethernet subsystem and unambiguously identifies Ethernet ports belonging to it.
// This may be required to support various port naming schemes.
type Ethernet struct {
	// Ports is a list of Ethernet port names associated with this Ethernet subsystem.
	// The default port, or the port used to address the network adapter configuration through sysfs, is listed first.
	// When clockType is specified, this can be omitted and will be derived from ptpconfig leading interfaces.
	Ports []string `json:"ports,omitempty" yaml:"ports,omitempty"`
}

// PinConfig represents pin configuration for DPLL phase or frequency signals in a dictionary format
// (boardLabel is the key). The frequency and esyncConfigName properties are mutually exclusive.
type PinConfig struct {
	// Connector is an optional identifier on the device (e.g., "SMA1", "U.FL2").
	// Defines the physical connector this pin is statically or dynamically routed to.
	// Used by the hardware plugin software to configure connector logic, if present.
	Connector string `json:"connector,omitempty" yaml:"connector,omitempty"`

	// PhaseAdjustment is optional phase adjustment in picoseconds
	PhaseAdjustment *int64 `json:"phaseAdjustment,omitempty" yaml:"phaseAdjustment,omitempty"`

	// Frequency is the frequency value in Hz (for frequency pins) or phase reference frequency
	// (for phase pins, defaults to 1 PPS). Mutually exclusive with esyncConfigName.
	Frequency *int64 `json:"frequency,omitempty" yaml:"frequency,omitempty"`

	// ESyncConfigName is an optional eSync configuration name (defined in CommonDefinitions).
	// Mutually exclusive with frequency.
	ESyncConfigName string `json:"eSyncConfigName,omitempty" yaml:"eSyncConfigName,omitempty"`

	// Description is an optional description for this pin configuration
	Description string `json:"description,omitempty" yaml:"description,omitempty"`

	// ReferenceSync applies to frequency pins that can be paired to a phase pin by board label
	// The value should match a phase pin label (from phaseInputs) within the same subsystem
	ReferenceSync string `json:"referenceSync,omitempty" yaml:"referenceSync,omitempty"`
}

// Custom validation functions

// ValidateAlphanumDash validates alphanumeric characters with dashes and underscores
func ValidateAlphanumDash(value string) error {
	pattern := regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	if !pattern.MatchString(value) {
		return fmt.Errorf("value must contain only alphanumeric characters, dashes, and underscores: %s", value)
	}
	return nil
}

// Validate ensures frequency and esyncConfigName are mutually exclusive
func (pc *PinConfig) Validate() error {
	if pc.Frequency != nil && pc.ESyncConfigName != "" {
		return fmt.Errorf("frequency and esyncConfigName are mutually exclusive")
	}

	if pc.Connector != "" {
		if err := ValidateAlphanumDash(pc.Connector); err != nil {
			return fmt.Errorf("invalid connector format: %w", err)
		}
	}

	return nil
}

// Validate ensures proper sub-config sections are specified based on sourceType
func (sc *SourceConfig) Validate() error {
	if sc.Subsystem == "" {
		return fmt.Errorf("subsystem must be specified")
	}

	switch sc.SourceType {
	case SourceTypePTP:
		if len(sc.PTPTimeReceivers) == 0 {
			return fmt.Errorf("ptpTimeReceivers must be specified when sourceType is ptpTimeReceiver")
		}

		for _, receiver := range sc.PTPTimeReceivers {
			if err := ValidateAlphanumDash(receiver); err != nil {
				return fmt.Errorf("invalid PTP time receiver format: %w", err)
			}
		}
	case SourceTypeGNSS:
		if sc.GNSSConfig == nil {
			return fmt.Errorf("gnssConfig must be specified when sourceType is gnss")
		}
	default:
	}

	return nil
}

// Validate performs comprehensive validation of the entire configuration
func (cc *ClockChain) Validate() error {
	// Validate that structure has at least one subsystem
	if len(cc.Structure) == 0 {
		return fmt.Errorf("structure must contain at least one subsystem")
	}

	// Collect subsystem names, source names, and definition names for cross-reference validation
	subsystemNames := make(map[string]bool)
	sourceNames := make(map[string]bool)
	esyncNames := make(map[string]bool)
	refsyncNames := make(map[string]bool)

	// Collect subsystem names
	for _, subsystem := range cc.Structure {
		if subsystem.Name == "" {
			return fmt.Errorf("subsystem name must not be empty")
		}
		if subsystemNames[subsystem.Name] {
			return fmt.Errorf("duplicate subsystem name: %s", subsystem.Name)
		}
		subsystemNames[subsystem.Name] = true
	}

	// Collect eSync definition names
	if cc.CommonDefinitions != nil {
		for _, esync := range cc.CommonDefinitions.ESyncDefinitions {
			if esync.Name == "" {
				return fmt.Errorf("eSync definition name must not be empty")
			}
			if esyncNames[esync.Name] {
				return fmt.Errorf("duplicate eSync definition name: %s", esync.Name)
			}
			esyncNames[esync.Name] = true
		}
		for _, refsync := range cc.CommonDefinitions.RefSyncDefinitions {
			if refsync.Name == "" {
				return fmt.Errorf("refSync definition name must not be empty")
			}
			if refsyncNames[refsync.Name] {
				return fmt.Errorf("duplicate refSync definition name: %s", refsync.Name)
			}
			refsyncNames[refsync.Name] = true
		}
	}

	// Validate subsystems
	for _, subsystem := range cc.Structure {
		// Validate pin configs
		allPinConfigs := make(map[string]PinConfig)
		phaseLabels := make(map[string]struct{})
		freqInputLabels := make(map[string]struct{})
		freqOutputLabels := make(map[string]struct{})

		for label, config := range subsystem.DPLL.PhaseInputs {
			allPinConfigs[label] = config
			phaseLabels[label] = struct{}{}
		}
		for label, config := range subsystem.DPLL.PhaseOutputs {
			allPinConfigs[label] = config
			phaseLabels[label] = struct{}{}
		}
		for label, config := range subsystem.DPLL.FrequencyInputs {
			allPinConfigs[label] = config
			freqInputLabels[label] = struct{}{}
		}
		for label, config := range subsystem.DPLL.FrequencyOutputs {
			allPinConfigs[label] = config
			freqOutputLabels[label] = struct{}{}
		}

		for label, config := range allPinConfigs {
			if err := config.Validate(); err != nil {
				return fmt.Errorf("invalid pin config %s in subsystem %s: %w", label, subsystem.Name, err)
			}

			// Check if referenced eSync config exists
			if config.ESyncConfigName != "" && !esyncNames[config.ESyncConfigName] {
				return fmt.Errorf("referenced eSync config %s not found in subsystem %s, pin %s",
					config.ESyncConfigName, subsystem.Name, label)
			}

			// Validate referenceSync semantics: only allowed on frequency INPUT pins and must reference an existing phase pin
			if config.ReferenceSync != "" {
				if _, isFreqInput := freqInputLabels[label]; !isFreqInput {
					if _, isFreqOutput := freqOutputLabels[label]; isFreqOutput {
						return fmt.Errorf("referenceSync is not supported on frequency output pin %s in subsystem %s", label, subsystem.Name)
					}
					return fmt.Errorf("referenceSync specified on non-frequency-input pin %s in subsystem %s", label, subsystem.Name)
				}
				if _, exists := phaseLabels[config.ReferenceSync]; !exists {
					return fmt.Errorf("referenceSync '%s' not found among phase pins in subsystem %s (referenced by %s)",
						config.ReferenceSync, subsystem.Name, label)
				}
			}
		}
	}

	// Validate behavior section if present
	if cc.Behavior != nil {
		// Collect source names and validate sources
		for _, source := range cc.Behavior.Sources {
			if err := source.Validate(); err != nil {
				return fmt.Errorf("invalid source %s: %w", source.Name, err)
			}

			if sourceNames[source.Name] {
				return fmt.Errorf("duplicate source name: %s", source.Name)
			}
			sourceNames[source.Name] = true

			// Validate that the subsystem reference is valid
			if !subsystemNames[source.Subsystem] {
				return fmt.Errorf("source %s references non-existent subsystem: %s", source.Name, source.Subsystem)
			}
		}

		// Validate conditions
		for _, condition := range cc.Behavior.Conditions {
			for _, trigger := range condition.Triggers {
				// Check if referenced source exists (unless it's a special default source)
				if trigger.SourceName != "Default on profile (re)load" &&
					!sourceNames[trigger.SourceName] {
					return fmt.Errorf("referenced source %s not found in condition %s",
						trigger.SourceName, condition.Name)
				}
			}

			// Validate desired states
			for _, desiredState := range condition.DesiredStates {
				// Validate DPLL subsystem reference if present
				if desiredState.DPLL != nil && desiredState.DPLL.Subsystem != "" {
					if !subsystemNames[desiredState.DPLL.Subsystem] {
						return fmt.Errorf("desired state in condition %s references non-existent subsystem: %s",
							condition.Name, desiredState.DPLL.Subsystem)
					}
				}
			}
		}
	}

	return nil
}

// String methods for pretty printing

func (cc *ClockChain) String() string {
	var sb strings.Builder
	sb.WriteString("Clock Chain Configuration:\n")
	sb.WriteString(fmt.Sprintf("  Subsystems: %d\n", len(cc.Structure)))

	if cc.CommonDefinitions != nil {
		sb.WriteString(fmt.Sprintf("  eSync Definitions: %d\n", len(cc.CommonDefinitions.ESyncDefinitions)))
	}

	if cc.Behavior != nil {
		sb.WriteString(fmt.Sprintf("  Sources: %d\n", len(cc.Behavior.Sources)))
		sb.WriteString(fmt.Sprintf("  Conditions: %d\n", len(cc.Behavior.Conditions)))
	}

	return sb.String()
}

func (s *Subsystem) String() string {
	key := s.HardwareSpecificDefinitions
	if key == "" {
		key = "default"
	}
	return fmt.Sprintf("Subsystem %s (Plugin: %s, Network Interface: %s, Ethernet Ports: %d)",
		s.Name, key, s.DPLL.NetworkInterface, len(s.Ethernet))
}

// Plugin system types and functions

// PluginInfo contains metadata about a hardware plugin
type PluginInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Vendor      string `json:"vendor"`
}

// PluginPinDefaults defines default pin configurations for a hardware plugin
type PluginPinDefaults struct {
	Priority *int64 `json:"priority,omitempty"`
	State    string `json:"state,omitempty"`
}

// PinOverrides defines specific pin overrides for common pin names
type PinOverrides struct {
	EEC *PluginPinDefaults `json:"eec,omitempty"`
	PPS *PluginPinDefaults `json:"pps,omitempty"`
}

// PluginSpecificDefaults defines specific pin overrides for common pin names
type PluginSpecificDefaults map[string]*PinOverrides

// HardwareOptionsConfig represents a complete hardware-specific options file
// Previously HardwarePluginConfig
type HardwareOptionsConfig struct {
	PluginInfo       PluginInfo             `json:"pluginInfo" yaml:"pluginInfo"`
	SpecificDefaults PluginSpecificDefaults `json:"specificDefaults,omitempty" yaml:"specificDefaults,omitempty"`
	BehaviorNotes    string                 `json:"behaviorNotes,omitempty" yaml:"behaviorNotes,omitempty"`
}

// HardwareConfigSpec defines the desired state of HardwareConfig
type HardwareConfigSpec struct {
	// Profile contains the hardware profile with its configuration
	Profile HardwareProfile `json:"profile" yaml:"profile"`

	// RelatedPtpProfileName specifies the name of the related PTP profile
	RelatedPtpProfileName string `json:"relatedPtpProfileName,omitempty" yaml:"relatedPtpProfileName,omitempty"`
}

// HardwareConfigStatus defines the observed state of HardwareConfig
type HardwareConfigStatus struct {
	// MatchedNodes contains the list of nodes that have been matched to this hardware config
	// based on PTP profile recommendations
	MatchedNodes []MatchedNode `json:"matchedNodes,omitempty" yaml:"matchedNodes,omitempty"`

	// Sources contains results of the source initialization.
	// Deprecated: Use MatchedNode.Sources instead.
	Sources []SourceStatus `json:"sources,omitempty" yaml:"sources,omitempty"`
}

// MatchedNode represents a node that has been matched to this hardware config
type MatchedNode struct {
	// NodeName is the name of the matched node
	NodeName string `json:"nodeName" yaml:"nodeName"`

	// PtpProfile is the PTP profile that was recommended for this node
	PtpProfile string `json:"ptpProfile" yaml:"ptpProfile"`

	// Sources contains results of the source initialization for this node
	Sources []SourceStatus `json:"sources,omitempty" yaml:"sources,omitempty"`
}

// SourceStatus represents the initialization results of a given behavior source
type SourceStatus struct {
	// Name is the name of the source
	Name string `json:"name" yaml:"name"`

	// Gnss is the result of GNSS source initialization
	Gnss *GNSSStatus `json:"gnss,omitempty" yaml:"gnss,omitempty"`
}

// GNSSStatus represents the initialzation status of a GNSS source
type GNSSStatus struct {
	// TTYDevice is the name of the detected TTY device for this GNSS source
	TTYDevice string `json:"ttyDevice" yaml:"ttyDevice"`

	// MatchResult is an optional message from the GNSS device match logic
	MatchResult string `json:"matchResult,omitempty" yaml:"matchResult,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// HardwareConfig is the Schema for the hardwareconfigs API
type HardwareConfig struct {
	metav1.TypeMeta   `json:",inline" yaml:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`

	Spec   HardwareConfigSpec   `json:"spec,omitempty" yaml:"spec,omitempty"`
	Status HardwareConfigStatus `json:"status,omitempty" yaml:"status,omitempty"`
}

//+kubebuilder:object:root=true

// HardwareConfigList contains a list of HardwareConfig
type HardwareConfigList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []HardwareConfig `json:"items" yaml:"items"`
}

// HardwareProfile defines a hardware configuration profile
type HardwareProfile struct {
	// Name is the unique identifier for this hardware profile
	Name *string `json:"name" yaml:"name"`
	// ClockType specifies the clock mode: "T-BC", "T-GM", or "APTS"
	// When specified, behavior templates are loaded from vendor defaults based on
	// each subsystem's hardwareSpecificDefinitions and resolved with user-provided overrides.
	// If not specified, the behavior section must be explicitly provided in ClockChain.
	ClockType *string `json:"clockType,omitempty" yaml:"clockType,omitempty"`

	// ClockChain contains the complete clock chain configuration for this profile
	ClockChain *ClockChain `json:"clockChain" yaml:"clockChain"`

	// Description provides optional context about this hardware profile
	Description *string `json:"description,omitempty" yaml:"description,omitempty"`
}

func init() {
	SchemeBuilder.Register(&HardwareConfig{}, &HardwareConfigList{})
}
