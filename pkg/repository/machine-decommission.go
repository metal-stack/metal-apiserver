package repository

import (
	"context"
	"fmt"

	"connectrpc.com/connect"
	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/queries"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (r *machineRepository) Decommission(ctx context.Context, req *apiv2.MachineServiceDeleteRequest) (*apiv2.MachineServiceDeleteResponse, error) {
	if r.scope == nil {
		return nil, errorutil.FailedPrecondition("machines can only be decommissioned with scope")
	}

	m, err := r.get(ctx, req.Uuid)
	if err != nil {
		return nil, err
	}

	ok := r.matchScope(m)
	if !ok {
		return nil, errorutil.NotFound("%T with id %q not found", m, req.Uuid)
	}

	if err := r.validateDecommission(ctx, m); err != nil {
		return nil, errorutil.WrapConnectErr(connect.CodeInvalidArgument, err)
	}

	info, err := r.enqueueDecommissionResources(ctx, m.Allocation.UUID)
	if err != nil {
		return nil, err
	}

	r.s.log.Info("machine decommission enqueued, polling for completion", "info", info)

	if _, err = r.s.Task().WatchForTaskCompletion(ctx, nil, info.Queue, info.ID); err != nil {
		return nil, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
	}

	converted, err := r.convertToProto(ctx, m)
	if err != nil {
		return nil, protoConversionError(err)
	}

	converted.Meta.DeletionTaskId = &info.ID

	return &apiv2.MachineServiceDeleteResponse{
		Machine: converted,
	}, nil
}

func (r *machineRepository) enqueueDecommissionResources(ctx context.Context, allocationUUID string) (*asynq.TaskInfo, error) {
	var (
		machineIpAllocationUUIDs []string
		headscaleNodeID          *uint64
	)

	m, err := r.find(ctx, &apiv2.MachineQuery{
		Allocation: &apiv2.MachineAllocationQuery{
			Uuid: &allocationUUID,
		},
	})
	if err != nil {
		return nil, err
	}

	for _, nw := range m.Allocation.MachineNetworks {
		for _, ipAddress := range nw.IPs {
			ip, err := r.s.IP(m.Allocation.Project).Get(ctx, ipAddress)
			if err != nil {
				if errorutil.IsNotFound(err) {
					continue
				}

				return nil, err
			}

			machineIpAllocationUUIDs = append(machineIpAllocationUUIDs, ip.Uuid)
		}
	}

	if m.Allocation.Role == metal.RoleFirewall && r.s.UnscopedVPN().Enabled() && m.Allocation.VPN != nil {
		node, err := r.s.VPN(m.Allocation.Project).getNode(ctx, m.ID, m.Allocation.Project)

		switch {
		case err == nil:
			headscaleNodeID = &node.Id
		case errorutil.IsNotFound(err):
			// noop
		default:
			return nil, errorutil.Internal("unable to retrieve vpn node: %w", err)
		}
	}

	if err := r.SendEvent(ctx, m.ID, &apiv2.MachineProvisioningEvent{
		Event:   apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_MACHINE_RECLAIM,
		Message: "reclaiming machine",
		Time:    timestamppb.Now(),
	}); err != nil {
		return nil, errorutil.Internal("unable to write provisioning event: %w", err)
	}

	info, err := r.s.task.NewTask(&task.MachineDecommissionPayload{
		AllocationUUID:           allocationUUID,
		HeadscaleNodeID:          headscaleNodeID,
		MachineIpAllocationUUIDs: machineIpAllocationUUIDs,
		Partition:                m.PartitionID,
		Project:                  m.Allocation.Project,
		RackID:                   m.RackID,
		UUID:                     m.ID,
	})
	if err != nil {
		return nil, errorutil.NewInternal(err)
	}

	return info, nil
}

func (r *Store) MachineDecommissionHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineDecommissionPayload](t.Payload())
	if err != nil {
		return err
	}

	var g errgroup.Group

	// as the asn and headcale nodes do not have allocation uuids, we need to release them first
	// this way we can ensure no interference with new machine allocations

	g.Go(func() error {
		return r.UnscopedMachine().AdditionalMethods().releaseAsnTask(ctx, payload)
	})

	g.Go(func() error {
		return r.UnscopedMachine().AdditionalMethods().releaseVpnNodeTask(ctx, payload)
	})

	if err := g.Wait(); err != nil {
		return err
	}

	g.Go(func() error {
		return r.UnscopedMachine().AdditionalMethods().releaseAllocationTask(ctx, payload)
	})

	g.Go(func() error {
		return r.UnscopedMachine().AdditionalMethods().releaseMachineIPsTask(ctx, payload)
	})

	if err := g.Wait(); err != nil {
		return err
	}

	r.log.Debug("send bmc command to decommission machine")

	bmcCtx, cancel := context.WithTimeout(ctx, bmcCommandTimeout)
	defer cancel()

	bmcCommandPayload, err := task.NewBMCCommandPayload(payload.UUID, payload.Partition, apiv2.MachineBMCCommand_MACHINE_BMC_COMMAND_MACHINE_DELETED)
	if err != nil {
		return fmt.Errorf("unable to create bmc command payload, %w", asynq.SkipRetry)
	}

	if err := r.runMachineBMCCommand(bmcCtx, bmcCommandPayload); err != nil {
		return fmt.Errorf("metal-bmc did not complete machine delete command: %w", err)
	}

	r.log.Debug("machine delete bmc command issued")

	// TODO: the function signature is a bit unfortunate for the machine deletion because we do not have the full machine in the payload but only id and rack id is needed
	if _, err := r.Switch().AdditionalMethods().SetVrfAtSwitches(ctx, &metal.Machine{
		ID:     payload.UUID,
		RackID: payload.RackID,
	}, ""); err != nil {
		return fmt.Errorf("unable to set machine back into pxe boot vrf: %w", err)
	}

	r.log.Debug("machine decommission triggered switch reconfiguration")

	return nil
}

