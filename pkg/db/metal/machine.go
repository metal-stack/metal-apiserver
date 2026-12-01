package metal

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
)

// A Machine is a piece of metal which is under the control of our system. It registers itself
// and can be allocated or freed. If the machine is allocated, the substructure Allocation will
// be filled. Any unallocated (free) machine won't have such values.
type Machine struct {
	Base
	Allocation   *MachineAllocation      `json:"allocation"`
	PartitionID  string                  `json:"partitionid"`
	SizeID       string                  `json:"sizeid"`
	RackID       string                  `json:"rackid"`
	RoomID       string                  `json:"roomid"`
	Waiting      bool                    `json:"waiting"`
	PreAllocated bool                    `json:"preallocated"`
	Hardware     MachineHardware         `json:"hardware"`
	State        MachineState            `json:"state"`
	LEDState     ChassisIdentifyLEDState `json:"ledstate"`
	Tags         []string                `json:"tags"`
	IPMI         IPMI                    `json:"ipmi"`
	BIOS         BIOS                    `json:"bios"`
}

// A MachineAllocation stores the data which are only present for allocated machines.
type MachineAllocation struct {
	Creator     string    `json:"creator"`
	Created     time.Time `json:"created"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Project     string    `json:"project"`
	ImageID     string    `json:"imageid"`
	// FIXME once we implement machine create, store the reference to the fsl instead of the whole copy here
	FilesystemLayoutID string `json:"filesystemlayoutid"`
	// FIXME remove and replace with a reference
	FilesystemLayout *FilesystemLayout `json:"filesystemlayout"`
	MachineNetworks  []*MachineNetwork `json:"networks"`
	Hostname         string            `json:"hostname"`
	SSHPubKeys       []string          `json:"sshPubKeys"`
	UserData         string            `json:"userdata"`
	ConsolePassword  string            `json:"console_password"`
	Succeeded        bool              `json:"succeeded"`
	Role             Role              `json:"role"`
	VPN              *MachineVPN       `json:"vpn"`
	UUID             string            `json:"uuid"`
	FirewallRules    *FirewallRules    `json:"firewall_rules"`
	DNSServers       DNSServers        `json:"dns_servers"`
	NTPServers       NTPServers        `json:"ntp_servers"`
	Labels           map[string]string `json:"labels"`
	PlacementLabels  map[string]string `json:"placement_labels"`
}

// A MachineState describes the state of a machine. If the Value is AvailableState,
// the machine will be available for allocation. In all other cases the allocation
// must explicitly point to this machine.
type MachineState struct {
	Value              MState `json:"value"`
	Description        string `json:"description"`
	Issuer             string `json:"issuer"`
	MetalHammerVersion string `json:"metal_hammer_version"`
}

// A MState is an enum which indicates the state of a machine
type MState string

const (
	// AvailableState describes a machine state where a machine is available for an allocation
	AvailableState MState = ""
	// TaintedState describes a machine state where a machine is not being considered for random allocation
	TaintedState MState = "TAINTED"
	// LockedState describes a machine state where a machine cannot be deleted or allocated anymore
	LockedState MState = "LOCKED"
)

// Role describes the role of a machine.
type Role string

var (
	// RoleMachine is a role that indicates the allocated machine acts as a machine
	RoleMachine Role = "machine"
	// RoleFirewall is a role that indicates the allocated machine acts as a firewall
	RoleFirewall Role = "firewall"
)

type FirewallRules struct {
	Egress  []EgressRule  `json:"egress"`
	Ingress []IngressRule `json:"ingress"`
}

type EgressRule struct {
	Protocol Protocol `json:"protocol"`
	Ports    []int    `json:"ports"`
	To       []string `json:"to"`
	Comment  string   `json:"comment"`
}

type IngressRule struct {
	Protocol Protocol `json:"protocol"`
	Ports    []int    `json:"ports"`
	To       []string `json:"to"`
	From     []string `json:"from"`
	Comment  string   `json:"comment"`
}

type Protocol string

const (
	ProtocolTCP Protocol = "TCP"
	ProtocolUDP Protocol = "UDP"
)

func ProtocolFromString(s string) (Protocol, error) {
	switch strings.ToLower(s) {
	case "tcp":
		return ProtocolTCP, nil
	case "udp":
		return ProtocolUDP, nil
	default:
		return Protocol(""), fmt.Errorf("no such protocol: %s", s)
	}
}

func (r EgressRule) Validate() error {
	switch r.Protocol {
	case ProtocolTCP, ProtocolUDP:
		// ok
	default:
		return fmt.Errorf("egress rule has invalid protocol: %s", r.Protocol)
	}

	if err := validateComment(r.Comment); err != nil {
		return fmt.Errorf("egress rule with error:%w", err)
	}
	if err := validatePorts(r.Ports); err != nil {
		return fmt.Errorf("egress rule with error:%w", err)
	}

	if err := validateCIDRs(r.To); err != nil {
		return fmt.Errorf("egress rule with error:%w", err)
	}

	return nil
}

func (r IngressRule) Validate() error {
	switch r.Protocol {
	case ProtocolTCP, ProtocolUDP:
		// ok
	default:
		return fmt.Errorf("ingress rule has invalid protocol: %s", r.Protocol)
	}
	if err := validateComment(r.Comment); err != nil {
		return fmt.Errorf("ingress rule with error:%w", err)
	}

	if err := validatePorts(r.Ports); err != nil {
		return fmt.Errorf("ingress rule with error:%w", err)
	}
	if err := validateCIDRs(r.To); err != nil {
		return fmt.Errorf("ingress rule with error:%w", err)
	}
	if err := validateCIDRs(r.From); err != nil {
		return fmt.Errorf("ingress rule with error:%w", err)
	}
	if err := validateCIDRs(slices.Concat(r.From, r.To)); err != nil {
		return fmt.Errorf("ingress rule with error:%w", err)
	}

	return nil
}

const (
	allowedCharacters = "abcdefghijklmnopqrstuvwxyz_- "
	maxCommentLength  = 100
)

func validateComment(comment string) error {
	for _, c := range comment {
		if !strings.Contains(allowedCharacters, strings.ToLower(string(c))) {
			return fmt.Errorf("illegal character %q in comment found, only: %q allowed", c, allowedCharacters)
		}
	}
	if len(comment) > maxCommentLength {
		return fmt.Errorf("comments can not exceed %d characters", maxCommentLength)
	}
	return nil
}

func validatePorts(ports []int) error {
	for _, port := range ports {
		if port < 0 || port > 65535 {
			return fmt.Errorf("port %d is out of range", port)
		}
	}

	return nil
}

func validateCIDRs(cidrs []string) error {
	var af AddressFamily
	for _, cidr := range cidrs {
		p, err := netip.ParsePrefix(cidr)
		if err != nil {
			return fmt.Errorf("invalid cidr: %w", err)
		}
		var newaf AddressFamily
		if p.Addr().Is4() {
			newaf = AddressFamilyIPv4
		} else if p.Addr().Is6() {
			newaf = AddressFamilyIPv6
		}
		if af != "" && af != newaf {
			return fmt.Errorf("mixed address family in one rule is not supported:%v", cidrs)
		}
		af = newaf
	}
	return nil
}

// MachineNetwork stores the Network details of the machine
type MachineNetwork struct {
	NetworkID           string   `json:"networkid"`
	Prefixes            []string `json:"prefixes"`
	IPs                 []string `json:"ips"`
	DestinationPrefixes []string `json:"destinationprefixes"`
	Vrf                 uint     `json:"vrf"`
	// FIXME convert to new types
	PrivatePrimary bool   `json:"privateprimary"`
	Private        bool   `json:"private"`
	ASN            uint32 `json:"asn"`
	Nat            bool   `json:"nat"`
	Underlay       bool   `json:"underlay"`
	Shared         bool   `json:"shared"`

	// New network properties, keep the old for backward compatibility
	ProjectID   string      `json:"projectid"`
	NetworkType NetworkType `json:"networktype"`
	NATType     NATType     `json:"nattype"`
}

// MachineHardware stores the data which is collected by our system on the hardware when it registers itself.
type MachineHardware struct {
	Memory    uint64        `json:"memory"`
	Nics      Nics          `json:"network_interfaces"`
	Disks     []BlockDevice `json:"block_devices"`
	MetalCPUs []MetalCPU    `json:"cpus"`
	MetalGPUs []MetalGPU    `json:"gpus"`
}

type MetalCPU struct {
	Vendor  string `json:"vendor"`
	Model   string `json:"model"`
	Cores   uint32 `json:"cores"`
	Threads uint32 `json:"threads"`
}

type MetalGPU struct {
	Vendor string `json:"vendor"`
	Model  string `json:"model"`
}

// MachineLiveliness indicates the liveliness of a machine
type MachineLiveliness string

// The enums for the machine liveliness states.
const (
	MachineLivelinessAlive   MachineLiveliness = "Alive"
	MachineLivelinessDead    MachineLiveliness = "Dead"
	MachineLivelinessUnknown MachineLiveliness = "Unknown"
	MachineDeadAfter         time.Duration     = 5 * time.Minute
	MachineResurrectAfter    time.Duration     = time.Hour
)

// BlockDevice information.
type BlockDevice struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
}

// Fru (Field Replaceable Unit) data
type Fru struct {
	ChassisPartNumber   string `json:"chassis_part_number"`
	ChassisPartSerial   string `json:"chassis_part_serial"`
	BoardMfg            string `json:"board_mfg"`
	BoardMfgSerial      string `json:"board_mfg_serial"`
	BoardPartNumber     string `json:"board_part_number"`
	ProductManufacturer string `json:"product_manufacturer"`
	ProductPartNumber   string `json:"product_part_number"`
	ProductSerial       string `json:"product_serial"`
}

// IPMI connection data
type IPMI struct {
	// Address is host:port of the connection to the ipmi BMC, host can be either a ip address or a hostname
	Address       string        `json:"address"`
	MacAddress    string        `json:"mac"`
	User          string        `json:"user"`
	Password      string        `json:"password"`
	Interface     string        `json:"interface"`
	Fru           Fru           `json:"fru"`
	BMCVersion    string        `json:"bmcversion"`
	PowerState    string        `json:"powerstate"`
	PowerMetric   *PowerMetric  `json:"powermetric"`
	PowerSupplies PowerSupplies `json:"powersupplies"`
	LastUpdated   time.Time     `json:"last_updated"`
}

type PowerMetric struct {
	// AverageConsumedWatts shall represent the
	// average power level that occurred averaged over the last IntervalInMin
	// minutes.
	AverageConsumedWatts float32 `json:"averageconsumedwatts"`
	// IntervalInMin shall represent the time
	// interval (or window), in minutes, in which the PowerMetrics properties
	// are measured over.
	// Should be an integer, but some Dell implementations return as a float.
	IntervalInMin float32 `json:"intervalinmin"`
	// MaxConsumedWatts shall represent the
	// maximum power level in watts that occurred within the last
	// IntervalInMin minutes.
	MaxConsumedWatts float32 `json:"maxconsumedwatts"`
	// MinConsumedWatts shall represent the
	// minimum power level in watts that occurred within the last
	// IntervalInMin minutes.
	MinConsumedWatts float32 `json:"minconsumedwatts"`
}

type PowerSupplies []PowerSupply
type PowerSupply struct {
	// Status shall contain any status or health properties
	// of the resource.
	Status PowerSupplyStatus `json:"status"`
}
type PowerSupplyStatus struct {
	Health string `json:"health"`
	State  string `json:"state"`
}

// BIOS contains machine bios information
type BIOS struct {
	Version string `json:"version"`
	Vendor  string `json:"vendor"`
	Date    string `json:"date"`
}

type MachineVPN struct {
	ControlPlaneAddress string   `json:"address"`
	AuthKey             string   `json:"auth_key"`
	Connected           bool     `json:"connected"`
	IPs                 []string `json:"ips"`
}

// LEDState is the state of the LED of the Machine
type LEDState string

const (
	// LEDStateOn LED is on
	LEDStateOn LEDState = "LED-ON"
	// LEDStateOff LED is off
	LEDStateOff LEDState = "LED-OFF"
)

// LEDStateFrom converts an LEDState string to the corresponding type
func LEDStateFrom(name string) (LEDState, error) {
	switch name {
	case string(LEDStateOff):
		return LEDStateOff, nil
	case string(LEDStateOn):
		return LEDStateOn, nil
	default:
		return "", fmt.Errorf("unknown LEDState:%s", name)
	}
}

// A ChassisIdentifyLEDState describes the state of a chassis identify LED, i.e. LED-ON/LED-OFF.
type ChassisIdentifyLEDState struct {
	Value       LEDState `json:"value"`
	Description string   `json:"description"`
}

func (n *MachineNetwork) ContainsIP(ip string) bool {
	pip, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}

	return slices.ContainsFunc(n.Prefixes, func(p string) bool {
		n, err := netip.ParsePrefix(p)
		if err != nil {
			return false
		}
		return n.Contains(pip)
	})
}

func ToAPIV2MachineStatus(state MState) (apiv2.MachineState, error) {
	switch state {
	case AvailableState:
		return apiv2.MachineState_MACHINE_STATE_AVAILABLE, nil
	case TaintedState:
		return apiv2.MachineState_MACHINE_STATE_TAINTED, nil
	case LockedState:
		return apiv2.MachineState_MACHINE_STATE_LOCKED, nil
	default:
		return apiv2.MachineState_MACHINE_STATE_UNSPECIFIED, fmt.Errorf("given state:%q is not known", state)
	}
}
