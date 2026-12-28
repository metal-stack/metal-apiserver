package repository

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/queries"
	"github.com/metal-stack/metal-apiserver/pkg/repository/api"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"github.com/samber/lo"
	"go4.org/netipx"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type (
	switchRepository struct {
		s *Store
	}
)

func (r *switchRepository) Register(ctx context.Context, req *infrav2.SwitchServiceRegisterRequest) (*apiv2.Switch, error) {
	if req == nil || req.Switch == nil {
		return nil, errorutil.InvalidArgument("empty request")
	}

	// port features are only set by operators through the port call and must not be changed by a registering switch
	for _, nic := range req.Switch.Nics {
		if nic != nil {
			nic.Features = nil
		}
	}

	sw, err := r.get(ctx, req.Switch.Id)
	if err != nil && !errorutil.IsNotFound(err) {
		return nil, err
	}
	if errorutil.IsNotFound(err) {
		if req.Switch.ReplaceMode == apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_UNSPECIFIED {
			req.Switch.ReplaceMode = apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_OPERATIONAL
		}
		return r.s.Switch().Create(ctx, &api.SwitchServiceCreateRequest{Switch: req.Switch})
	}

	new := req.Switch
	old, err := r.convertToProto(ctx, sw)
	if err != nil {
		return nil, err
	}

	if sw.ReplaceMode == metal.SwitchReplaceModeReplace {
		sw, err := r.replace(ctx, old, new)
		if err != nil {
			return nil, err
		}

		converted, err := r.convertToProto(ctx, sw)
		if err != nil {
			return nil, err
		}

		return converted, nil
	}

	updateReq := &adminv2.SwitchServiceUpdateRequest{
		Id: new.Id,
		UpdateMeta: &apiv2.UpdateMeta{
			LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
		},
		Description:    pointer.PointerOrNil(new.Description),
		ManagementIp:   pointer.PointerOrNil(new.ManagementIp),
		ManagementUser: new.ManagementUser,
		ConsoleCommand: new.ConsoleCommand,
		Nics:           new.Nics,
		Os:             new.Os,
	}

	// lazy migration because in the past replace mode was allowed to be unspecified.
	if req.Switch.ReplaceMode == apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_UNSPECIFIED && sw.ReplaceMode == "" {
		updateReq.ReplaceMode = apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_OPERATIONAL.Enum()
	}

	err = r.validateUpdate(ctx, updateReq, sw)
	if err != nil {
		return nil, err
	}

	updated, err := r.updateOnRegister(ctx, sw, updateReq)
	if err != nil {
		return nil, err
	}

	converted, err := r.convertToProto(ctx, updated)
	if err != nil {
		return nil, err
	}

	return converted, nil
}

func (r *switchRepository) Migrate(ctx context.Context, oldSwitch, newSwitch string) (*apiv2.Switch, error) {
	if oldSwitch == "" {
		return nil, errorutil.InvalidArgument("old switch id cannot be empty")
	}

	if newSwitch == "" {
		return nil, errorutil.InvalidArgument("new switch id cannot be empty")
	}

	old, err := r.get(ctx, oldSwitch)
	if err != nil {
		return nil, fmt.Errorf("failed to migrate switch %s to %s: %w", oldSwitch, newSwitch, err)
	}

	new, err := r.get(ctx, newSwitch)
	if err != nil {
		return nil, fmt.Errorf("failed to migrate switch %s to %s: %w", oldSwitch, newSwitch, err)
	}

	if old.Rack != new.Rack {
		return nil, errorutil.FailedPrecondition("cannot migrate from switch %s in rack %s to switch %s in rack %s, switches must be in the same rack", oldSwitch, old.Rack, newSwitch, new.Rack)
	}

	if len(new.MachineConnections) > 0 {
		return nil, errorutil.FailedPrecondition("cannot migrate from switch %s to switch %s because the new switch already has machine connections", oldSwitch, newSwitch)
	}

	sw, err := adoptConfiguration(old, new)
	if err != nil {
		return nil, fmt.Errorf("failed to migrate switch %s to %s: %w", oldSwitch, newSwitch, err)
	}

	err = adoptNicFeatures(old, sw)
	if err != nil {
		return nil, fmt.Errorf("failed to migrate switch %s to %s: %w", oldSwitch, newSwitch, err)
	}

	err = r.migrateMachineConnections(ctx, old, sw)
	if err != nil {
		return nil, fmt.Errorf("failed to migrate switch %s to %s: %w", oldSwitch, newSwitch, err)
	}

	err = r.s.ds.Switch().Update(ctx, sw)
	if err != nil {
		return nil, err
	}

	converted, err := r.convertToProto(ctx, sw)
	if err != nil {
		return nil, err
	}

	return converted, nil
}

// Port sets the desired status and the features of a switch port. An unspecified status and unset features are left unchanged.
func (r *switchRepository) Port(ctx context.Context, req *adminv2.SwitchServicePortRequest) (*apiv2.Switch, error) {
	var (
		setStatus   = req.Status != apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNSPECIFIED
		setFeatures = req.Features != nil

		status   metal.SwitchPortStatus
		features []metal.SwitchPortFeature
		err      error
	)

	if !setStatus && !setFeatures {
		return nil, errorutil.InvalidArgument("port status or port features must be specified")
	}

	if setStatus {
		status, err = metal.ToSwitchPortStatus(req.Status)
		if err != nil {
			return nil, errorutil.InvalidArgument("failed to parse port status %q: %w", req.Status, err)
		}

		if status != metal.SwitchPortStatusUp && status != metal.SwitchPortStatusDown {
			return nil, errorutil.InvalidArgument("port status %q must be one of [%q, %q]", status, metal.SwitchPortStatusUp, metal.SwitchPortStatusDown)
		}
	}

	if setFeatures {
		features, err = metal.ToSwitchPortFeatures(req.Features.Features)
		if err != nil {
			return nil, errorutil.InvalidArgument("failed to parse port features: %w", err)
		}
	}

	sw, err := r.s.ds.Switch().Get(ctx, req.Id)
	if err != nil {
		return nil, err
	}

	idx := slices.IndexFunc(sw.Nics, func(nic metal.Nic) bool {
		return nic.Name == req.NicName
	})
	if idx < 0 {
		return nil, errorutil.InvalidArgument("port %s does not exist on switch %s", req.NicName, req.Id)
	}

	if setStatus {
		sw.Nics[idx].State.Desired = &status
	}
	if setFeatures {
		sw.Nics[idx].Features = features
	}

	err = r.s.ds.Switch().Update(ctx, sw)
	if err != nil {
		return nil, err
	}

	converted, err := r.convertToProto(ctx, sw)
	if err != nil {
		return nil, err
	}

	return converted, nil
}