func (r *machineRepository) releaseVpnNodeTask(ctx context.Context, payload *task.MachineDecommissionPayload) error {
	r.s.log.Debug("machine delete attempting to delete vpn node", "vpn-user-id", payload.Project, "vpn-node-id", payload.UUID)

	if !r.s.VPN(payload.Project).Enabled() {
		return nil
	}

	if payload.HeadscaleNodeID == nil {
		return nil
	}

	// if in the meantime someone else allocated the machine and created a vpn node, we do not want to erase it
	// so check if it's used somewhere else

	resp, err := r.s.UnscopedVPN().ListNodes(ctx, &adminv2.VPNServiceListNodesRequest{
		Project: &payload.Project,
	})
	if err != nil {
		return fmt.Errorf("unable to list vpn nodes: %w", err)
	}

	for _, node := range resp.Nodes {
		if node.Id != *payload.HeadscaleNodeID {
			// somebody else has it, do not release
			return nil
		}
	}

	if _, err := r.s.VPN(payload.Project).DeleteNode(ctx, payload.UUID, payload.Project); err != nil {
		if errorutil.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("unable to delete vpn node: %w", err)
	}

	r.s.log.Debug("machine delete deleted vpn node", "vpn-user-id", payload.Project, "vpn-node-id", payload.UUID)

	return nil
}

func (r *machineRepository) releaseAllocationTask(ctx context.Context, payload *task.MachineDecommissionPayload) error {
	r.s.log.Debug("machine delete attempting to remove allocation", "allocation-uuid", payload.AllocationUUID)

	m, err := r.s.ds.Machine().Find(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		Allocation: &apiv2.MachineAllocationQuery{
			Uuid: &payload.AllocationUUID,
		},
	}))
	if err != nil {
		if errorutil.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("unable to find machine: %w", err)
	}

	m.Allocation = nil
	m.PreAllocated = false
	m.Tags = nil // TODO: distinguish if tags came from an operator?

	if err := r.s.ds.Machine().Update(ctx, m); err != nil {
		return fmt.Errorf("unable to remove machine allocation: %w", err)
	}

	r.s.log.Debug("machine delete removed allocation", "allocation-uuid", payload.AllocationUUID)

	return nil
}

func (r *machineRepository) releaseMachineIPsTask(ctx context.Context, payload *task.MachineDecommissionPayload) error {
	r.s.log.Debug("machine delete attempting to release ips", "allocation-uuid", payload.AllocationUUID)

	var g errgroup.Group

	for _, uuid := range payload.MachineIpAllocationUUIDs {
		g.Go(func() error {
			ip, err := r.s.ds.IP().Find(ctx, queries.IpFilter(&apiv2.IPQuery{
				Uuid: &uuid,
			}))
			if err != nil {
				if errorutil.IsNotFound(err) {
					return nil
				}

				return fmt.Errorf("unable to find ip %q: %w", uuid, err)
			}

			switch ip.Type {
			case metal.Static:
				if !ip.HasMachineId(payload.UUID) {
					return nil
				}

				ip.RemoveMachineId(payload.UUID)

				if err := r.s.ds.IP().Update(ctx, ip); err != nil {
					return fmt.Errorf("unable to remove machine tag from static ip %q: %w", uuid, err)
				}

				r.s.log.Debug("machine delete untagged machine from static ip", "ip", ip.IPAddress)

				return nil
			case metal.Ephemeral:
				fallthrough

			default:
				if _, err := r.s.IP(ip.ProjectID).AdditionalMethods().delete(ctx, ip); err != nil {
					return fmt.Errorf("unable to free machine ip %q: %w", uuid, err)
				}

				r.s.log.Debug("machine delete released ephemeral ip", "ip", ip.IPAddress)

				return nil
			}
		})
	}

	if err := g.Wait(); err != nil {
		return err
	}

	return nil
}
