package task

import (
	"encoding/json"
	"fmt"
	"slices"
	"uuid"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/enum"
	"github.com/metal-stack/api/go/errorutil"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/tag"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/tags"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"github.com/samber/lo"
)

const (
	TypeIpCreate                     TaskType = "ip:create"
	TypeIpDelete                     TaskType = "ip:delete"
	TypeNetworkDelete                TaskType = "network:delete"
	TypeMachineDelete                TaskType = "machine:delete"
	TypeMachineDecommission          TaskType = "machine:decommission"
	TypeMachineBMCCommand            TaskType = "machine:bmc-command"
	TypeMachineInstallationSucceeded TaskType = "machine:installation-succeeded"
	TypeMachineRegister              TaskType = "machine:register"
	TypeMachineProvision             TaskType = "machine:provision"
)

type (
	TaskType string

	TaskPayload interface {
		Type() TaskType
	}

	IPCreatePayload struct {
		AllocationUUID  string              `json:"allocation_uuid"`
		SpecificIP      *string             `json:"specific_ip"`
		AddressFamily   metal.AddressFamily `json:"address_family"`
		Namespace       *string             `json:"namespace,omitempty"`
		Name            string              `json:"name"`
		Description     string              `json:"description"`
		NetworkID       string              `json:"network_id"`
		NetworkPrefixes metal.Prefixes      `json:"network_prefixes,omitempty"`
		ProjectID       string              `json:"project_id"`
		IpType          metal.IPType        `json:"ip_type"`
		Tags            []string            `json:"tags,omitempty"`
	}

	IPDeletePayload struct {
		AllocationUUID string `json:"allocation_uuid"`
		IP             string `json:"ip"`
		Project        string `json:"project"`
	}

	NetworkDeletePayload struct {
		UUID string `json:"uuid"`
	}

	MachineDecommissionPayload struct {
		// UUID of the machine which should be deleted (the machine)
		UUID string `json:"uuid"`
		// AllocationUUID of the machine allocation which should be deleted
		AllocationUUID string `json:"allocation_uuid"`
		// MachineIpAllocationUUIDs are the machine ips that belong to machine allocation at the point of deletion
		MachineIpAllocationUUIDs []string `json:"machine_ip_allocation_uuids,omitempty"`
		// Project is the project on which the machine is allocated
		Project string `json:"project"`
		// Partition is the partition in which the machine is located
		Partition string `json:"partition"`
		// RackID is the rack id in which the machine is located
		RackID string `json:"rack_id"`
		// HeadscaleNodeID is the vpn node id that the firewall was connected with
		HeadscaleNodeID *uint64 `json:"headscale_node_id"`
	}

	MachineDeletePayload struct {
		// UUID of the machine which should be deleted (the machine)
		UUID string `json:"uuid"`
	}

	MachineInstallationSucceededPayload struct {
		// UUID of the machine which should be deleted (the machine)
		UUID string `json:"uuid"`
		// AllocationUUID is the uuid of the machine allocation
		AllocationUUID string `json:"allocation_uuid"`
		// ConsolePassword which was generated during allocation
		ConsolePassword string `json:"console_password"`
		// Vrf in which this machine should be enslaved on the switch
		Vrf string `json:"vrf"`
	}

	MachineRegisterPayload struct {
		// UUID of the machine which should be deleted (the machine)
		UUID string `json:"uuid"`
	}

	MachineBMCCommandPayload struct {
		// UUID of the machine where the command should be executed against
		UUID string `json:"uuid,omitempty"`
		// Partition where the machine resides
		Partition string `json:"partition,omitempty"`
		// The actual command
		Command string `json:"command,omitempty"`
		// CommandID identifies this command unique
		CommandID string `json:"command_id"`
	}

	BMCCommandDonePayload struct {
		Error *string `json:"error,omitempty"`
	}

	NotifyMetalHammerPayload struct {
		// UUID of the machine which was allocated and trigger the machine installation by the metal-hammer
		UUID string `json:"uuid,omitempty"`
	}

	MachineProvisionPayload struct {
		AllocationUUID string

		// UUID of the machine which is about to be provisioned
		UUID        *string    `json:"uuid,omitempty"`
		MachineRole metal.Role `json:"role"`

		FirewallRules *metal.FirewallRules `json:"firewall_rules,omitempty"`
		DNSServers    metal.DNSServers     `json:"dns_servers,omitempty"`
		NTPServers    metal.NTPServers     `json:"ntp_servers,omitempty"`

		ImageID string `json:"image_id"`
		Creator string `json:"creator"`

		Partition string `json:"partition_id"`
		Project   string `json:"project_id"`
		Size      string `json:"size_id"`
		FSL       string `json:"fsl_id"`

		Name        string `json:"name"`
		Description string `json:"description"`
		Hostname    string `json:"hostname"`

		SSHPubKeys []string `json:"ssh_pub_keys,omitempty"`
		UserData   string   `json:"userdata"`

		Labels          map[string]string `json:"labels,omitempty"`
		PlacementLabels map[string]string `json:"placement_labels,omitempty"`

		Networks []*MachineProvisionNetwork `json:"networks,omitempty"`
	}

	MachineProvisionNetwork struct {
		ID  string   `json:"id"`
		IPs []string `json:"ips,omitempty"`
	}
)

