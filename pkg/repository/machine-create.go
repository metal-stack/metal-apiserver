package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/tag"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/queries"
	"github.com/metal-stack/metal-apiserver/pkg/tags"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"github.com/samber/lo"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/durationpb"
)

func (r *Store) MachineProvisionHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineProvisionPayload](t.Payload())
	if err != nil {
		return err
	}

	fsl, err := r.FilesystemLayout().AdditionalMethods().get(ctx, payload.FSL)
	if err != nil {
		if errorutil.IsNotFound(err) {
			return fmt.Errorf("fsl %q disappeared during allocation, %w: %w", payload.FSL, asynq.SkipRetry, err)
		}

		return err
	}

	machine, err := r.UnscopedMachine().AdditionalMethods().findMachineCandidateTask(ctx, payload)
	if err != nil {
		return fmt.Errorf("unable to find machine candidate: %w", err)
	}

	// unfortunately, this check cannot be done earlier because only here it turns out if the fsl really matches the machine spec or not
	err = fsl.Matches(machine.Hardware)
	if err != nil {
		return fmt.Errorf("the requested fsl %q does not match for machine candidate %q, %w: %w", fsl.ID, machine.ID, asynq.SkipRetry, err)
	}

	var (
		g errgroup.Group

		asn uint32

		machineVPN      *metal.MachineVPN
		machineNetworks = make([]*metal.MachineNetwork, len(payload.Networks))
	)

	g.Go(func() error {
		if payload.MachineRole != metal.RoleFirewall {
			return nil
		}

		var err error

		machineVPN, err = r.UnscopedMachine().AdditionalMethods().allocateMachineVpnTask(ctx, payload.Project)
		if err != nil {
			return fmt.Errorf("unable to allocate machine vpn: %w", err)
		}

		return nil
	})

	g.Go(func() error {
		m, err := r.UnscopedMachine().AdditionalMethods().get(ctx, machine.ID)
		if err != nil {
			return fmt.Errorf("unable to fetch machine %s: %w", machine.ID, err)
		}

		if m.Allocation != nil && len(m.Allocation.MachineNetworks) > 0 {
			idx := slices.IndexFunc(m.Allocation.MachineNetworks, func(n *metal.MachineNetwork) bool {
				return pointer.SafeDeref(n).ASN > 0
			})
			asn = m.Allocation.MachineNetworks[idx].ASN
			return nil
		}

		// the same unique ASN on all networks of this machine
		res, err := r.UnscopedMachine().AdditionalMethods().acquireASN(ctx)
		if err != nil {
			return fmt.Errorf("unable to acquire asn: %w", err)
		}

		asn = *res

		return nil
	})

	if err := g.Wait(); err != nil {
		releaseErr := r.releaseASN(ctx, machine.ID, asn)
		if releaseErr != nil {
			return fmt.Errorf("failed to release asn: %w; cleanup due to error %w", releaseErr, err)
		}
		return err
	}

	for i, nwSpec := range payload.Networks {
		g.Go(func() error {
			nw, err := r.UnscopedMachine().AdditionalMethods().allocateMachineIPsTask(ctx, machine.ID, payload.Project, payload.Name, nwSpec, asn)
			if err != nil {
				return err
			}

			machineNetworks[i] = nw

			return nil
		})
	}

	if err := g.Wait(); err != nil {
		releaseErr := r.releaseASN(ctx, machine.ID, asn)
		if releaseErr != nil {
			return fmt.Errorf("failed to release asn: %w; cleanup due to error %w", releaseErr, err)
		}
		return err
	}

	if machine.PreAllocated {
		machine.PreAllocated = false

		addMachineTagsAndLabels(machine, asn)

		machine.Allocation = &metal.MachineAllocation{
			UUID:               payload.AllocationUUID,
			Created:            time.Now(),
			Creator:            payload.Creator,
			Name:               payload.Name,
			Description:        payload.Description,
			Hostname:           payload.Hostname,
			Project:            payload.Project,
			ImageID:            payload.ImageID,
			UserData:           payload.UserData,
			SSHPubKeys:         payload.SSHPubKeys,
			MachineNetworks:    machineNetworks,
			Role:               payload.MachineRole,
			VPN:                machineVPN,
			FirewallRules:      payload.FirewallRules,
			DNSServers:         payload.DNSServers,
			NTPServers:         payload.NTPServers,
			PlacementLabels:    payload.PlacementLabels,
			Labels:             payload.Labels,
			FilesystemLayoutID: fsl.ID,
			FilesystemLayout:   fsl,
			ConsolePassword:    "", // the password is set when the installation succeeded, such that the user does not get access to the serial before
			Succeeded:          false,
		}

		err = r.ds.Machine().Update(ctx, machine)
		if err != nil {
			releaseErr := r.releaseASN(ctx, machine.ID, asn)
			if releaseErr != nil {
				return fmt.Errorf("failed to release asn: %w; cleanup due to error %w", releaseErr, err)
			}
			return fmt.Errorf("error when allocating machine %q: %w", machine.ID, err)
		}

		r.log.Debug("machine allocated successfully")
	}

	err = r.queue.PushMetalHammerNotification(ctx, machine.ID, task.NotifyMetalHammerPayload{UUID: machine.Allocation.UUID})
	if err != nil {
		return err
	}

	r.log.Debug("metal-hammer notification pushed after machine allocation")

	if r.testInjectProvisioningError {
		return fmt.Errorf("testing toggle: triggering provisioning error despite everything worked out nicely")
	}

	return nil
}

