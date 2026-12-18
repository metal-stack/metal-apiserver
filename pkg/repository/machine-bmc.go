package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"
	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/enum"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/db/filters"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type machineBMCCommandOption any

type syncOpt struct {
	sync bool
}

func RunSync(sync bool) machineBMCCommandOption {
	return &syncOpt{
		sync: sync,
	}
}

func (r *machineRepository) UpdateBMCInfo(ctx context.Context, req *infrav2.UpdateBMCInfoRequest) (*infrav2.UpdateBMCInfoResponse, error) {
	if req.Partition == "" {
		return nil, errorutil.InvalidArgument("partition id must not be empty")
	}

	partition, err := r.s.ds.Partition().Get(ctx, req.Partition)
	if err != nil {
		return nil, err
	}

	ms, err := r.s.ds.Machine().List(ctx, filters.MachineQuery(&apiv2.MachineQuery{Partition: &partition.ID})...)
	if err != nil {
		return nil, err
	}

	machinesByID := make(map[string]*metal.Machine)
	for _, m := range ms {
		machinesByID[m.ID] = m
	}

	var (
		resp = &infrav2.UpdateBMCInfoResponse{
			UpdatedMachines: []string{},
			CreatedMachines: []string{},
		}
	)

	// create empty machines for uuids that are not yet known
	for _, report := range req.BmcReports {
		if _, ok := machinesByID[report.Uuid]; ok {
			continue
		}

		m := &metal.Machine{
			ID:          report.Uuid,
			PartitionID: partition.ID,
			IPMI: metal.IPMI{
				Address:     report.Bmc.Address,
				LastUpdated: time.Now(),
				MacAddress:  report.Bmc.Mac,
			},
		}

		ledstate, err := metal.LEDStateFrom(report.LedState.Value)
		if err == nil {
			m.LEDState = metal.ChassisIdentifyLEDState{
				Value: ledstate,
			}
		} else {
			r.s.log.Error("unable to decode ledstate", "id", report.Uuid, "ledstate", report.LedState.Value, "error", err)
		}

		_, err = r.s.ds.Machine().Create(ctx, m)
		if err != nil {
			r.s.log.Error("could not create machine", "id", report.Uuid, "ipmi-ip", report.Bmc.Address, "m", m, "err", err)
			continue
		}

		resp.CreatedMachines = append(resp.CreatedMachines, report.Uuid)
	}

	// update machine bmc data if bmc ip changed
	for _, report := range req.BmcReports {
		machine, ok := machinesByID[report.Uuid]
		if !ok {
			continue
		}

		if slices.Contains(resp.CreatedMachines, report.Uuid) {
			continue
		}

		// machine was created by a PXE boot event and has no partition set.
		if machine.PartitionID == "" {
			machine.PartitionID = partition.ID
		}

		if machine.PartitionID != partition.ID {
			r.s.log.Error("could not update machine because overlapping id found", "id", report.Uuid, "machine", machine, "partition", req.Partition)
			continue
		}

		// FRU
		if report.Fru != nil {
			fru := report.Fru
			machine.IPMI.Fru.ChassisPartSerial = pointer.SafeDerefOrDefault(fru.ChassisPartSerial, machine.IPMI.Fru.ChassisPartSerial)
			machine.IPMI.Fru.ChassisPartNumber = pointer.SafeDerefOrDefault(fru.ChassisPartNumber, machine.IPMI.Fru.ChassisPartNumber)
			machine.IPMI.Fru.BoardMfg = pointer.SafeDerefOrDefault(fru.BoardMfg, machine.IPMI.Fru.BoardMfg)
			machine.IPMI.Fru.BoardMfgSerial = pointer.SafeDerefOrDefault(fru.BoardMfgSerial, machine.IPMI.Fru.BoardMfgSerial)
			machine.IPMI.Fru.BoardPartNumber = pointer.SafeDerefOrDefault(fru.BoardPartNumber, machine.IPMI.Fru.BoardPartNumber)
			machine.IPMI.Fru.ProductManufacturer = pointer.SafeDerefOrDefault(fru.ProductManufacturer, machine.IPMI.Fru.ProductManufacturer)
			machine.IPMI.Fru.ProductSerial = pointer.SafeDerefOrDefault(fru.ProductSerial, machine.IPMI.Fru.ProductSerial)
			machine.IPMI.Fru.ProductPartNumber = pointer.SafeDerefOrDefault(fru.ProductPartNumber, machine.IPMI.Fru.ProductPartNumber)
		}

		if report.Bios != nil {
			if report.Bios.Version != "" {
				machine.BIOS.Version = report.Bios.Version
			}
			if report.Bios.Vendor != "" {
				machine.BIOS.Vendor = report.Bios.Vendor
			}
			if report.Bios.Date != "" {
				machine.BIOS.Date = report.Bios.Date
			}
		}

		if report.Bmc != nil {
			if report.Bmc.Version != "" {
				machine.IPMI.BMCVersion = report.Bmc.Version
			}
			if report.Bmc.Address != "" {
				machine.IPMI.Address = report.Bmc.Address
			}
			if report.Bmc.Interface != "" {
				machine.IPMI.Interface = report.Bmc.Interface
			}
			if report.Bmc.Mac != "" {
				machine.IPMI.MacAddress = report.Bmc.Mac
			}
			if report.Bmc.User != "" {
				machine.IPMI.User = report.Bmc.User
			}
			if report.Bmc.Password != "" {
				machine.IPMI.Password = report.Bmc.Password
			}
			if report.Bmc.PowerState != "" {
				machine.IPMI.PowerState = report.Bmc.PowerState
			}
		}

		if report.PowerMetric != nil {
			machine.IPMI.PowerMetric = &metal.PowerMetric{
				AverageConsumedWatts: report.PowerMetric.AverageConsumedWatts,
				IntervalInMin:        report.PowerMetric.IntervalInMin,
				MaxConsumedWatts:     report.PowerMetric.MaxConsumedWatts,
				MinConsumedWatts:     report.PowerMetric.MinConsumedWatts,
			}
		}

		var powerSupplies metal.PowerSupplies
		for _, ps := range report.PowerSupplies {
			powerSupplies = append(powerSupplies, metal.PowerSupply{
				Status: metal.PowerSupplyStatus{
					Health: ps.Health,
					State:  ps.State,
				},
			})
		}
		machine.IPMI.PowerSupplies = powerSupplies

		if report.LedState != nil {
			ledstate, err := metal.LEDStateFrom(report.LedState.Value)
			if err == nil {
				machine.LEDState = metal.ChassisIdentifyLEDState{
					Value:       ledstate,
					Description: machine.LEDState.Description,
				}
			} else {
				r.s.log.Error("unable to decode ledstate", "id", report.Uuid, "ledstate", report.LedState.Value, "error", err)
			}
		}
		machine.IPMI.LastUpdated = time.Now()

		err = r.s.ds.Machine().Update(ctx, machine)
		if err != nil {
			r.s.log.Error("could not update machine", "id", report.Uuid, "ip", report.Bmc.Address, "machine", machine, "err", err)
			continue
		}

		resp.UpdatedMachines = append(resp.UpdatedMachines, report.Uuid)
	}

	return resp, nil
}