func (r *switchRepository) GetSwitchesWithConnectedMachines(ctx context.Context, query *apiv2.MachineQuery, switches []*apiv2.Switch, machines []*apiv2.Machine) ([]*apiv2.SwitchWithMachines, error) {
	var (
		switchesWithMachines []*apiv2.SwitchWithMachines
	)

	metalMachines, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(query))
	if err != nil {
		return nil, err
	}

	for _, sw := range switches {
		var (
			id          = sw.Id
			partition   = sw.Partition
			rack        = pointer.SafeDeref(sw.Rack)
			connections []*apiv2.SwitchNicWithMachine
		)

		for _, con := range sw.MachineConnections {
			if con == nil {
				continue
			}

			machine, found := lo.Find(machines, func(m *apiv2.Machine) bool {
				return m.Uuid == con.MachineId
			})
			if !found {
				continue
			}

			metalMachine, found := lo.Find(metalMachines, func(m *metal.Machine) bool {
				return m.ID == con.MachineId
			})
			if !found {
				continue
			}

			fru := &apiv2.MachineFRU{
				ChassisPartNumber:   &metalMachine.IPMI.Fru.ChassisPartNumber,
				ChassisPartSerial:   &metalMachine.IPMI.Fru.ChassisPartSerial,
				BoardMfg:            &metalMachine.IPMI.Fru.BoardMfg,
				BoardMfgSerial:      &metalMachine.IPMI.Fru.BoardMfgSerial,
				BoardPartNumber:     &metalMachine.IPMI.Fru.BoardPartNumber,
				ProductManufacturer: &metalMachine.IPMI.Fru.ProductManufacturer,
				ProductPartNumber:   &metalMachine.IPMI.Fru.ProductPartNumber,
				ProductSerial:       &metalMachine.IPMI.Fru.ProductSerial,
			}

			nicWithMachine := &apiv2.SwitchNicWithMachine{
				Nic:     con.Nic,
				Machine: machine,
				Fru:     fru,
			}
			connections = append(connections, nicWithMachine)
		}

		switchWithMachine := &apiv2.SwitchWithMachines{
			Id:          id,
			Partition:   partition,
			Rack:        rack,
			Connections: connections,
		}
		switchesWithMachines = append(switchesWithMachines, switchWithMachine)
	}

	if query != nil && query.Uuid != nil {
		switchesWithMachines = lo.Filter(switchesWithMachines, func(swm *apiv2.SwitchWithMachines, _ int) bool {
			return len(swm.Connections) > 0
		})
	}

	return switchesWithMachines, nil
}

func (r *switchRepository) SearchSwitchesConnectedToMachine(ctx context.Context, m *metal.Machine) ([]*metal.Switch, error) {
	var switches []*metal.Switch

	rackSwitches, err := r.s.ds.Switch().List(ctx, queries.SwitchFilter(&apiv2.SwitchQuery{Rack: &m.RackID}))
	if err != nil {
		return nil, err
	}

	for _, sw := range rackSwitches {
		if _, has := sw.MachineConnections[m.ID]; has {
			switches = append(switches, sw)
		}
	}

	return switches, nil
}

func (r *switchRepository) SetVrfAtSwitches(ctx context.Context, m *metal.Machine, vrf string) ([]*metal.Switch, error) {
	var switches []*metal.Switch

	connectedSwitches, err := r.SearchSwitchesConnectedToMachine(ctx, m)
	if err != nil {
		return nil, err
	}

	for _, sw := range connectedSwitches {
		sw.SetVrfOfMachine(m, vrf)
		err := r.s.ds.Switch().Update(ctx, sw)
		if err != nil {
			return nil, err
		}
	}

	return switches, nil
}

func (r *switchRepository) ConnectMachineWithSwitches(ctx context.Context, m *apiv2.Machine) error {
	if m.Partition == nil || m.Partition.Id == "" {
		return errorutil.InvalidArgument("partition id of machine %s is empty", m.Uuid)
	}

	if m.Hardware == nil {
		return errorutil.InvalidArgument("no hardware information for machine %s given", m.Uuid)
	}

	reportedNeighs := lo.Uniq(lo.Flatten(
		lo.Map(m.Hardware.Nics, func(nic *apiv2.MachineNic, _ int) []string {
			return lo.Map(nic.Neighbors, func(neigh *apiv2.NeighborNic, _ int) string {
				return neigh.Hostname
			})
		}),
	))

	if len(reportedNeighs) != 1 && len(reportedNeighs) != 2 {
		return errorutil.FailedPrecondition("machine %s is not connected to exactly two switches, found connections to switches %v", m.Uuid, reportedNeighs)
	}

	var switches []*metal.Switch
	for _, neigh := range reportedNeighs {
		sw, err := r.get(ctx, neigh)
		if err != nil {
			return fmt.Errorf("failed to add machine connections to switch %s: %w", neigh, err)
		}
		switches = append(switches, sw)
	}

	if len(switches) == 2 && switches[0].Rack != switches[1].Rack {
		s1, s2 := switches[0], switches[1]
		return errorutil.FailedPrecondition("connected switches of a machine must reside in the same rack, rack of switch %s: %s, rack of switch %s: %s, machine: %s", s1.Name, s1.Rack, s2.Name, s2.Rack, m.Uuid)
	}
	m.Rack = switches[0].Rack
	m.Room = switches[0].Room

	sws, err := r.s.ds.Switch().List(ctx, queries.SwitchFilter(&apiv2.SwitchQuery{
		ConnectedMachineId: &m.Uuid,
	}))
	if err != nil {
		return fmt.Errorf("unable to query switches: %w", err)
	}

	for _, sw := range sws {
		if sw.Rack != m.Rack {
			return errorutil.FailedPrecondition("machine wants to register at rack %q, but machine is already connected to rack %q; if you want to move the machine from one rack to another delete it first via admin api", m.Rack, sw.Rack)
		}
	}

	storedNeighs := lo.Map(sws, func(sw *metal.Switch, _ int) string {
		return sw.Name
	})

	storedIsNotSubsetOfReported := slices.ContainsFunc(storedNeighs, func(neigh string) bool {
		return !slices.Contains(reportedNeighs, neigh)
	})

	if storedIsNotSubsetOfReported {
		slices.Sort(reportedNeighs)
		slices.Sort(storedNeighs)

		return errorutil.FailedPrecondition("machine wants to register at switches %v but is already connected to switches %v; if you want to migrate machine connections from one switch to another call switch migrate first", reportedNeighs, storedNeighs)
	}

	var newMachineNics metal.Nics
	for _, n := range m.Hardware.Nics {
		newNic := metal.Nic{}
		for _, neigh := range n.Neighbors {
			newNic.Neighbors = append(newNic.Neighbors, metal.Nic{
				Name:       neigh.Name,
				Identifier: neigh.Identifier,
				Hostname:   neigh.Hostname,
			})
		}
		newMachineNics = append(newMachineNics, newNic)
	}

	for _, sw := range switches {
		_, err = sw.ConnectMachine(m.Uuid, newMachineNics)
		if err != nil {
			return fmt.Errorf("failed to update machine connections for switch %s: %w", sw.ID, err)
		}
	}

	if len(switches) == 1 {
		err = validateSingleMachineConnection(m.Uuid, switches[0])
	} else {
		err = validateDualMachineConnections(m.Uuid, switches[0], switches[1])
	}
	if err != nil {
		return err
	}

	for _, sw := range switches {
		err = r.s.ds.Switch().Update(ctx, sw)
		if err != nil {
			return fmt.Errorf("failed to update machine connections for switch %s: %w", sw.ID, err)
		}
	}

	return nil
}

// validateSingleMachineConnection checks that all ports the machine is connected to allow being connected to only one switch.
func validateSingleMachineConnection(machineID string, sw *metal.Switch) error {
	cons := sw.MachineConnections[machineID]
	if len(cons) == 0 {
		return errorutil.FailedPrecondition("machine %s is not connected to any known port of switch %s", machineID, sw.ID)
	}

	var missing []string
	for _, con := range cons {
		if !slices.Contains(con.Nic.Features, metal.SwitchPortFeatureSingleMachineConnectionAllowed) {
			missing = append(missing, con.Nic.Name)
		}
	}

	if len(missing) > 0 {
		return errorutil.FailedPrecondition("machine %s is only connected to switch %s, which requires the feature %q on the ports %v", machineID, sw.ID, metal.SwitchPortFeatureSingleMachineConnectionAllowed, missing)
	}

	return nil
}