func (r *machineRepository) findMachineCandidateTask(ctx context.Context, spec *task.MachineProvisionPayload) (*metal.Machine, error) {
	machine, err := r.s.ds.Machine().Find(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		Allocation: &apiv2.MachineAllocationQuery{
			Uuid: &spec.AllocationUUID,
		},
	}))
	if err == nil {
		return machine, nil
	}

	if !errorutil.IsNotFound(err) {
		return nil, err
	}

	if spec.UUID != nil {
		machine, err := r.s.ds.Machine().Find(ctx, queries.MachineFilter(&apiv2.MachineQuery{
			Uuid:    spec.UUID,
			Waiting: new(true),
		}))
		if err != nil {
			return nil, fmt.Errorf("unable to find machine from machine allocation in waiting state: %w", err)
		}

		machine.PreAllocated = true
		machine.Allocation = &metal.MachineAllocation{
			UUID: spec.AllocationUUID,
		}

		err = r.s.ds.Machine().Update(ctx, machine)
		if err != nil {
			return nil, fmt.Errorf("unable to preallocate machine: %w", err)
		}

		return machine, nil
	}

	return r.findWaitingMachine(ctx, spec.AllocationUUID, spec.Partition, spec.Project, spec.Size, spec.PlacementLabels, metal.Role(spec.MachineRole))
}

func (r *machineRepository) allocateMachineVpnTask(ctx context.Context, project string) (*metal.MachineVPN, error) {
	if !r.s.UnscopedVPN().Enabled() {
		return nil, nil
	}

	if _, err := r.s.VPN(project).CreateUser(ctx, project); err != nil {
		if !errorutil.IsConflict(err) {
			return nil, fmt.Errorf("unable to create vpn user for project: %w", err)
		}
	}

	key, err := r.s.VPN(project).CreateAuthKey(ctx, &adminv2.VPNServiceAuthKeyRequest{
		Project:   project,
		Ephemeral: false,
		Expires:   durationpb.New(2 * time.Hour),
	})
	if err != nil {
		return nil, fmt.Errorf("unable to create vpn authkey: %w", err)
	}
	return &metal.MachineVPN{
		AuthKey:             key.AuthKey,
		ControlPlaneAddress: key.Address,
	}, nil
}

func (r *machineRepository) findWaitingMachine(ctx context.Context, allocationUUID, partition, project, size string, placementLabels map[string]string, role metal.Role) (*metal.Machine, error) {
	if err := r.s.ds.Lock(ctx, partition, generic.NewLockOptExpirationTimeout(10*time.Second)); err != nil {
		return nil, fmt.Errorf("too many parallel machine allocations taking place, try again later:%w", err)
	}
	defer r.s.ds.Unlock(ctx, partition)

	candidates, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		Partition:    &partition,
		Size:         &size,
		State:        apiv2.MachineState_MACHINE_STATE_AVAILABLE.Enum(), // Machines which are locked or tainted are not considered
		Waiting:      new(true),
		Preallocated: new(false),
		NotAllocated: new(true),
	}))
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, errors.New("no machine candidate available")
	}

	// TODO check with a waiting and crashing metal-hammer if the machine does not stay in waiting for longer
	// If this is the case we can remove the whole provisioningEvent fetching and evaluating
	ecs, err := r.s.ds.Event().List(ctx, nil)
	if err != nil {
		return nil, err
	}

	var (
		ecMap     = metal.ProvisioningEventsByID(ecs)
		available []*metal.Machine
	)

	for _, m := range candidates {
		ec, ok := ecMap[m.ID]
		if !ok {
			r.s.log.Error("cannot find machine provisioning event container", "machine", m, "error", err)
			// fall through, so the rest of the machines is getting evaluated
			continue
		}

		if ec.Liveliness != metal.MachineLivelinessAlive {
			continue
		}

		available = append(available, m)
	}

	if len(available) == 0 {
		return nil, errorutil.ResourceExhausted("no machine available")
	}

	allocationType := apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_MACHINE.Enum()
	if role == metal.RoleFirewall {
		allocationType = apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_FIREWALL.Enum()
	}

	projectMachines, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		Partition: &partition,
		Size:      &size,
		Allocation: &apiv2.MachineAllocationQuery{
			Project:        &project,
			AllocationType: allocationType,
		},
	}))
	if err != nil {
		return nil, err
	}

	if err := r.s.UnscopedSizeReservation().AdditionalMethods().check(ctx, candidates, partition, project, size); err != nil {
		return nil, err
	}

	var placementTags []string

	if placementLabels != nil {
		placementTags = tags.ToTags(placementLabels)
	}

	desiredMachine, err := selectSpreadMachine(available, projectMachines, placementTags)
	if err != nil {
		return nil, err
	}

	err = r.checkVrfUnconfiguredOnConnectedSwitches(ctx, desiredMachine.ID)
	if err != nil {
		return nil, err
	}

	machine := desiredMachine
	machine.PreAllocated = true
	machine.Allocation = &metal.MachineAllocation{
		UUID: allocationUUID,
	}

	err = r.s.ds.Machine().Update(ctx, machine)
	if err != nil {
		return nil, fmt.Errorf("unable to preallocate machine: %w", err)
	}

	return machine, nil
}