func (r *machineRepository) GetBMC(ctx context.Context, req *adminv2.MachineServiceGetBMCRequest) (*adminv2.MachineServiceGetBMCResponse, error) {
	machine, err := r.s.ds.Machine().Get(ctx, req.Uuid)
	if err != nil {
		return nil, err
	}

	if ok := r.matchScope(machine); !ok {
		return nil, errorutil.NotFound("%T with id %q not found", machine, req.Uuid)
	}

	details := &apiv2.MachineBMCDetails{
		Uuid:      machine.ID,
		Partition: machine.PartitionID,
		Rack:      machine.RackID,
		Room:      machine.RoomID,
		Size:      machine.SizeID,
		BmcReport: r.convertToBMCReport(machine),
	}

	return &adminv2.MachineServiceGetBMCResponse{
		BmcDetails: details,
	}, nil
}

func (r *machineRepository) ListBMC(ctx context.Context, req *adminv2.MachineServiceListBMCRequest) (*adminv2.MachineServiceListBMCResponse, error) {
	machines, err := r.s.ds.Machine().List(ctx, filters.MachineQuery(req.Query)...)
	if err != nil {
		return nil, err
	}

	var bmcDetails []*apiv2.MachineBMCDetails
	for _, machine := range machines {
		details := &apiv2.MachineBMCDetails{
			Uuid:      machine.ID,
			Partition: machine.PartitionID,
			Rack:      machine.RackID,
			Room:      machine.RackID,
			Size:      machine.SizeID,
			BmcReport: r.convertToBMCReport(machine),
		}
		bmcDetails = append(bmcDetails, details)
	}

	slices.SortStableFunc(bmcDetails, func(a, b *apiv2.MachineBMCDetails) int {
		if a.Uuid >= b.Uuid {
			return 1
		}
		if a.Uuid < b.Uuid {
			return -1
		}

		return 0
	})

	return &adminv2.MachineServiceListBMCResponse{
		BmcDetails: bmcDetails,
	}, nil
}