func (p *IPCreatePayload) Type() TaskType {
	return TypeIpCreate
}

func (p *IPDeletePayload) Type() TaskType {
	return TypeIpDelete
}

func (p *NetworkDeletePayload) Type() TaskType {
	return TypeNetworkDelete
}

func (p *MachineDeletePayload) Type() TaskType {
	return TypeMachineDelete
}

func (p *MachineDecommissionPayload) Type() TaskType {
	return TypeMachineDecommission
}

func (p *MachineBMCCommandPayload) Type() TaskType {
	return TypeMachineBMCCommand
}

func (p *MachineInstallationSucceededPayload) Type() TaskType {
	return TypeMachineInstallationSucceeded
}

func (p *MachineRegisterPayload) Type() TaskType {
	return TypeMachineRegister
}

func (p *MachineProvisionPayload) Type() TaskType {
	return TypeMachineProvision
}

func NewBMCCommandPayload(machineUUID, partition string, command apiv2.MachineBMCCommand) (*MachineBMCCommandPayload, error) {
	cmdString, err := enum.GetStringValue(command)
	if err != nil {
		return nil, errorutil.InvalidArgument("unknown command: %s", command)
	}

	return &MachineBMCCommandPayload{
		UUID:      machineUUID,
		Partition: partition,
		Command:   *cmdString,
		CommandID: machineUUID + ":machine-bmc-command:" + *cmdString + ":" + uuid.NewV7().String(),
	}, nil
}

func NewIPCreatePayload(nw *metal.Network, req *apiv2.IPServiceCreateRequest) (*IPCreatePayload, error) {
	var (
		addressFamily metal.AddressFamily
		iptags        []string
	)

	if req.Labels != nil {
		iptags = tags.ToTags(req.Labels.Labels)
	}

	if req.Machine != nil {
		iptags = append(iptags, tags.NewTag(tag.MachineID, *req.Machine))
	}

	// Ensure no duplicates
	iptags = lo.Uniq(iptags)

	ipType, err := metal.ToIPType(req.Type)
	if err != nil {
		return nil, err
	}

	if req.AddressFamily != nil {
		af, err := metal.ToAddressFamily(*req.AddressFamily)
		if err != nil {
			return nil, err
		}

		addressFamily = af
	} else {
		if !slices.Contains(nw.Prefixes.AddressFamilies(), metal.AddressFamilyIPv4) {
			addressFamily = metal.AddressFamilyIPv6
		} else {
			addressFamily = metal.AddressFamilyIPv4
		}
	}

	return &IPCreatePayload{
		AllocationUUID:  uuid.NewV7().String(),
		SpecificIP:      req.Ip,
		Namespace:       nw.Namespace,
		AddressFamily:   addressFamily,
		Name:            pointer.SafeDeref(req.Name),
		Description:     pointer.SafeDeref(req.Description),
		NetworkID:       nw.ID,
		NetworkPrefixes: nw.Prefixes,
		ProjectID:       req.Project,
		IpType:          ipType,
		Tags:            iptags,
	}, nil
}

// EncodePayload can be used to encode a task payload using json marshal.
func EncodePayload(payload TaskPayload) ([]byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("unable to marshal task payload: %w", err)
	}

	return encoded, nil
}

// DecodePayload can be used to decode a task payload using json unmarshal.
// If an error occurs while decoding, an asynq.SkipRetry error gets wrapped to prevent retry of the task.
func DecodePayload[t TaskPayload](data []byte) (t, error) {
	var payload t

	if err := json.Unmarshal(data, &payload); err != nil {
		return payload, fmt.Errorf("unable to unmarshal task payload, %w: %w", asynq.SkipRetry, err)
	}

	return payload, nil
}