// validateDualMachineConnections checks that the machine is connected to the same ports on both switches.
func validateDualMachineConnections(machineID string, s1, s2 *metal.Switch) error {
	cons1 := s1.MachineConnections[machineID]
	cons2 := s2.MachineConnections[machineID]

	if len(cons1) != len(cons2) {
		return errorutil.FailedPrecondition("machine connections must be identical on both switches but machine %s has %d connections to switch %s and %d connections to switch %s", machineID, len(cons1), s1.ID, len(cons2), s2.ID)
	}

	byNicName, err := s2.MachineConnections.ByNicName()
	if err != nil {
		return fmt.Errorf("failed to map machine connections of switch %s by nic names", s2.ID)
	}

	// e.g. "swp1s0" -> "Ethernet0"
	switchPortMapping, err := s1.MapPortNames(s2.OS.Vendor)
	if err != nil {
		return fmt.Errorf("could not create port mapping %w", err)
	}

	for _, con := range s1.MachineConnections[machineID] {
		name, ok := switchPortMapping[con.Nic.Name]
		if !ok {
			return fmt.Errorf("could not translate port name %s to equivalent port name of switch os %s", con.Nic.Name, s1.OS.Vendor)
		}
		if _, has := byNicName[name]; !has {
			return errorutil.FailedPrecondition("machine %s is connected to port %s on switch %s but not to the corresponding port %s of switch %s", machineID, con.Nic.Name, s1.ID, name, s2.ID)
		}
	}

	return nil
}

func (r *switchRepository) RemoveMachineFromSwitches(ctx context.Context, machineID string) error {
	switches, err := r.s.ds.Switch().List(ctx, queries.SwitchFilter(&apiv2.SwitchQuery{
		ConnectedMachineId: &machineID,
	}))
	if err != nil {
		return fmt.Errorf("unable to query switches: %w", err)
	}

	for _, sw := range switches {
		delete(sw.MachineConnections, machineID)

		if err := r.s.ds.Switch().Update(ctx, sw); err != nil {
			return err
		}
	}

	return nil
}

func (r *switchRepository) ForceDelete(ctx context.Context, switchID string) (*apiv2.Switch, error) {
	sw, err := r.get(ctx, switchID)
	if err != nil {
		return nil, err
	}

	_, err = r.delete(ctx, sw)
	if err != nil {
		return nil, err
	}

	converted, err := r.convertToProto(ctx, sw)
	if err != nil {
		return nil, err
	}

	return converted, nil
}

func (r *switchRepository) GetSwitchStatus(ctx context.Context, switchID string) (*api.SwitchStatus, error) {
	metalStatus, err := r.s.ds.SwitchStatus().Get(ctx, switchID)
	if err != nil && !errorutil.IsNotFound(err) {
		return nil, err
	}

	status := &api.SwitchStatus{
		ID: switchID,
	}

	if errorutil.IsNotFound(err) {
		return status, nil
	}

	if metalStatus.LastSync != nil {
		status.LastSync = &apiv2.SwitchSync{
			Time:     timestamppb.New(metalStatus.LastSync.Time),
			Duration: durationpb.New(metalStatus.LastSync.Duration),
			Error:    metalStatus.LastSync.Error,
		}
	}

	if metalStatus.LastSyncError != nil {
		status.LastSyncError = &apiv2.SwitchSync{
			Time:     timestamppb.New(metalStatus.LastSyncError.Time),
			Duration: durationpb.New(metalStatus.LastSyncError.Duration),
			Error:    metalStatus.LastSyncError.Error,
		}
	}

	return status, nil
}

func (r *switchRepository) SetSwitchStatus(ctx context.Context, status *api.SwitchStatus) error {
	metalStatus := &metal.SwitchStatus{
		ID:            status.ID,
		LastSync:      toMetalSwitchSync(status.LastSync),
		LastSyncError: toMetalSwitchSync(status.LastSyncError),
	}

	return r.s.ds.SwitchStatus().Upsert(ctx, metalStatus)
}

func GetNewNicState(current *apiv2.NicState, status apiv2.SwitchPortStatus) (*apiv2.NicState, bool) {
	if current == nil {
		return &apiv2.NicState{
			Actual: status,
		}, true
	}

	state := &apiv2.NicState{
		Desired: current.Desired,
		Actual:  status,
	}

	if state.Desired != nil && status == *state.Desired {
		state.Desired = nil
	}

	changed := cmp.Diff(current, state, protocmp.Transform()) != ""
	return state, changed
}

func (r *switchRepository) get(ctx context.Context, id string) (*metal.Switch, error) {
	sw, err := r.s.ds.Switch().Get(ctx, id)
	if err != nil {
		return nil, err
	}

	return sw, nil
}

func toSwitchBGPPortState(state *apiv2.SwitchBGPPortState) (*metal.SwitchBGPPortState, error) {
	if state == nil {
		return nil, nil
	}

	bgpState, err := metal.ToBGPState(state.BgpState)
	if err != nil {
		return nil, err
	}

	bgpPortState := &metal.SwitchBGPPortState{
		Neighbor:              pointer.SafeDeref(state.Neighbor),
		PeerGroup:             state.PeerGroup,
		VrfName:               state.VrfName,
		BgpState:              bgpState,
		BgpTimerUpEstablished: uint64(state.BgpTimerUpEstablished.Seconds),
		SentPrefixCounter:     state.SentPrefixCounter,
		AcceptedPrefixCounter: state.AcceptedPrefixCounter,
	}

	return bgpPortState, nil
}

func toSwitchPortState(state *apiv2.NicState) (*metal.NicState, error) {
	if state == nil {
		return nil, nil
	}

	var (
		actual  metal.SwitchPortStatus
		desired *metal.SwitchPortStatus
		err     error
	)

	if state.Desired != nil {
		portStatus, err := metal.ToSwitchPortStatus(*state.Desired)
		if err != nil {
			return nil, err
		}
		desired = &portStatus
	}
	actual, err = metal.ToSwitchPortStatus(state.Actual)
	if err != nil {
		return nil, err
	}

	return &metal.NicState{
		Desired: desired,
		Actual:  actual,
	}, nil
}

func (r *switchRepository) create(ctx context.Context, req *api.SwitchServiceCreateRequest) (*metal.Switch, error) {
	if req.Switch == nil {
		return nil, nil
	}
	sw, err := r.convertToInternal(req.Switch)
	if err != nil {
		return nil, err
	}

	resp, err := r.s.ds.Switch().Create(ctx, sw)
	if err != nil {
		return nil, err
	}

	r.s.log.Info("created switch in metal-db", "switch", sw)

	return resp, nil
}

func (r *switchRepository) update(ctx context.Context, sw *metal.Switch, req *adminv2.SwitchServiceUpdateRequest) (*metal.Switch, error) {
	if req == nil {
		return nil, errorutil.Internal("failed to update switch %s, request was empty", sw.ID)
	}

	err := updateAllButNics(sw, req)
	if err != nil {
		return nil, err
	}

	if req.Nics != nil {
		nics, err := toMetalNics(req.Nics, sw.ID)
		if err != nil {
			return nil, err
		}
		sw.Nics = keepNicFeatures(sw.Nics, nics)
	}

	err = r.s.ds.Switch().Update(ctx, sw)
	if err != nil {
		return nil, err
	}

	return sw, nil
}