func (r *machineRepository) convertToBMCReport(machine *metal.Machine) *apiv2.MachineBMCReport {
	var (
		bmc           *apiv2.MachineBMC
		bios          *apiv2.MachineBios
		fru           *apiv2.MachineFRU
		powerMetric   *apiv2.MachinePowerMetric
		powerSupplies = []*apiv2.MachinePowerSupply{}
	)

	for _, ps := range machine.IPMI.PowerSupplies {
		powerSupplies = append(powerSupplies, &apiv2.MachinePowerSupply{
			Health: ps.Status.Health,
			State:  ps.Status.State,
		})
	}

	if machine.IPMI.PowerMetric != nil {
		powerMetric = &apiv2.MachinePowerMetric{
			AverageConsumedWatts: machine.IPMI.PowerMetric.AverageConsumedWatts,
			MaxConsumedWatts:     machine.IPMI.PowerMetric.MaxConsumedWatts,
			MinConsumedWatts:     machine.IPMI.PowerMetric.MinConsumedWatts,
			IntervalInMin:        machine.IPMI.PowerMetric.IntervalInMin,
		}
	}

	fru = &apiv2.MachineFRU{
		ChassisPartNumber:   &machine.IPMI.Fru.ChassisPartNumber,
		ChassisPartSerial:   &machine.IPMI.Fru.ChassisPartSerial,
		BoardMfg:            &machine.IPMI.Fru.BoardMfg,
		BoardMfgSerial:      &machine.IPMI.Fru.BoardMfgSerial,
		BoardPartNumber:     &machine.IPMI.Fru.BoardPartNumber,
		ProductManufacturer: &machine.IPMI.Fru.ProductManufacturer,
		ProductPartNumber:   &machine.IPMI.Fru.ProductPartNumber,
		ProductSerial:       &machine.IPMI.Fru.ProductSerial,
	}

	bmc = &apiv2.MachineBMC{
		Address:    machine.IPMI.Address,
		Mac:        machine.IPMI.MacAddress,
		User:       machine.IPMI.User,
		Password:   machine.IPMI.Password,
		Interface:  machine.IPMI.Interface,
		Version:    machine.IPMI.BMCVersion,
		PowerState: machine.IPMI.PowerState,
	}

	bios = &apiv2.MachineBios{
		Version: machine.BIOS.Version,
		Vendor:  machine.BIOS.Vendor,
		Date:    machine.BIOS.Date,
	}

	bmcReport := &apiv2.MachineBMCReport{
		Uuid:          machine.ID,
		Bmc:           bmc,
		Bios:          bios,
		Fru:           fru,
		PowerMetric:   powerMetric,
		PowerSupplies: powerSupplies,
		LedState: &apiv2.MachineChassisIdentifyLEDState{
			Value:       string(machine.LEDState.Value),
			Description: machine.LEDState.Description,
		},
		UpdatedAt: timestamppb.New(machine.IPMI.LastUpdated),
	}
	return bmcReport
}

