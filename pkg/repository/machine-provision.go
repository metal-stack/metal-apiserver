package repository

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/samber/lo"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/durationpb"
)

type (
	InjectRethinkDbError string
)

func (r *Store) MachineProvisionHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineProvisionPayload](t.Payload())
	if err != nil {
		return err
	}

	fsl, err := r.FilesystemLayout().AdditionalMethods().get(ctx, payload.FSL)
	if err != nil {
		return fmt.Errorf("fsl %q disappeared during allocation, %w: %w", payload.FSL, asynq.SkipRetry, err)
	}

	machine, err := r.findMachineCandidate(ctx, payload)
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
		machineNetworks []*metal.MachineNetwork
	)

	g.Go(func() error {
		if payload.MachineRole != metal.RoleFirewall {
			return nil
		}

		// TODO: make idempotent

		var err error

		machineVPN, err = r.allocateMachineVPN(ctx, payload.Project)
		if err != nil {
			return fmt.Errorf("unable to allocate machine vpn: %w", err)
		}

		return nil
	})

	g.Go(func() error {
		// the same unique ASN on all networks of this machine
		// TODO: how to make this idempotent?
		res, err := r.UnscopedMachine().AdditionalMethods().acquireASN(ctx)
		if err != nil {
			return fmt.Errorf("unable to acquire asn: %w", err)
		}

		asn = *res

		return nil
	})

	if err := g.Wait(); err != nil {
		return err
	}

	for _, nwSpec := range payload.Networks {
		g.Go(func() error {
			nw, _, err := r.allocateMachineNetwork(ctx, machine.ID, payload.Project, payload.Name, nwSpec, asn)
			if err != nil {
				return err
			}

			machineNetworks = append(machineNetworks, nw)

			return nil
		})
	}

	if err := g.Wait(); err != nil {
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
			return fmt.Errorf("error when allocating machine %q: %w", machine.ID, err)
		}

		r.log.Debug("machine allocated successfully")
	}

	err = r.queue.PushMetalHammerNotification(ctx, machine.ID, task.NotifyMetalHammerPayload{UUID: machine.Allocation.UUID})
	if err != nil {
		return err
	}

	r.log.Debug("metal-hammer notification pushed after machine allocation")

	return nil
}