func (r *switchRepository) delete(ctx context.Context, sw *metal.Switch) (*deleteInfo, error) {
	status, err := r.s.ds.SwitchStatus().Get(ctx, sw.ID)
	if err != nil && !errorutil.IsNotFound(err) {
		return nil, err
	}
	if status != nil {
		err = r.s.ds.SwitchStatus().Delete(ctx, status)
		if err != nil {
			return nil, err
		}
	}
	return nil, r.s.ds.Switch().Delete(ctx, sw)
}

func (r *switchRepository) replace(ctx context.Context, oldSwitch, newSwitch *apiv2.Switch) (*metal.Switch, error) {
	old, err := r.convertToInternal(oldSwitch)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}
	new, err := r.convertToInternal(newSwitch)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}

	var sw *metal.Switch
	twin, err := r.findTwinSwitch(ctx, new)
	switch {
	case err == nil:
		sw, err = adoptFromTwin(old, twin, new)
		if err != nil {
			return nil, fmt.Errorf("failed to adopt configuration from twin for switch %s, err: %w", newSwitch.Id, err)
		}
	case errorutil.IsNotFound(err) && hasOnlySingleMachineConnections(old):
		// there is no twin in single-leaf partitions, but the replaced switch knows all the connections
		sw, err = adoptFromReplaced(old, new)
		if err != nil {
			return nil, fmt.Errorf("failed to adopt configuration from replaced switch %s, err: %w", oldSwitch.Id, err)
		}
	default:
		return nil, fmt.Errorf("failed to determine twin for switch %s: %w", newSwitch.Id, err)
	}

	// in contrast to the remaining configuration, features belong to the ports of the replaced switch and not to its twin
	err = adoptNicFeatures(old, sw)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}
	nicMap, err := sw.TranslateNicMap(old.OS.Vendor)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}
	err = r.adjustMachineConnections(ctx, old.MachineConnections, nicMap)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}

	sw.SetChanged(oldSwitch.Meta.UpdatedAt.AsTime())
	sw.ReplaceMode = metal.SwitchReplaceModeOperational
	err = r.s.ds.Switch().Update(ctx, sw)
	if err != nil {
		return nil, fmt.Errorf("failed to replace switch %s by %s: %w", oldSwitch.Id, newSwitch.Id, err)
	}

	return sw, nil
}

func (r *switchRepository) find(ctx context.Context, query *apiv2.SwitchQuery) (*metal.Switch, error) {
	sw, err := r.s.ds.Switch().Find(ctx, r.switchFilters(queries.SwitchFilter(query))...)
	if err != nil {
		return nil, err
	}
	return sw, nil
}

func (r *switchRepository) list(ctx context.Context, query *apiv2.SwitchQuery) ([]*metal.Switch, error) {
	switches, err := r.s.ds.Switch().List(ctx, r.switchFilters(queries.SwitchFilter(query))...)
	if err != nil {
		return nil, err
	}
	return switches, err
}

func (r *switchRepository) convertToInternal(sw *apiv2.Switch) (*metal.Switch, error) {
	if sw == nil {
		return nil, nil
	}

	nics, err := toMetalNics(sw.Nics, sw.Id)
	if err != nil {
		return nil, err
	}

	replaceMode, err := metal.ToReplaceMode(sw.ReplaceMode)
	if err != nil {
		return nil, err
	}

	if sw.Os == nil {
		return nil, errorutil.InvalidArgument("switch os for switch %s is empty", sw.Id)
	}

	vendor, err := metal.ToSwitchOSVendor(sw.Os.Vendor)
	if err != nil {
		return nil, err
	}

	connections, err := toMachineConnections(sw.MachineConnections, sw.Id)
	if err != nil {
		return nil, err
	}

	return &metal.Switch{
		ID:                 sw.Id,
		Name:               sw.Id,
		Description:        sw.Description,
		Rack:               pointer.SafeDeref(sw.Rack),
		Room:               pointer.SafeDeref(sw.Room),
		Partition:          sw.Partition,
		ReplaceMode:        replaceMode,
		ManagementIP:       sw.ManagementIp,
		ManagementUser:     pointer.SafeDeref(sw.ManagementUser),
		ConsoleCommand:     pointer.SafeDeref(sw.ConsoleCommand),
		MachineConnections: connections,
		OS: &metal.SwitchOS{
			Vendor:           vendor,
			Version:          sw.Os.Version,
			MetalCoreVersion: sw.Os.MetalCoreVersion,
		},
		Nics: nics,
	}, nil
}

type switchLookup struct {
	connectedMachines map[string]*metal.Machine
	statuses          map[string]*metal.SwitchStatus
	networks          metal.NetworkMap
	ips               metal.IPsMap
	firewalls         map[string]*metal.Machine
}