func (r *machineRepository) MachineBMCCommandTask(ctx context.Context, machineUUID, partition string, command apiv2.MachineBMCCommand, opts ...machineBMCCommandOption) (string, error) {
	var (
		runSync = true
	)

	for _, opt := range opts {
		switch o := opt.(type) {
		case *syncOpt:
			runSync = o.sync
		default:
			return "", fmt.Errorf("unknown bmc command opt: %T", o)
		}
	}

	payload, err := task.NewBMCCommandPayload(machineUUID, partition, command)
	if err != nil {
		return "", errorutil.NewInvalidArgument(err)
	}

	info, err := r.s.task.NewTask(
		payload,
		asynq.Timeout(bmcCommandTimeout),
		asynq.Deadline(time.Now().Add(bmcCommandTimeout)),
		asynq.MaxRetry(0),
	)
	if err != nil {
		return "", err
	}

	r.s.log.Info("machine bmc command enqueued", "info", info)

	if runSync {
		if _, err = r.s.Task().WatchForTaskSuccess(ctx, &task.WatchConfig{
			Timeout:  new(bmcCommandTimeout),
			Interval: new(1 * time.Second),
		}, info.Queue, info.ID); err != nil {
			return info.ID, err
		}
	}

	return info.ID, nil
}

func (r *machineRepository) WaitForBMCCommand(ctx context.Context, req *infrav2.WaitForBMCCommandRequest, stream *connect.ServerStream[infrav2.WaitForBMCCommandResponse]) error {
	// Stream messages to client
	cmdChan := r.s.queue.WaitMachineCommand(ctx, req.Partition)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-cmdChan:
			if !ok {
				return nil
			}

			r.s.log.Debug("waitformachineevent received", "message", msg)

			m, err := r.s.ds.Machine().Get(ctx, msg.UUID)
			if err != nil {
				return errorutil.Internal("unable to get machine for machinecommand %w", err)
			}
			cmd, err := enum.GetEnum[apiv2.MachineBMCCommand](msg.Command)
			if err != nil {
				return errorutil.Internal("unable to decode machinecommand %w", err)
			}
			ipmi := m.IPMI
			resp := &infrav2.WaitForBMCCommandResponse{
				Uuid:       m.ID,
				BmcCommand: cmd,
				CommandId:  msg.CommandID,
				MachineBmc: &apiv2.MachineBMC{
					Address:  ipmi.Address,
					User:     ipmi.User,
					Password: ipmi.Password,
				},
			}

			err = stream.Send(resp)
			if err != nil {
				return errorutil.Internal("unable to send response into stream %w", err)
			}

			r.s.log.Debug("waitformachineevent sent to stream", "response", resp)
		}
	}
}

func (r *machineRepository) BMCCommandDone(ctx context.Context, req *infrav2.BMCCommandDoneRequest) (*infrav2.BMCCommandDoneResponse, error) {
	err := r.s.queue.PushMachineCommandDone(ctx, req.CommandId, task.BMCCommandDonePayload{Error: req.Error})
	if err != nil {
		return nil, err
	}
	return &infrav2.BMCCommandDoneResponse{}, nil
}

func (r *machineRepository) GetConsolePassword(ctx context.Context, machineUUID string) (string, error) {
	m, err := r.s.ds.Machine().Get(ctx, machineUUID)
	if err != nil {
		return "", err
	}
	if m.Allocation == nil {
		return "", errorutil.FailedPrecondition("machine %s is not allocated", machineUUID)
	}

	return m.Allocation.ConsolePassword, nil
}

func (r *Store) MachineBMCCommandHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineBMCCommandPayload](t.Payload())
	if err != nil {
		return err
	}

	r.log.Info("machine bmc command handler", "machine", payload.UUID, "command", payload.Command)

	return r.runMachineBMCCommand(ctx, payload)
}

func (r *Store) runMachineBMCCommand(ctx context.Context, payload *task.MachineBMCCommandPayload) error {
	if err := r.queue.PushMachineCommand(ctx, payload.Partition, payload); err != nil {
		return err
	}

	select {
	case result := <-r.queue.WaitMachineCommandDone(ctx, payload.CommandID):
		r.log.Debug("machine bmc command done received", "machine", payload.UUID, "command", payload.Command, "result", result)
		if result.Error != nil {
			return errors.New(*result.Error)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