// checkVrfUnconfiguredOnConnectedSwitches returns an error when a machine is
// connected to a tenant VRF on its connected switches.
//
// this problem can for example happen if metal-core is not running on one switch).
// if we do not check it the machine can end up in the wrong tenant VRF.
func (r *machineRepository) checkVrfUnconfiguredOnConnectedSwitches(ctx context.Context, machineID string) error {
	sws, err := r.s.Switch().AdditionalMethods().list(ctx, &apiv2.SwitchQuery{
		ConnectedMachineId: &machineID,
	})
	if err != nil {
		return err
	}

	for _, sw := range sws {
		if err := checkVrfUnconfiguredOnSwitch(sw, machineID); err != nil {
			return err
		}
	}

	return nil
}

func checkVrfUnconfiguredOnSwitch(sw *metal.Switch, machineID string) error {
	conns, ok := sw.MachineConnections[machineID]
	if !ok {
		return fmt.Errorf("machine candidate %q is not connected to switch %q, aborting", machineID, sw.ID)
	}

	if len(conns) == 0 {
		return fmt.Errorf("machine candidate %q has no connections on switch %q, aborting", machineID, sw.ID)
	}

	for _, conn := range conns {
		idx := slices.IndexFunc(sw.Nics, func(nic metal.Nic) bool {
			return nic.Identifier == conn.Nic.Identifier
		})
		if idx < 0 {
			return fmt.Errorf("machine candidate %q has no nic on switch %q, aborting", machineID, sw.ID)
		}

		if sw.Nics[idx].Vrf != "" {
			return fmt.Errorf("machine candidate %q is still connected to another tenant vrf on switch %q, aborting", machineID, sw.ID)
		}
	}

	return nil
}