func (r *switchRepository) prefetchSwitchLookup(ctx context.Context, sws []*metal.Switch) (*switchLookup, error) {
	var (
		switchIDs  []string
		machineIDs []string

		projects []string

		connectedMachines map[string]*metal.Machine
		statuses          map[string]*metal.SwitchStatus
		networks          metal.NetworkMap
		ips               metal.IPsMap
		firewalls         map[string]*metal.Machine
	)

	for _, sw := range sws {
		switchIDs = append(switchIDs, sw.ID)

		for _, c := range lo.Flatten(lo.Values(sw.MachineConnections)) {
			machineIDs = append(machineIDs, c.MachineID)
		}
	}

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		connectedMachines, err = getManyByIDs(gctx, r.s.ds.Machine(), machineIDs)
		return err
	})

	g.Go(func() (err error) {
		statuses, err = getManyByIDs(gctx, r.s.ds.SwitchStatus(), switchIDs)
		return err
	})

	g.Go(func() (err error) {
		nws, err := r.s.ds.Network().List(gctx)
		if err != nil {
			return err
		}

		networks = metal.NetworksById(nws)

		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	for _, m := range connectedMachines {
		if m.Allocation != nil {
			projects = append(projects, m.Allocation.Project)
		}
	}

	projects = lo.Uniq(projects)

	if len(projects) == 0 {
		return &switchLookup{
			connectedMachines: connectedMachines,
			statuses:          statuses,
			networks:          networks,
		}, nil
	}

	g, gctx = errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		addresses, err := r.s.ds.IP().List(gctx, queries.IPProjectsFilter(projects))
		if err != nil {
			return err
		}

		ips = metal.IPsByProject(addresses)

		return nil
	})

	g.Go(func() (err error) {
		fws, err := r.s.ds.Machine().List(gctx, queries.ProjectFirewallsFilter(projects))
		if err != nil {
			return err
		}

		firewalls = lo.KeyBy(fws, func(m *metal.Machine) string { return m.GetID() })

		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return &switchLookup{
		connectedMachines: connectedMachines,
		statuses:          statuses,
		networks:          networks,
		ips:               ips,
		firewalls:         firewalls,
	}, nil
}

func (r *switchRepository) convertToProto(ctx context.Context, sw *metal.Switch) (*apiv2.Switch, error) {
	if sw == nil {
		return nil, nil
	}

	res, err := r.convertToProtoList(ctx, []*metal.Switch{sw})
	if err != nil {
		return nil, err
	}

	return res[0], nil
}

func (r *switchRepository) convertToProtoList(ctx context.Context, sws []*metal.Switch) ([]*apiv2.Switch, error) {
	lookup, err := r.prefetchSwitchLookup(ctx, sws)
	if err != nil {
		return nil, err
	}

	res := make([]*apiv2.Switch, 0, len(sws))
	for _, sw := range sws {
		converted, err := r.convertSwitch(sw, lookup)
		if err != nil {
			return nil, err
		}
		res = append(res, converted)
	}

	return res, nil
}

// convertSwitch converts a switch to its api representation, it must not do any backend calls.
func (r *switchRepository) convertSwitch(sw *metal.Switch, l *switchLookup) (*apiv2.Switch, error) {
	nics, err := r.convertToSwitchNics(sw, l)
	if err != nil {
		return nil, err
	}

	connections, err := convertMachineConnections(sw.MachineConnections, nics)
	if err != nil {
		return nil, err
	}

	replaceMode, err := metal.FromReplaceMode(sw.ReplaceMode)
	if err != nil {
		return nil, err
	}

	vendor, err := metal.FromSwitchOSVendor(sw.OS.Vendor)
	if err != nil {
		return nil, err
	}

	var (
		lastSync      *apiv2.SwitchSync
		lastErrorSync *apiv2.SwitchSync
	)

	if status, ok := l.statuses[sw.ID]; ok {
		lastSync = &apiv2.SwitchSync{
			Time:     timestamppb.New(pointer.SafeDeref(status.LastSync).Time),
			Duration: durationpb.New(pointer.SafeDeref(status.LastSync).Duration),
			Error:    pointer.SafeDeref(status.LastSync).Error,
		}
		lastErrorSync = &apiv2.SwitchSync{
			Time:     timestamppb.New(pointer.SafeDeref(status.LastSyncError).Time),
			Duration: durationpb.New(pointer.SafeDeref(status.LastSyncError).Duration),
			Error:    pointer.SafeDeref(status.LastSyncError).Error,
		}
	}

	return &apiv2.Switch{
		Id: sw.ID,
		Meta: &apiv2.Meta{
			CreatedAt:  timestamppb.New(sw.Created),
			UpdatedAt:  timestamppb.New(sw.Changed),
			Generation: sw.Generation,
		},
		Description:        sw.Description,
		Rack:               pointer.PointerOrNil(sw.Rack),
		Room:               pointer.PointerOrNil(sw.Room),
		Partition:          sw.Partition,
		ReplaceMode:        replaceMode,
		ManagementIp:       sw.ManagementIP,
		ManagementUser:     pointer.PointerOrNil(sw.ManagementUser),
		ConsoleCommand:     pointer.PointerOrNil(sw.ConsoleCommand),
		Nics:               nics,
		MachineConnections: connections,
		Os: &apiv2.SwitchOS{
			Vendor:           vendor,
			Version:          sw.OS.Version,
			MetalCoreVersion: sw.OS.MetalCoreVersion,
		},
		LastSync:      lastSync,
		LastSyncError: lastErrorSync,
	}, nil
}

func (r *switchRepository) matchScope(sw *metal.Switch) bool {
	// switches are not project scoped
	return true
}

func (r *switchRepository) switchFilters(filter generic.EntityQuery) []generic.EntityQuery {
	var qs []generic.EntityQuery
	if filter != nil {
		qs = append(qs, filter)
	}
	return qs
}

func (r *switchRepository) findTwinSwitch(ctx context.Context, newSwitch *metal.Switch) (*metal.Switch, error) {
	rackSwitches, err := r.list(ctx, &apiv2.SwitchQuery{Rack: &newSwitch.Rack, Partition: &newSwitch.Partition})
	if err != nil {
		return nil, fmt.Errorf("failed to find twin switch for switch %s in rack %s", newSwitch.ID, newSwitch.Rack)
	}

	if len(rackSwitches) == 0 {
		return nil, errorutil.NotFound("could not find any switch in rack %v", newSwitch.Rack)
	}

	var twin *metal.Switch
	for i := range rackSwitches {
		sw := rackSwitches[i]
		if sw.ReplaceMode == metal.SwitchReplaceModeReplace || sw.ID == newSwitch.ID {
			continue
		}
		if len(sw.MachineConnections) == 0 {
			continue
		}
		if twin == nil {
			twin = sw
		} else {
			return nil, errorutil.FailedPrecondition("found multiple twin switches for %v (%v and %v)", newSwitch.ID, twin.ID, sw.ID)
		}
	}

	if twin == nil {
		return nil, errorutil.NotFound("no twin found for switch %s in partition %v and rack %v", newSwitch.ID, newSwitch.Partition, newSwitch.Rack)
	}

	return twin, nil
}

func (r *switchRepository) updateOnRegister(ctx context.Context, sw *metal.Switch, req *adminv2.SwitchServiceUpdateRequest) (*metal.Switch, error) {
	err := updateAllButNics(sw, req)
	if err != nil {
		return nil, err
	}

	if len(req.Nics) > 0 {
		nics, err := toMetalNics(req.Nics, sw.ID)
		if err != nil {
			return nil, err
		}
		sw.Nics = updateNicNames(sw.Nics, nics)
	}

	err = r.s.ds.Switch().Update(ctx, sw)
	if err != nil {
		return nil, err
	}

	return sw, nil
}

func updateAllButNics(sw *metal.Switch, req *adminv2.SwitchServiceUpdateRequest) error {
	if req.Description != nil {
		sw.Description = *req.Description
	}
	if req.ReplaceMode != nil {
		replaceMode, err := metal.ToReplaceMode(*req.ReplaceMode)
		if err != nil {
			return err
		}
		sw.ReplaceMode = replaceMode
	}
	if req.ManagementIp != nil {
		sw.ManagementIP = *req.ManagementIp
	}
	if req.ManagementUser != nil {
		sw.ManagementUser = *req.ManagementUser
	}
	if req.ConsoleCommand != nil {
		sw.ConsoleCommand = *req.ConsoleCommand
	}
	if req.Os != nil {
		vendor, err := metal.ToSwitchOSVendor(req.Os.Vendor)
		if err != nil {
			return err
		}
		sw.OS = &metal.SwitchOS{
			Vendor:           vendor,
			Version:          req.Os.Version,
			MetalCoreVersion: req.Os.MetalCoreVersion,
		}
	}

	return nil
}

func (r *switchRepository) convertToSwitchNics(sw *metal.Switch, l *switchLookup) ([]*apiv2.SwitchNic, error) {
	var switchNics []*apiv2.SwitchNic

	for _, nic := range sw.Nics {
		var (
			bgpPortState  *apiv2.SwitchBGPPortState
			desiredStatus *apiv2.SwitchPortStatus
		)

		if nic.BGPPortState != nil {
			bgpState, err := metal.FromBGPState(nic.BGPPortState.BgpState)
			if err != nil {
				return nil, err
			}

			bgpPortState = &apiv2.SwitchBGPPortState{
				Neighbor:              pointer.PointerOrNil(nic.BGPPortState.Neighbor),
				PeerGroup:             nic.BGPPortState.PeerGroup,
				VrfName:               nic.BGPPortState.VrfName,
				BgpState:              bgpState,
				BgpTimerUpEstablished: timestamppb.New(time.Unix(int64(nic.BGPPortState.BgpTimerUpEstablished), 0)),
				SentPrefixCounter:     nic.BGPPortState.SentPrefixCounter,
				AcceptedPrefixCounter: nic.BGPPortState.AcceptedPrefixCounter,
			}
		}

		if nic.State == nil {
			return nil, errorutil.InvalidArgument("nic state for port %s cannot be empty", nic.Name)
		}

		if nic.State.Desired != nil {
			portStatus, err := metal.FromSwitchPortStatus(nic.State.Desired)
			if err != nil {
				return nil, errorutil.InvalidArgument("failed to parse desired port status for nic %s: %w", nic.Name, err)
			}
			desiredStatus = &portStatus
		}
		actualStatus, err := metal.FromSwitchPortStatus(&nic.State.Actual)
		if err != nil {
			return nil, errorutil.InvalidArgument("failed to parse actual port status for nic %s: %w", nic.Name, err)
		}

		m, err := getConnectedMachineForNic(nic, sw.MachineConnections, l.connectedMachines)
		if err != nil {
			return nil, err
		}

		filter, err := makeBGPFilter(m, l.firewalls, nic.Vrf, l.networks, l.ips)
		if err != nil {
			return nil, err
		}

		identifier := nic.Identifier
		if identifier == "" {
			identifier = nic.MacAddress
		}

		if identifier == "" {
			return nil, errorutil.FailedPrecondition("both, identifier and mac address, of nic %s are empty which is not allowed", nic.Name)
		}

		features, err := metal.FromSwitchPortFeatures(nic.Features)
		if err != nil {
			return nil, errorutil.InvalidArgument("failed to parse port features for nic %s: %w", nic.Name, err)
		}

		switchNics = append(switchNics, &apiv2.SwitchNic{
			Name:       nic.Name,
			Identifier: identifier,
			Vrf:        pointer.PointerOrNil(nic.Vrf),
			State: &apiv2.NicState{
				Desired: desiredStatus,
				Actual:  actualStatus,
			},
			BgpFilter:    filter,
			BgpPortState: bgpPortState,
			Features:     features,
		})
	}

	slices.SortFunc(switchNics, func(n1, n2 *apiv2.SwitchNic) int {
		return strings.Compare(n1.Name, n2.Name)
	})

	return switchNics, nil
}

func getConnectedMachineForNic(nic metal.Nic, connections metal.ConnectionMap, machines map[string]*metal.Machine) (*metal.Machine, error) {
	flatConnections := lo.Flatten(lo.Values(connections))
	connection, found := lo.Find(flatConnections, func(c metal.Connection) bool {
		return c.Nic.Name == nic.Name
	})

	if !found {
		return nil, nil
	}

	m, ok := machines[connection.MachineID]
	if !ok {
		return nil, errorutil.NotFound("no machine with id %q found", connection.MachineID)
	}

	return m, nil
}

func convertMachineConnections(machineConnections metal.ConnectionMap, nics []*apiv2.SwitchNic) ([]*apiv2.MachineConnection, error) {
	var (
		connections  = []*apiv2.MachineConnection{}
		notFoundNics = []string{}
	)

	for _, cons := range machineConnections {
		for _, con := range cons {
			nic, found := lo.Find(nics, func(n *apiv2.SwitchNic) bool {
				return n.Name == con.Nic.Name
			})

			if !found {
				notFoundNics = append(notFoundNics, con.Nic.Name)
				continue
			}
			connections = append(connections, &apiv2.MachineConnection{
				MachineId: con.MachineID,
				Nic:       nic,
			})
		}
	}

	if len(notFoundNics) > 0 {
		return nil, errorutil.InvalidArgument("nics %v could not be found but are connected to machines", notFoundNics)
	}

	slices.SortStableFunc(connections, func(a, b *apiv2.MachineConnection) int {
		if a == nil || a.Nic == nil {
			return 1
		}
		if b == nil || b.Nic == nil {
			return -1
		}
		return strings.Compare(a.Nic.Name, b.Nic.Name)
	})

	slices.SortStableFunc(connections, func(a, b *apiv2.MachineConnection) int {
		return strings.Compare(a.MachineId, b.MachineId)
	})

	return connections, nil
}

func updateNicNames(old, new metal.Nics) metal.Nics {
	var (
		updated    metal.Nics
		oldByIdent = old.MapByIdentifier()
		oldByName  = old.MapByName()
		newNics    = new.MapByIdentifier()
	)

	for _, newNic := range newNics {
		// Prefer matching by (non-empty) identifier. Nics that are still stored with
		// an empty identifier (persisted before metal-core v0.20.0) fall back to
		// matching by name so that their known counterpart (e.g. with a set vrf) is
		// found instead of being treated as a brand new nic.
		oldNic, ok := oldByIdent[newNic.Identifier]
		if !ok {
			oldNic, ok = oldByName[newNic.Name]
		}
		if !ok {
			// A genuinely new nic: adopt it from the report as is.
			updated = append(updated, *newNic)
			continue
		}

		// Keep the existing nic (preserving vrf, state, bgp port state, ...) and
		// adopt name and identifier from the report. metal-core v0.20.0 always
		// reports the mac as identifier, which also fills a previously empty one.
		updatedNic := *oldNic
		updatedNic.Name = newNic.Name
		updatedNic.Identifier = newNic.Identifier
		updated = append(updated, updatedNic)
	}

	slices.SortStableFunc(updated, func(n1, n2 metal.Nic) int {
		return strings.Compare(n1.Identifier, n2.Identifier)
	})

	return updated
}

// keepNicFeatures returns the new nics with the features of their existing counterparts, features of the new nics are ignored.
func keepNicFeatures(old, new metal.Nics) metal.Nics {
	var (
		oldByIdent = old.MapByIdentifier()
		oldByName  = old.MapByName()
		result     = slices.Clone(new)
	)

	for i := range result {
		oldNic, ok := oldByIdent[result[i].Identifier]
		if !ok {
			oldNic, ok = oldByName[result[i].Name]
		}

		result[i].Features = nil
		if ok {
			result[i].Features = oldNic.Features
		}
	}

	return result
}

func makeBGPFilter(m *metal.Machine, firewalls map[string]*metal.Machine, vrf string, networks metal.NetworkMap, ips metal.IPsMap) (*apiv2.BGPFilter, error) {
	if m == nil || m.Allocation == nil {
		return &apiv2.BGPFilter{}, nil
	}

	if m.Allocation.Role == metal.RoleFirewall {
		if vrf == "default" {
			return makeBGPFilterFirewall(m.Allocation.MachineNetworks)
		}
		return &apiv2.BGPFilter{}, nil
	}

	return makeBGPFilterMachine(m, firewalls, networks, ips)
}

func makeBGPFilterFirewall(machineNetworks []*metal.MachineNetwork) (*apiv2.BGPFilter, error) {
	vnis := []string{}
	cidrs := []string{}

	for _, net := range machineNetworks {
		if net == nil {
			continue
		}
		if net.Underlay {
			for _, ip := range net.IPs {
				ipwithMask, err := ipWithMask(ip)
				if err != nil {
					return nil, err
				}
				cidrs = append(cidrs, ipwithMask)
			}
		} else if net.Vrf != 0 {
			vnis = append(vnis, fmt.Sprintf("%d", net.Vrf))
			// filter for "project" addresses / cidrs is not possible since EVPN Type-5 routes can not be filtered by prefixes
		}
	}

	return &apiv2.BGPFilter{
		Cidrs: cidrs,
		Vnis:  vnis,
	}, nil
}

func makeBGPFilterMachine(m *metal.Machine, firewalls map[string]*metal.Machine, networks metal.NetworkMap, ips metal.IPsMap) (*apiv2.BGPFilter, error) {
	if m.Allocation == nil {
		return &apiv2.BGPFilter{}, nil
	}

	// a machine is allowed to announce
	// - IPs in its node network
	// - IPs in the additional announcable CIDRs of its parent network
	// - IPs from external networks if the IPs belong to the machine's project; except firewalls IPs
	var cidrs []string

	if idx := slices.IndexFunc(m.Allocation.MachineNetworks, func(allocationNetwork *metal.MachineNetwork) bool {
		nw, ok := networks[allocationNetwork.NetworkID]
		if !ok {
			return false
		}

		return metal.IsChildNetwork(nw.NetworkType)
	}); idx >= 0 {
		net, ok := networks[m.Allocation.MachineNetworks[idx].NetworkID]
		if ok {
			cidrs = append(cidrs, net.Prefixes.String()...)
		}

		parent, ok := networks[net.ParentNetworkID]
		if ok {
			cidrs = append(cidrs, parent.AdditionalAnnouncableCIDRs...)
		}
	}

	for _, ip := range ips[m.Allocation.Project] {
		net, ok := networks[ip.NetworkID]
		if !ok {
			continue
		}

		if net.NetworkType != metal.NetworkTypeExternal {
			continue
		}

		if slices.ContainsFunc(ip.GetMachineIds(), func(id string) bool {
			_, ok := firewalls[id]
			return ok
		}) {
			continue
		}

		ipwithMask, err := ipWithMask(ip.IPAddress)
		if err != nil {
			return nil, err
		}
		cidrs = append(cidrs, ipwithMask)
	}

	compactedCidrs, err := compactCidrs(cidrs)
	if err != nil {
		return nil, err
	}

	return &apiv2.BGPFilter{
		Cidrs: compactedCidrs,
		Vnis:  []string{},
	}, nil
}

func ipWithMask(ip string) (string, error) {
	parsed, err := netip.ParseAddr(ip)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%d", ip, parsed.BitLen()), nil
}

// compactCidrs finds the smallest sorted set of prefixes which covers all cidrs passed.
func compactCidrs(cidrs []string) ([]string, error) {
	var ipsetBuilder netipx.IPSetBuilder
	for _, cidr := range cidrs {
		parsed, err := netip.ParsePrefix(cidr)
		if err != nil {
			return nil, err
		}
		ipsetBuilder.AddPrefix(parsed)
	}
	set, err := ipsetBuilder.IPSet()
	if err != nil {
		return nil, fmt.Errorf("unable to create ipset:%w", err)
	}
	var compactedCidrs []string
	for _, pfx := range set.Prefixes() {
		compactedCidrs = append(compactedCidrs, pfx.String())
	}
	return compactedCidrs, nil
}

func isFirewallIP(ip string, machines []*metal.Machine) bool {
	for _, m := range machines {
		if m.Allocation == nil || m.Allocation.Role != metal.RoleFirewall {
			continue
		}

		for _, nw := range m.Allocation.MachineNetworks {
			if nw == nil {
				continue
			}

			if slices.Contains(nw.IPs, ip) {
				return true
			}
		}
	}

	return false
}

func toMetalNics(switchNics []*apiv2.SwitchNic, hostname string) (metal.Nics, error) {
	var nics metal.Nics

	for _, switchNic := range switchNics {
		if switchNic == nil {
			continue
		}

		nic, err := toMetalNic(switchNic, hostname)
		if err != nil {
			return nil, err
		}

		nics = append(nics, *nic)
	}

	return nics, nil
}

func toMetalNic(switchNic *apiv2.SwitchNic, hostname string) (*metal.Nic, error) {
	bgpPortState, err := toSwitchBGPPortState(switchNic.BgpPortState)
	if err != nil {
		return nil, fmt.Errorf("failed to convert bgp port state: %w", err)
	}

	nicState, err := toSwitchPortState(switchNic.State)
	if err != nil {
		return nil, fmt.Errorf("failed to convert port state: %w", err)
	}

	features, err := metal.ToSwitchPortFeatures(switchNic.Features)
	if err != nil {
		return nil, fmt.Errorf("failed to convert port features: %w", err)
	}

	return &metal.Nic{
		Name:         switchNic.Name,
		Hostname:     hostname,
		Identifier:   switchNic.Identifier,
		Vrf:          pointer.SafeDeref(switchNic.Vrf),
		State:        nicState,
		BGPPortState: bgpPortState,
		Features:     features,
	}, nil
}

func toMachineConnections(connections []*apiv2.MachineConnection, hostname string) (metal.ConnectionMap, error) {
	var (
		machineConnections = make(metal.ConnectionMap)
		connectedNics      []string
		duplicateNics      []string
	)

	for _, con := range connections {
		nic, err := toMetalNic(con.Nic, hostname)
		if err != nil {
			return nil, err
		}

		metalCons := machineConnections[con.MachineId]
		metalCons = append(metalCons, metal.Connection{
			Nic:       *nic,
			MachineID: con.MachineId,
		})

		machineConnections[con.MachineId] = metalCons

		if slices.Contains(connectedNics, nic.Identifier) {
			duplicateNics = append(duplicateNics, nic.Identifier)
		}
		connectedNics = append(connectedNics, nic.Identifier)
	}

	if len(duplicateNics) > 0 {
		return nil, errorutil.InvalidArgument("found multiple connections for nics %v", duplicateNics)
	}

	return machineConnections, nil
}

func toMetalSwitchSync(sync *apiv2.SwitchSync) *metal.SwitchSync {
	if sync == nil {
		return nil
	}

	var (
		t        time.Time
		duration time.Duration
	)

	if sync.Time != nil {
		t = sync.Time.AsTime()
	}
	if sync.Duration != nil {
		duration = sync.Duration.AsDuration()
	}

	return &metal.SwitchSync{
		Time:     t,
		Duration: duration,
		Error:    sync.Error,
	}
}

func validateSameLocation(old, new *metal.Switch) error {
	if new.Partition != old.Partition {
		return errorutil.FailedPrecondition("old and new switch belong to different partitions, old: %v, new: %v", old.Partition, new.Partition)
	}
	if new.Rack != old.Rack {
		return errorutil.FailedPrecondition("old and new switch belong to different racks, old: %v, new: %v", old.Rack, new.Rack)
	}
	return nil
}

func adoptFromReplaced(old, new *metal.Switch) (*metal.Switch, error) {
	if err := validateSameLocation(old, new); err != nil {
		return nil, err
	}
	return adoptConfiguration(old, new)
}

func adoptFromTwin(old, twin, new *metal.Switch) (*metal.Switch, error) {
	if err := validateSameLocation(old, new); err != nil {
		return nil, err
	}
	if twin.ReplaceMode == metal.SwitchReplaceModeReplace {
		return nil, errorutil.FailedPrecondition("twin switch must not be in replace mode")
	}

	source, err := exchangeSingleMachineConnections(old, twin)
	if err != nil {
		return nil, err
	}

	if len(source.MachineConnections) == 0 {
		new.ReplaceMode = metal.SwitchReplaceModeOperational
		return new, nil
	}

	return adoptConfiguration(source, new)
}

// exchangeSingleMachineConnections returns a copy of the twin in which the machines that are only connected to the twin
// are removed and the machines that are only connected to the old switch are added.
//
// The twin does not mirror the old switch at the ports of these machines, such that their vrf is taken from the old switch, too.
func exchangeSingleMachineConnections(old, twin *metal.Switch) (*metal.Switch, error) {
	var (
		onlyAtOld  = singleMachineConnections(old, twin)
		onlyAtTwin = singleMachineConnections(twin, old)
		result     = *twin
	)

	if len(onlyAtOld) == 0 && len(onlyAtTwin) == 0 {
		return &result, nil
	}

	// keys are the port names in the naming convention of the twin
	oldNics, err := old.TranslateNicMap(twin.OS.Vendor)
	if err != nil {
		return nil, err
	}
	twinNames := make(map[string]string, len(oldNics))
	for twinName, nic := range oldNics {
		twinNames[nic.Name] = twinName
	}

	result.Nics = slices.Clone(twin.Nics)
	result.MachineConnections = maps.Clone(twin.MachineConnections)
	if result.MachineConnections == nil {
		result.MachineConnections = metal.ConnectionMap{}
	}

	adoptVrfFromOld := func(port string) {
		var vrf string
		if nic, ok := oldNics[port]; ok {
			vrf = nic.Vrf
		}

		idx := slices.IndexFunc(result.Nics, func(nic metal.Nic) bool { return nic.Name == port })
		if idx < 0 {
			result.Nics = append(result.Nics, metal.Nic{Name: port, Vrf: vrf})
			return
		}
		result.Nics[idx].Vrf = vrf
	}

	for machineID, cons := range onlyAtTwin {
		delete(result.MachineConnections, machineID)
		for _, con := range cons {
			adoptVrfFromOld(con.Nic.Name)
		}
	}

	for machineID, cons := range onlyAtOld {
		cons = slices.Clone(cons)
		for i := range cons {
			cons[i].Nic.Name = twinNames[cons[i].Nic.Name]
			adoptVrfFromOld(cons[i].Nic.Name)
		}
		result.MachineConnections[machineID] = cons
	}

	if _, err := result.MachineConnections.ByNicName(); err != nil {
		return nil, errorutil.FailedPrecondition("machine connections of switch %s and its twin %s contradict each other: %w", old.ID, twin.ID, err)
	}

	return &result, nil
}

// singleMachineConnections returns the connections of the machines which are connected to the given switch but not to the
// other one, and which are allowed to do so by the features of all their ports.
func singleMachineConnections(sw, other *metal.Switch) metal.ConnectionMap {
	var (
		result = metal.ConnectionMap{}
		// the nics inside the machine connections do not necessarily contain the current features
		nics = sw.Nics.MapByName()
	)

	for machineID, cons := range sw.MachineConnections {
		if _, ok := other.MachineConnections[machineID]; ok || len(cons) == 0 {
			continue
		}

		if lo.EveryBy(cons, func(con metal.Connection) bool {
			nic, ok := nics[con.Nic.Name]
			return ok && slices.Contains(nic.Features, metal.SwitchPortFeatureSingleMachineConnectionAllowed)
		}) {
			result[machineID] = cons
		}
	}

	return result
}

// hasOnlySingleMachineConnections returns true if machines are connected to the switch and none of them needs a twin.
func hasOnlySingleMachineConnections(sw *metal.Switch) bool {
	return len(sw.MachineConnections) > 0 && len(singleMachineConnections(sw, &metal.Switch{})) == len(sw.MachineConnections)
}

func adoptConfiguration(existing, new *metal.Switch) (*metal.Switch, error) {
	newNics, err := adoptNics(existing, new)
	if err != nil {
		return nil, fmt.Errorf("could not adopt existing nic configuration, err: %w", err)
	}

	newMachineConnections, err := adoptMachineConnections(existing, new)
	if err != nil {
		return nil, err
	}

	new.MachineConnections = newMachineConnections
	new.Nics = newNics
	new.ReplaceMode = metal.SwitchReplaceModeOperational

	return new, nil
}

func adoptNics(twin, newSwitch *metal.Switch) (metal.Nics, error) {
	var (
		newNics     metal.Nics
		missingNics []string
	)

	newNicMap, err := newSwitch.TranslateNicMap(twin.OS.Vendor)
	if err != nil {
		return nil, err
	}
	twinNicsByName := twin.Nics.MapByName()

	for name := range twinNicsByName {
		if _, ok := newNicMap[name]; !ok {
			missingNics = append(missingNics, name)
		}
	}

	if len(missingNics) > 0 {
		return nil, errorutil.FailedPrecondition("new switch misses the nics %v - check the breakout configuration of the switch ports of switch %s", missingNics, newSwitch.Name)
	}

	for name, nic := range newNicMap {
		if twinNic, ok := twinNicsByName[name]; ok {
			nic.Vrf = twinNic.Vrf
		}
		newNics = append(newNics, *nic)
	}

	sort.SliceStable(newNics, func(i, j int) bool {
		return newNics[i].Name < newNics[j].Name
	})

	return newNics, nil
}

// adoptNicFeatures copies the port features of the old switch to the corresponding ports of the new switch.
func adoptNicFeatures(old, newSwitch *metal.Switch) error {
	oldNics, err := old.TranslateNicMap(newSwitch.OS.Vendor)
	if err != nil {
		return err
	}

	for i := range newSwitch.Nics {
		if nic, ok := oldNics[newSwitch.Nics[i].Name]; ok {
			newSwitch.Nics[i].Features = nic.Features
		}
	}

	return nil
}

func adoptMachineConnections(twin, newSwitch *metal.Switch) (metal.ConnectionMap, error) {
	var (
		newConnectionMap = metal.ConnectionMap{}
		missingNics      []string
	)

	newNicMap, err := newSwitch.TranslateNicMap(twin.OS.Vendor)
	if err != nil {
		return nil, err
	}

	for mid, cons := range twin.MachineConnections {
		var newConnections metal.Connections

		for _, con := range cons {
			if n, ok := newNicMap[con.Nic.Name]; ok {
				newCon := con
				newCon.Nic.Name = n.Name
				newCon.Nic.Identifier = n.Identifier
				newCon.Nic.MacAddress = n.MacAddress
				newConnections = append(newConnections, newCon)
			} else {
				missingNics = append(missingNics, con.Nic.Name)
			}
		}

		newConnectionMap[mid] = newConnections
	}

	if len(missingNics) > 0 {
		return nil, errorutil.Internal("twin switch %s has machine connections with switch ports %v which are missing on the new switch %s", twin.ID, missingNics, newSwitch.ID)
	}

	return newConnectionMap, nil
}

func (r *switchRepository) migrateMachineConnections(ctx context.Context, old, new *metal.Switch) error {
	nicMap, err := new.TranslateNicMap(old.OS.Vendor)
	if err != nil {
		return err
	}

	err = r.adjustMachineConnections(ctx, old.MachineConnections, nicMap)
	if err != nil {
		return err
	}

	old.MachineConnections = nil
	return r.s.ds.Switch().Update(ctx, old)
}

func (r *switchRepository) adjustMachineConnections(ctx context.Context, oldConnections metal.ConnectionMap, nicMap metal.NicMap) error {
	for mid, cons := range oldConnections {
		m, err := r.s.ds.Machine().Get(ctx, mid)
		if err != nil {
			return err
		}

		newNics, err := adjustMachineNics(m.Hardware.Nics, cons, nicMap)
		if err != nil {
			return err
		}

		m.Hardware.Nics = newNics
		err = r.s.ds.Machine().Update(ctx, m)
		if err != nil {
			return err
		}
	}

	return nil
}

func adjustMachineNics(machineNics metal.Nics, connections metal.Connections, nicMap metal.NicMap) (metal.Nics, error) {
	var newNics metal.Nics

	for _, nic := range machineNics {
		var newNeighbors metal.Nics

		for _, neigh := range nic.Neighbors {
			if nicInConnections(neigh.Name, neigh.Hostname, connections) {
				n, ok := nicMap[neigh.Name]
				if !ok {
					return nil, fmt.Errorf("unable to find corresponding new neighbor nic for %s", neigh.Name)
				}
				newNeighbors = append(newNeighbors, *n)
			} else {
				newNeighbors = append(newNeighbors, neigh)
			}
		}

		nic.Neighbors = newNeighbors
		newNics = append(newNics, nic)
	}

	return newNics, nil
}

func nicInConnections(name string, hostname string, connections metal.Connections) bool {
	for _, con := range connections {
		if con.Nic.Name == name && con.Nic.Hostname == hostname {
			return true
		}
	}
	return false
}
