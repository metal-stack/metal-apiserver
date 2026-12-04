package task

import (
	"encoding/json"
	"fmt"
	"uuid"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/enum"
	"github.com/metal-stack/api/go/errorutil"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
)

const (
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

	IPDeletePayload struct {
		AllocationUUID string `json:"allocation_uuid,omitempty"`
		IP             string `json:"ip,omitempty"`
		Project        string `json:"project,omitempty"`
	}

	NetworkDeletePayload struct {
		UUID string `json:"uuid,omitempty"`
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
)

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