func (r *machineRepository) allocateMachineIPsTask(ctx context.Context, machineUUID, project, name string, spec *task.MachineProvisionNetwork, asn uint32) (*metal.MachineNetwork, error) {
	var (
		machineIPs []*metal.IP
	)

	nw, err := r.s.UnscopedNetwork().AdditionalMethods().get(ctx, spec.ID)
	if err != nil {
		if !errorutil.IsNotFound(err) {
			return nil, err
		}
		return nil, fmt.Errorf("the specified network %q was freed during machine allocation, %w: %w", spec.ID, asynq.SkipRetry, err)
	}

	if nw.ProjectID != "" && nw.ProjectID != project {
		return nil, fmt.Errorf("the specified network %q was freed during machine allocation, %w: %w", spec.ID, asynq.SkipRetry, err)
	}

	if len(spec.IPs) == 0 {
		ips, err := r.s.UnscopedIP().AdditionalMethods().list(ctx, &apiv2.IPQuery{
			Network: &spec.ID,
			Project: &project,
			Machine: &machineUUID,
			Type:    apiv2.IPType_IP_TYPE_EPHEMERAL.Enum(),
		})
		if err != nil {
			return nil, err
		}

		if len(ips) == 0 {
			for _, af := range nw.Prefixes.AddressFamilies() {
				apiaf, err := metal.FromAddressFamily(af)
				if err != nil {
					return nil, err
				}

				ip, err := r.s.UnscopedIP().AdditionalMethods().create(ctx, &apiv2.IPServiceCreateRequest{
					Network:       spec.ID,
					Project:       project,
					Name:          &name,
					Description:   new("autoassigned"),
					Type:          apiv2.IPType_IP_TYPE_EPHEMERAL.Enum(),
					AddressFamily: apiaf,
					Machine:       &machineUUID,
				})
				if err != nil {
					return nil, err
				}

				machineIPs = append(machineIPs, ip)
			}
		} else {
			// if only one was created, it is what it is
			machineIPs = append(machineIPs, ips...)
		}
	}

	for _, ipAddress := range spec.IPs {
		ip, err := r.s.ds.IP().Get(ctx, ipAddress)
		if err != nil {
			if !errorutil.IsNotFound(err) {
				return nil, err
			}
			return nil, fmt.Errorf("the specified ip %q was freed during machine allocation, %w: %w", ipAddress, asynq.SkipRetry, err)
		}

		if ip.ProjectID != project {
			return nil, fmt.Errorf("the specified ip %q was freed during machine allocation, %w: %w", ipAddress, asynq.SkipRetry, err)
		}

		if ip.HasMachineId(machineUUID) {
			machineIPs = append(machineIPs, ip)
			continue
		}

		ip.AddMachineId(machineUUID)

		err = r.s.ds.IP().Update(ctx, ip)
		if err != nil {
			return nil, err
		}

		machineIPs = append(machineIPs, ip)
	}

	return &metal.MachineNetwork{
		NetworkID: spec.ID,
		Prefixes:  nw.Prefixes.String(),
		IPs: func() (res []string) {
			for _, ip := range machineIPs {
				res = append(res, ip.IPAddress)
			}
			return
		}(),
		DestinationPrefixes: nw.DestinationPrefixes.String(),
		// FIXME: this is set to make the old metal-api able to figure out the vrf,
		// can be removed once metal-api is no longer used for machine creation
		Private:     metal.IsChildNetwork(nw.NetworkType),
		Vrf:         nw.Vrf,
		ASN:         asn,
		ProjectID:   nw.ProjectID,
		NetworkType: nw.NetworkType,
		NATType:     nw.NATType,
		// We do not carry over these old parameters
		// PrivatePrimary: false,
		// Nat:            false,
		// Underlay:       false,
		// Shared:         false,
	}, nil
}

// FIXME review machine and allocation labels

// makeMachineTags constructs the tags of the machine.
// - system tags (immutable information from the metal-api that are useful for the end user, e.g. machine rack and chassis)
func addMachineTagsAndLabels(m *metal.Machine, asn uint32) {
	var (
		labels = make(map[string]string)
		tags   []string
	)

	labels[tag.MachineNetworkPrimaryASN] = strconv.FormatInt(int64(asn), 10)

	if m.RackID != "" {
		labels[tag.MachineRack] = m.RackID
	}

	if m.IPMI.Fru.ChassisPartSerial != "" {
		labels[tag.MachineChassis] = m.IPMI.Fru.ChassisPartSerial
	}

	// TODO add more hardware related info
	// TODO add building for metro setups

	for k, v := range labels {
		tags = append(tags, fmt.Sprintf("%s=%s", k, v))
	}

	tags = lo.Uniq(tags)
	m.Tags = tags
}

func convertDNSServers(requestDNSServers []*apiv2.DNSServer) metal.DNSServers {
	result := make(metal.DNSServers, 0, len(requestDNSServers))

	for _, s := range requestDNSServers {
		result = append(result, metal.DNSServer{IP: s.Ip})
	}

	return result
}

func convertNTPServers(requestNTPServers []*apiv2.NTPServer) []metal.NTPServer {
	result := make([]metal.NTPServer, 0, len(requestNTPServers))

	for _, s := range requestNTPServers {
		result = append(result, metal.NTPServer{Address: s.Address})
	}

	return result
}

func (r *Store) releaseASN(ctx context.Context, machineID string, asn uint32) error {
	m, err := r.UnscopedMachine().AdditionalMethods().get(ctx, machineID)
	if err != nil {
		return fmt.Errorf("unable to fetch machine %s for cleanup: %w", machineID, err)
	}

	if m.Allocation == nil {
		return r.UnscopedMachine().AdditionalMethods().releaseASN(ctx, asn)
	}

	if len(m.Allocation.MachineNetworks) == 0 {
		return r.UnscopedMachine().AdditionalMethods().releaseASN(ctx, asn)
	}

	idx := slices.IndexFunc(m.Allocation.MachineNetworks, func(n *metal.MachineNetwork) bool {
		return pointer.SafeDeref(n).ASN == asn
	})
	if idx < 0 {
		return r.UnscopedMachine().AdditionalMethods().releaseASN(ctx, asn)
	}

	return nil
}