func (r *Store) findMachineCandidate(ctx context.Context, spec *task.MachineProvisionPayload) (*metal.Machine, error) {
	machine, err := r.ds.Machine().Find(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		Preallocated: new(true),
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

	// TODO: in general we must ensure after finding the machine candidate that it is not in decommissioning state and that the connected switches already unconfigured the machine ports to pxe boot vrf

	if spec.UUID != nil {
		machine, err := r.UnscopedMachine().AdditionalMethods().get(ctx, *spec.UUID)

		machine.PreAllocated = true
		machine.Allocation = &metal.MachineAllocation{
			UUID: spec.AllocationUUID,
		}

		err = r.ds.Machine().Update(ctx, machine)
		if err != nil {
			return nil, fmt.Errorf("unable to preallocate machine: %w", err)
		}

		return machine, nil
	}

	return r.findWaitingMachine(ctx, spec.AllocationUUID, spec.Partition, spec.Project, spec.Size, spec.PlacementLabels, metal.Role(spec.MachineRole))
}

func (r *Store) allocateMachineVPN(ctx context.Context, project string) (*metal.MachineVPN, error) {
	if !r.UnscopedVPN().Enabled() {
		return nil, nil
	}

	if _, err := r.VPN(project).CreateUser(ctx, project); err != nil {
		if !errorutil.IsConflict(err) {
			return nil, fmt.Errorf("unable to create vpn user for project: %w", err)
		}
	}

	key, err := r.VPN(project).CreateAuthKey(ctx, &adminv2.VPNServiceAuthKeyRequest{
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

func (r *Store) findWaitingMachine(ctx context.Context, allocationUUID, partition, project, size string, placementLabels map[string]string, role metal.Role) (*metal.Machine, error) {
	if err := r.ds.Lock(ctx, partition, generic.NewLockOptExpirationTimeout(10*time.Second)); err != nil {
		return nil, fmt.Errorf("too many parallel machine allocations taking place, try again later:%w", err)
	}
	defer r.ds.Unlock(ctx, partition)

	candidates, err := r.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{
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
	ecs, err := r.ds.Event().List(ctx, nil)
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
			r.log.Error("cannot find machine provisioning event container", "machine", m, "error", err)
			// fall through, so the rest of the machines is getting evaluated
			continue
		}

		if ec.Liveliness != metal.MachineLivelinessAlive {
			continue
		}

		available = append(available, m)
	}

	if len(available) == 0 {
		return nil, errors.New("no machine available")
	}

	allocationType := apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_MACHINE.Enum()
	if role == metal.RoleFirewall {
		allocationType = apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_FIREWALL.Enum()
	}

	projectMachines, err := r.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{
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

	if err := r.UnscopedSizeReservation().AdditionalMethods().check(ctx, candidates, partition, project, size); err != nil {
		return nil, errorutil.NewResourceExhausted(err)
	}

	var placementTags []string

	if placementLabels != nil {
		placementTags = tags.ToTags(placementLabels)
	}

	desiredMachine, err := selectSpreadMachine(available, projectMachines, placementTags)
	if err != nil {
		return nil, err
	}

	machine := desiredMachine
	machine.PreAllocated = true
	machine.Allocation = &metal.MachineAllocation{
		UUID: allocationUUID,
	}

	err = r.ds.Machine().Update(ctx, machine)
	if err != nil {
		return nil, fmt.Errorf("unable to preallocate machine: %w", err)
	}

	return machine, nil
}

func (r *Store) allocateMachineNetwork(ctx context.Context, machineUUID, project, name string, spec *task.MachineProvisionNetwork, asn uint32) (*metal.MachineNetwork, []*metal.IP, error) {
	// TODO: make idempotent

	var (
		allocatedIPs []*metal.IP
	)

	if len(spec.IPs) == 0 {
		for _, af := range spec.Prefixes.AddressFamilies() {
			apiaf, err := metal.FromAddressFamily(af)
			if err != nil {
				return nil, nil, err
			}

			ip, err := r.IP(project).AdditionalMethods().create(ctx, &apiv2.IPServiceCreateRequest{
				Network:       spec.ID,
				Project:       project,
				Name:          &name,
				Description:   new("autoassigned"),
				Type:          apiv2.IPType_IP_TYPE_EPHEMERAL.Enum(),
				AddressFamily: apiaf,
				Machine:       &machineUUID,
			})
			if err != nil {
				return nil, nil, err
			}

			allocatedIPs = append(allocatedIPs, ip)
		}
	}

	for _, ip := range spec.IPs {
		ip.AddMachineId(machineUUID)

		err := r.ds.IP().Update(ctx, ip)
		if err != nil {
			return nil, nil, err
		}

		allocatedIPs = append(allocatedIPs, ip)
	}

	return &metal.MachineNetwork{
		NetworkID: spec.ID,
		Prefixes:  spec.Prefixes.String(),
		IPs: func() (res []string) {
			for _, ip := range allocatedIPs {
				res = append(res, ip.IPAddress)
			}
			return
		}(),
		DestinationPrefixes: spec.DestinationPrefixes.String(),
		// FIXME: this is set to make the old metal-api able to figure out the vrf,
		// can be removed once metal-api is no longer used for machine creation
		Private:     metal.IsChildNetwork(spec.NetworkType),
		Vrf:         spec.Vrf,
		ASN:         asn,
		ProjectID:   spec.ProjectID,
		NetworkType: spec.NetworkType,
		NATType:     spec.NATType,
		// We do not carry over these old parameters
		// PrivatePrimary: false,
		// Nat:            false,
		// Underlay:       false,
		// Shared:         false,
	}, allocatedIPs, nil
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
