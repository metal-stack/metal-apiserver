package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"uuid"

	"connectrpc.com/connect"
	"github.com/avast/retry-go/v4"
	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/enum"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/queries"
	"github.com/metal-stack/metal-apiserver/pkg/fsm"
	"github.com/metal-stack/metal-apiserver/pkg/issues"
	"github.com/metal-stack/metal-apiserver/pkg/tags"
	"github.com/metal-stack/metal-apiserver/pkg/token"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	maxMachineEvents = 15
)

type (
	machineRepository struct {
		s     *Store
		scope *ProjectScope
	}
)

func (r *machineRepository) Dhcp(ctx context.Context, req *infrav2.BootServiceDhcpRequest) (*infrav2.BootServiceDhcpResponse, error) {
	err := r.SendEvent(ctx, req.Uuid, &apiv2.MachineProvisioningEvent{
		Time:    timestamppb.Now(),
		Event:   apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_PXE_BOOTING,
		Message: "machine sent extended dhcp request",
	})
	if err != nil {
		return nil, err
	}

	machine, err := r.get(ctx, req.Uuid)
	if err != nil {
		return nil, err
	}

	if machine.PartitionID == "" {
		machine.PartitionID = req.Partition
		err := r.s.ds.Machine().Update(ctx, machine)
		if err != nil {
			return nil, err
		}
	}

	return &infrav2.BootServiceDhcpResponse{}, nil
}

func (r *machineRepository) SetMachineConnectedToVPN(ctx context.Context, id string, connected bool, ips []string) (*apiv2.Machine, error) {
	m, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Allocation == nil {
		return nil, errorutil.InvalidArgument("machine is not allocated")
	}
	if m.Allocation.VPN == nil {
		return nil, errorutil.InvalidArgument("machine is not configured for VPN")
	}
	m.Allocation.VPN.Connected = connected
	m.Allocation.VPN.IPs = ips

	err = r.s.ds.Machine().Update(ctx, m)
	if err != nil {
		return nil, err
	}

	return r.convertToProto(ctx, m)
}

func (r *machineRepository) SendEvent(ctx context.Context, machineID string, event *apiv2.MachineProvisioningEvent) error {
	if event == nil {
		return errorutil.InvalidArgument("event for machine %s is nil", machineID)
	}

	_, err := r.get(ctx, machineID)
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}

	// an event can actually create an empty machine. This enables us to also catch the very first PXE Booting event
	// in a machine lifecycle
	if errorutil.IsNotFound(err) {
		if _, err := uuid.Parse(machineID); err != nil {
			return errorutil.InvalidArgument("given machineid is not a well formed uuid: %w", err)
		}

		if _, err := r.s.ds.Machine().Create(ctx, &metal.Machine{ID: machineID}); err != nil {
			return err
		}
	}

	eventType, err := metal.ToProvisioningEventType(event.Event)
	if err != nil {
		return err
	}

	ev := &metal.ProvisioningEvent{
		Time:    time.Now(),
		Event:   eventType,
		Message: event.Message,
	}

	ec, err := r.s.ds.Event().Get(ctx, machineID)
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}

	if ec == nil {
		ec = &metal.ProvisioningEventContainer{
			ID:         machineID,
			Liveliness: metal.MachineLivelinessAlive,
		}
	}

	newEC, err := fsm.HandleProvisioningEvent(ctx, r.s.log, ec, ev)
	if err != nil {
		return err
	}

	if err = newEC.Validate(); err != nil {
		return err
	}
	newEC.TrimEvents(maxMachineEvents)

	return r.s.ds.Event().Upsert(ctx, newEC)
}

func (r *machineRepository) get(ctx context.Context, id string) (*metal.Machine, error) {
	machine, err := r.s.ds.Machine().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return machine, nil
}

func (r *machineRepository) matchScope(machine *metal.Machine) bool {
	if r.scope == nil {
		return true
	}

	allocationProject := pointer.SafeDeref(pointer.SafeDeref(machine).Allocation).Project
	return r.scope.projectID == allocationProject
}

func (r *machineRepository) create(ctx context.Context, req *apiv2.MachineServiceCreateRequest) (*metal.Machine, error) {
	result, err := r.allocateMachine(ctx, req)
	if err != nil {
		if result != nil {
			// FIXME migrate the whole mechanism of allocating to a task and roll back there on error
			r.rollback(ctx, result.rollbackEntities)
		}

		return nil, err
	}

	machine := result.machine

	err = r.s.queue.PushMachineAllocation(ctx, machine.ID, task.MachineAllocationPayload{UUID: machine.Allocation.UUID})
	if err != nil {
		return nil, err
	}

	return machine, nil
}

func (r *machineRepository) update(ctx context.Context, m *metal.Machine, req *apiv2.MachineServiceUpdateRequest) (*metal.Machine, error) {
	if req.Description != nil {
		m.Allocation.Description = *req.Description
	}

	if req.Labels != nil {
		m.Allocation.Labels = updateLabelsOnMap(req.Labels, m.Allocation.Labels)
	}

	if len(req.SshPublicKeys) > 0 {
		m.Allocation.SSHPubKeys = req.SshPublicKeys
	}

	if err := r.s.ds.Machine().Update(ctx, m); err != nil {
		return nil, err
	}

	return m, nil
}

func (r *machineRepository) delete(ctx context.Context, m *metal.Machine) (*deleteInfo, error) {
	if r.scope != nil {
		return nil, errorutil.FailedPrecondition("machines can only be deleted unscoped")
	}

	info, err := r.s.task.NewTask(&task.MachineDeletePayload{
		UUID: m.ID,
	})
	if err != nil {
		return nil, err
	}

	r.s.log.Info("machine delete enqueued, polling for completion", "info", info)

	if _, err := r.s.Task().WatchForTaskCompletion(ctx, nil, info.Queue, info.ID); err != nil {
		return nil, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
	}

	return &deleteInfo{
		taskID: &info.ID,
	}, nil
}

func (r *machineRepository) find(ctx context.Context, rq *apiv2.MachineQuery) (*metal.Machine, error) {
	ms, err := r.s.ds.Machine().Find(ctx, r.scopedMachineFilters(queries.MachineFilter(rq))...)
	if err != nil {
		return nil, err
	}

	return ms, nil
}

func (r *machineRepository) list(ctx context.Context, rq *apiv2.MachineQuery) ([]*metal.Machine, error) {
	machines, err := r.s.ds.Machine().List(ctx, r.scopedMachineFilters(queries.MachineFilter(rq))...)
	if err != nil {
		return nil, err
	}

	slices.SortFunc(machines, func(a, b *metal.Machine) int {
		return strings.Compare(a.ID, b.ID)
	})

	return machines, nil
}

func (r *machineRepository) convertFirewallRulesToInternal(firewallRules *apiv2.FirewallRules) (*metal.FirewallRules, error) {
	var (
		fwrules = &metal.FirewallRules{
			Egress:  []metal.EgressRule{},
			Ingress: []metal.IngressRule{},
		}
	)

	for _, ruleSpec := range firewallRules.Egress {
		protocolLowerCase, err := enum.GetStringValue(ruleSpec.Protocol)
		if err != nil {
			return nil, err
		}
		protocol, err := metal.ProtocolFromString(*protocolLowerCase)
		if err != nil {
			return nil, err
		}

		var ports []int
		for _, p := range ruleSpec.Ports {
			ports = append(ports, int(p))
		}

		rule := metal.EgressRule{
			Protocol: protocol,
			Ports:    ports,
			To:       ruleSpec.To,
			Comment:  ruleSpec.Comment,
		}

		if err := rule.Validate(); err != nil {
			return nil, err
		}

		fwrules.Egress = append(fwrules.Egress, rule)
	}

	for _, ruleSpec := range firewallRules.Ingress {
		protocolLowerCase, err := enum.GetStringValue(ruleSpec.Protocol)
		if err != nil {
			return nil, err
		}
		protocol, err := metal.ProtocolFromString(*protocolLowerCase)
		if err != nil {
			return nil, err
		}

		var ports []int
		for _, p := range ruleSpec.Ports {
			ports = append(ports, int(p))
		}

		rule := metal.IngressRule{
			Protocol: protocol,
			Ports:    ports,
			To:       ruleSpec.To,
			From:     ruleSpec.From,
			Comment:  ruleSpec.Comment,
		}

		if err := rule.Validate(); err != nil {
			return nil, err
		}

		fwrules.Ingress = append(fwrules.Ingress, rule)
	}

	return fwrules, nil
}

type machineLookup struct {
	partitions map[string]*apiv2.Partition
	sizes      map[string]*apiv2.Size
	images     map[string]*apiv2.Image
	fsls       map[string]*apiv2.FilesystemLayout
	networks   map[string]*metal.Network
	events     map[string]*metal.ProvisioningEventContainer
}

func (r *machineRepository) prefetchMachineLookup(ctx context.Context, ms []*metal.Machine) (*machineLookup, error) {
	var (
		partitionIDs, sizeIDs, imageIDs, fslIDs, networkIDs, machineIDs []string

		partitions = map[string]*apiv2.Partition{}
		sizes      = map[string]*apiv2.Size{}
		images     = map[string]*apiv2.Image{}
		fsls       = map[string]*apiv2.FilesystemLayout{}
		networks   map[string]*metal.Network
		events     map[string]*metal.ProvisioningEventContainer
	)

	for _, m := range ms {
		machineIDs = append(machineIDs, m.ID)
		partitionIDs = append(partitionIDs, m.PartitionID)
		sizeIDs = append(sizeIDs, m.SizeID)

		if m.Allocation == nil {
			continue
		}

		imageIDs = append(imageIDs, m.Allocation.ImageID)

		if m.Allocation.FilesystemLayout != nil {
			fslIDs = append(fslIDs, m.Allocation.FilesystemLayout.ID)
		}

		for _, nw := range m.Allocation.MachineNetworks {
			networkIDs = append(networkIDs, nw.NetworkID)
		}
	}

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		ps, err := getManyByIDs(gctx, r.s.ds.Partition(), partitionIDs)
		if err != nil {
			return err
		}

		for id, p := range ps {
			converted, err := r.s.Partition().AdditionalMethods().convertToProto(ctx, p)
			if err != nil {
				return err
			}

			partitions[id] = converted
		}

		return nil
	})

	g.Go(func() (err error) {
		ss, err := getManyByIDs(gctx, r.s.ds.Size(), sizeIDs)
		if err != nil {
			return err
		}

		for id, size := range ss {
			converted, err := r.s.Size().AdditionalMethods().convertToProto(ctx, size)
			if err != nil {
				return err
			}

			sizes[id] = converted
		}

		return err
	})

	g.Go(func() (err error) {
		imgs, err := getManyByIDs(gctx, r.s.ds.Image(), imageIDs)
		if err != nil {
			return err
		}

		for id, image := range imgs {
			converted, err := r.s.Image().AdditionalMethods().convertToProto(ctx, image)
			if err != nil {
				return err
			}

			images[id] = converted
		}

		return err
	})
	g.Go(func() (err error) {
		layouts, err := getManyByIDs(gctx, r.s.ds.FilesystemLayout(), fslIDs)
		if err != nil {
			return err
		}

		for id, fsl := range layouts {
			converted, err := r.s.FilesystemLayout().AdditionalMethods().convertToProto(ctx, fsl)
			if err != nil {
				return err
			}
			fsls[id] = converted
		}

		return err
	})

	g.Go(func() (err error) {
		networks, err = getManyByIDs(gctx, r.s.ds.Network(), networkIDs)
		return err
	})

	g.Go(func() (err error) {
		events, err = getManyByIDs(gctx, r.s.ds.Event(), machineIDs)
		return err
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return &machineLookup{
		networks:   networks,
		events:     events,
		partitions: partitions,
		sizes:      sizes,
		images:     images,
		fsls:       fsls,
	}, nil
}

func (r *machineRepository) convertToProto(ctx context.Context, m *metal.Machine) (*apiv2.Machine, error) {
	res, err := r.convertToProtoList(ctx, []*metal.Machine{m})
	if err != nil {
		return nil, err
	}

	return res[0], nil
}

func (r *machineRepository) convertToProtoList(ctx context.Context, ms []*metal.Machine) ([]*apiv2.Machine, error) {
	l, err := r.prefetchMachineLookup(ctx, ms)
	if err != nil {
		return nil, err
	}

	res := make([]*apiv2.Machine, 0, len(ms))
	for _, m := range ms {
		converted, err := r.convertMachine(m, l)
		if err != nil {
			return nil, err
		}
		res = append(res, converted)
	}

	return res, nil
}

// convertMachine converts a machine to its api representation, it must not do any backend calls.
func (r *machineRepository) convertMachine(m *metal.Machine, l *machineLookup) (*apiv2.Machine, error) {
	var (
		labels           *apiv2.Labels
		allocationLabels *apiv2.Labels
		placementLabels  *apiv2.Labels
		allocation       *apiv2.MachineAllocation
		condition        *apiv2.MachineCondition
		size             *apiv2.Size
		vpn              *apiv2.MachineVPN
		dnsServers       []*apiv2.DNSServer
		ntpServers       []*apiv2.NTPServer
		firewallRules    *apiv2.FirewallRules
		machineNetworks  []*apiv2.MachineNetwork
		filesystemLayout *apiv2.FilesystemLayout
	)

	if len(m.Tags) > 0 {
		labels = &apiv2.Labels{
			Labels: tags.ToLabels(m.Tags),
		}
	}

	// For machines which are initially created there is no known partition yet
	partition := l.partitions[m.PartitionID]
	// For machines which are initially created there is no known size yet
	size, ok := l.sizes[m.SizeID]
	if !ok {
		size = r.s.Size().AdditionalMethods().unknownSize()
	}

	var (
		disks []*apiv2.MachineBlockDevice
		cpus  []*apiv2.MetalCPU
		gpus  []*apiv2.MetalGPU
		nics  []*apiv2.MachineNic
	)

	for _, disk := range m.Hardware.Disks {
		disks = append(disks, &apiv2.MachineBlockDevice{
			Name: disk.Name,
			Size: disk.Size,
		})
	}

	for _, cpu := range m.Hardware.MetalCPUs {
		cpus = append(cpus, &apiv2.MetalCPU{
			Vendor:  cpu.Vendor,
			Model:   cpu.Model,
			Cores:   cpu.Cores,
			Threads: cpu.Threads,
		})
	}

	for _, gpu := range m.Hardware.MetalGPUs {
		gpus = append(gpus, &apiv2.MetalGPU{
			Vendor: gpu.Vendor,
			Model:  gpu.Model,
		})
	}

	for _, nic := range m.Hardware.Nics {
		var neighs []*apiv2.MachineNic
		for _, neigh := range nic.Neighbors {
			neighs = append(neighs, &apiv2.MachineNic{
				Hostname:   neigh.Hostname,
				Mac:        string(neigh.MacAddress), //nolint:staticcheck
				Name:       neigh.Name,
				Identifier: neigh.Identifier,
			})
		}
		nics = append(nics, &apiv2.MachineNic{
			Mac:        string(nic.MacAddress), //nolint:staticcheck
			Name:       nic.Name,
			Identifier: nic.Identifier,
			Neighbors:  neighs,
		})
	}

	hardware := &apiv2.MachineHardware{
		Memory: m.Hardware.Memory,
		Disks:  disks,
		Cpus:   cpus,
		Gpus:   gpus,
		Nics:   nics,
	}

	if m.Allocation != nil {
		alloc := m.Allocation

		image, ok := l.images[alloc.ImageID]
		if !ok {
			return nil, errorutil.NotFound("no image with id %q found", alloc.ImageID)
		}

		if alloc.FilesystemLayout != nil {
			filesystemLayout, ok = l.fsls[alloc.FilesystemLayout.ID]
			if !ok {
				return nil, errorutil.NotFound("no filesystemlayout with id %q found", alloc.FilesystemLayout.ID)
			}
		}

		if alloc.VPN != nil {
			vpn = &apiv2.MachineVPN{
				ControlPlaneAddress: alloc.VPN.ControlPlaneAddress,
				AuthKey:             alloc.VPN.AuthKey,
				Connected:           alloc.VPN.Connected,
				Ips:                 alloc.VPN.IPs,
			}
		}
		for _, dns := range alloc.DNSServers {
			dnsServers = append(dnsServers, &apiv2.DNSServer{
				Ip: dns.IP,
			})
		}
		for _, ntp := range alloc.NTPServers {
			ntpServers = append(ntpServers, &apiv2.NTPServer{
				Address: ntp.Address,
			})
		}
		if alloc.FirewallRules != nil {
			var (
				egress  []*apiv2.FirewallEgressRule
				ingress []*apiv2.FirewallIngressRule
			)
			for _, e := range alloc.FirewallRules.Egress {
				protocol, err := enum.GetEnum[apiv2.IPProtocol](strings.ToLower(string(e.Protocol)))
				if err != nil {
					return nil, err
				}
				var ports []uint32
				for _, p := range e.Ports {
					ports = append(ports, uint32(p))
				}
				egress = append(egress, &apiv2.FirewallEgressRule{
					Protocol: protocol,
					Ports:    ports,
					To:       e.To,
					Comment:  e.Comment,
				})
			}
			for _, i := range alloc.FirewallRules.Ingress {
				protocol, err := enum.GetEnum[apiv2.IPProtocol](strings.ToLower(string(i.Protocol)))
				if err != nil {
					return nil, err
				}
				var ports []uint32
				for _, p := range i.Ports {
					ports = append(ports, uint32(p))
				}
				ingress = append(ingress, &apiv2.FirewallIngressRule{
					Protocol: protocol,
					Ports:    ports,
					To:       i.To,
					From:     i.From,
					Comment:  i.Comment,
				})
			}
			firewallRules = &apiv2.FirewallRules{
				Egress:  egress,
				Ingress: ingress,
			}
		}

		for _, nw := range alloc.MachineNetworks {
			metalNetwork, ok := l.networks[nw.NetworkID]
			if !ok {
				return nil, errorutil.NotFound("no network with id %q found", nw.NetworkID)
			}
			networkType, err := metal.FromNetworkType(metalNetwork.NetworkType)
			if err != nil {
				return nil, err
			}
			natType, err := metal.FromNATType(metalNetwork.NATType)
			if err != nil {
				return nil, err
			}

			machineNetworks = append(machineNetworks, &apiv2.MachineNetwork{
				Network:             nw.NetworkID,
				Ips:                 nw.IPs,
				Prefixes:            nw.Prefixes,            // TODO would be better if we fetch from metalNetwork
				DestinationPrefixes: nw.DestinationPrefixes, // TODO would be better if we fetch from metalNetwork
				NetworkType:         networkType,
				NatType:             natType,
				Vrf:                 uint64(nw.Vrf),
				Asn:                 nw.ASN,
				Project:             pointer.PointerOrNil(nw.ProjectID),
			})
		}

		allocationType, err := enum.GetEnum[apiv2.MachineAllocationType](strings.ToLower(string(alloc.Role)))
		if err != nil {
			return nil, err
		}

		if m.Allocation.Labels != nil {
			allocationLabels = &apiv2.Labels{
				Labels: m.Allocation.Labels,
			}
		}

		if m.Allocation.PlacementLabels != nil {
			placementLabels = &apiv2.Labels{
				Labels: m.Allocation.PlacementLabels,
			}
		}

		allocation = &apiv2.MachineAllocation{
			Uuid: alloc.UUID,
			Meta: &apiv2.Meta{
				CreatedAt: timestamppb.New(alloc.Created),
				Labels:    allocationLabels,
			},
			PlacementLabels:  placementLabels,
			Name:             alloc.Name,
			Description:      alloc.Description,
			CreatedBy:        alloc.Creator,
			Project:          alloc.Project,
			Image:            image,
			FilesystemLayout: filesystemLayout,
			Networks:         machineNetworks,
			Hostname:         alloc.Hostname,
			SshPublicKeys:    alloc.SSHPubKeys,
			Userdata:         alloc.UserData,
			AllocationType:   allocationType,
			FirewallRules:    firewallRules,
			DnsServers:       dnsServers,
			NtpServers:       ntpServers,
			Vpn:              vpn,
		}
	}

	apiv2State, err := metal.ToAPIV2MachineStatus(m.State.Value)
	if err != nil {
		return nil, err
	}
	condition = &apiv2.MachineCondition{
		State:       apiv2State,
		Description: m.State.Description,
		Issuer:      m.State.Issuer,
	}

	result := &apiv2.Machine{
		Uuid: m.ID,
		Meta: &apiv2.Meta{
			CreatedAt:  timestamppb.New(m.Created),
			UpdatedAt:  timestamppb.New(m.Changed),
			Labels:     labels,
			Generation: m.Generation,
		},
		Partition:  partition,
		Rack:       m.RackID,
		Room:       m.RoomID,
		Size:       size,
		Hardware:   hardware,
		Allocation: allocation,
	}

	if event, ok := l.events[m.ID]; ok {

		liveliness, err := enum.GetEnum[apiv2.MachineLiveliness](strings.ToLower(string(event.Liveliness)))
		if err != nil {
			return nil, err
		}
		var (
			lastEventTime  *timestamppb.Timestamp
			lastErrorEvent *apiv2.MachineProvisioningEvent
			state          apiv2.MachineProvisioningEventState
			events         []*apiv2.MachineProvisioningEvent
		)
		if event.LastEventTime != nil {
			lastEventTime = timestamppb.New(*event.LastEventTime)
		}
		if event.LastErrorEvent != nil {
			eventType, err := enum.GetEnum[apiv2.MachineProvisioningEventType](event.LastErrorEvent.Event.String())
			if err != nil {
				return nil, err
			}
			lastErrorEvent = &apiv2.MachineProvisioningEvent{
				Time:  timestamppb.New(event.LastErrorEvent.Time),
				Event: eventType,
			}
		}

		for _, e := range event.Events {
			eventType, err := enum.GetEnum[apiv2.MachineProvisioningEventType](string(e.Event))
			if err != nil {
				return nil, err
			}

			events = append(events, &apiv2.MachineProvisioningEvent{
				Time:    timestamppb.New(e.Time),
				Event:   eventType,
				Message: e.Message,
			})
		}

		result.RecentProvisioningEvents = &apiv2.MachineRecentProvisioningEvents{
			LastEventTime:  lastEventTime,
			LastErrorEvent: lastErrorEvent,
			Events:         events,
			State:          state,
		}

		result.Status = &apiv2.MachineStatus{
			Condition:          condition,
			LedState:           &apiv2.MachineChassisIdentifyLEDState{},
			Liveliness:         liveliness,
			MetalHammerVersion: m.State.MetalHammerVersion,
		}
	}

	return result, nil
}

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

	var (
		alloc                    = pointer.SafeDeref(m.Allocation)
		machineIpAllocationUUIDs []string
		headscaleNodeID          *uint64
	)

	for _, nw := range alloc.MachineNetworks {
		for _, ipAddress := range nw.IPs {
			ip, err := r.s.IP(req.Project).Get(ctx, ipAddress)
			if err != nil {
				if errorutil.IsNotFound(err) {
					continue
				}

				return nil, err
			}

			machineIpAllocationUUIDs = append(machineIpAllocationUUIDs, ip.Uuid)
		}
	}

	if alloc.Role == metal.RoleFirewall && r.s.UnscopedVPN().Enabled() && alloc.VPN != nil {
		node, err := r.s.VPN(alloc.Project).getNode(ctx, m.ID, alloc.Project)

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
		AllocationUUID:           alloc.UUID,
		HeadscaleNodeID:          headscaleNodeID,
		MachineIpAllocationUUIDs: machineIpAllocationUUIDs,
		Partition:                m.PartitionID,
		Project:                  alloc.Project,
		RackID:                   m.RackID,
		UUID:                     m.ID,
	})
	if err != nil {
		return nil, errorutil.NewInternal(err)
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

func (r *machineRepository) Register(ctx context.Context, req *infrav2.BootServiceRegisterRequest) (*metal.Machine, error) {
	if req.Uuid == "" {
		return nil, errorutil.InvalidArgument("uuid is empty")
	}
	if req.Hardware == nil {
		return nil, errorutil.InvalidArgument("hardware is nil")
	}
	if req.Bios == nil {
		return nil, errorutil.InvalidArgument("bios is nil")
	}

	m, err := r.s.ds.Machine().Get(ctx, req.Uuid)
	if err != nil && !errorutil.IsNotFound(err) {
		return nil, err
	}
	// TODO changed behavior compared to metal-api, create machine here if not already done during dhcp request
	if m == nil {
		m, err = r.s.ds.Machine().Create(ctx, &metal.Machine{ID: req.Uuid})
		if err != nil {
			return nil, err
		}
	}

	disks := []metal.BlockDevice{}
	for i := range req.Hardware.Disks {
		d := req.Hardware.Disks[i]
		disks = append(disks, metal.BlockDevice{
			Name: d.Name,
			Size: d.Size,
		})
	}

	nics := metal.Nics{}
	for _, nic := range req.Hardware.Nics {
		neighs := metal.Nics{}
		for _, neigh := range nic.Neighbors {
			neighs = append(neighs, metal.Nic{
				Name:       neigh.Name,
				MacAddress: neigh.Mac, //nolint:staticcheck
				Hostname:   neigh.Hostname,
				Identifier: neigh.Identifier,
			})
		}
		nics = append(nics, metal.Nic{
			Name:       nic.Name,
			MacAddress: nic.Mac, //nolint:staticcheck
			Identifier: nic.Identifier,
			Neighbors:  neighs,
		})
	}

	cpus := []metal.MetalCPU{}
	for _, cpu := range req.Hardware.Cpus {
		cpus = append(cpus, metal.MetalCPU{
			Vendor:  cpu.Vendor,
			Model:   cpu.Model,
			Cores:   cpu.Cores,
			Threads: cpu.Threads,
		})
	}

	gpus := []metal.MetalGPU{}
	for _, gpu := range req.Hardware.Gpus {
		gpus = append(gpus, metal.MetalGPU{
			Vendor: gpu.Vendor,
			Model:  gpu.Model,
		})
	}

	machineHardware := metal.MachineHardware{
		Memory:    req.Hardware.Memory,
		Disks:     disks,
		Nics:      nics,
		MetalCPUs: cpus,
		MetalGPUs: gpus,
	}

	size, err := r.s.Size().AdditionalMethods().FromHardware(ctx, machineHardware)
	if err != nil {
		size = metal.UnknownSize()
		r.s.log.Error("no size found for hardware, defaulting to unknown size", "hardware", machineHardware, "error", err)
	}

	var ipmi metal.IPMI
	if req.Bmc != nil {
		bmc := req.Bmc

		ipmi = metal.IPMI{
			Address:     bmc.Address,
			MacAddress:  bmc.Mac,
			User:        bmc.User,
			Password:    bmc.Password,
			Interface:   bmc.Interface,
			BMCVersion:  bmc.Version,
			PowerState:  bmc.PowerState,
			LastUpdated: time.Now(),
		}
	}

	if req.Fru != nil {
		ipmi.Fru = metal.Fru{
			ChassisPartNumber:   pointer.SafeDeref(req.Fru.ChassisPartNumber),
			ChassisPartSerial:   pointer.SafeDeref(req.Fru.ChassisPartSerial),
			BoardMfg:            pointer.SafeDeref(req.Fru.BoardMfg),
			BoardMfgSerial:      pointer.SafeDeref(req.Fru.BoardMfgSerial),
			BoardPartNumber:     pointer.SafeDeref(req.Fru.BoardPartNumber),
			ProductManufacturer: pointer.SafeDeref(req.Fru.ProductManufacturer),
			ProductPartNumber:   pointer.SafeDeref(req.Fru.ProductPartNumber),
			ProductSerial:       pointer.SafeDeref(req.Fru.ProductSerial),
		}
	}

	if m == nil {
		// machine is not in the database, create it
		m = &metal.Machine{
			ID:         req.Uuid,
			Allocation: nil,
			SizeID:     size.ID,
			Hardware:   machineHardware,
			BIOS: metal.BIOS{
				Version: req.Bios.Version,
				Vendor:  req.Bios.Vendor,
				Date:    req.Bios.Date,
			},
			State: metal.MachineState{
				Value:              metal.AvailableState,
				MetalHammerVersion: req.MetalHammerVersion,
			},
			LEDState: metal.ChassisIdentifyLEDState{
				Value:       metal.LEDStateOff,
				Description: "Machine registered",
			},
			Tags:        req.Tags,
			IPMI:        ipmi,
			PartitionID: req.Partition,
		}

		_, err := r.s.ds.Machine().Create(ctx, m)
		if err != nil {
			return nil, err
		}
	} else {
		// machine has already registered, update it
		m.SizeID = size.ID
		m.Hardware = machineHardware
		m.BIOS.Version = req.Bios.Version
		m.BIOS.Vendor = req.Bios.Vendor
		m.BIOS.Date = req.Bios.Date
		m.IPMI = ipmi
		m.State.MetalHammerVersion = req.MetalHammerVersion
		m.PartitionID = req.Partition

		if err = r.s.ds.Machine().Update(ctx, m); err != nil {
			return nil, err
		}
	}

	info, err := r.s.task.NewTask(&task.MachineRegisterPayload{
		UUID: m.ID,
	})
	if err != nil {
		return nil, err
	}

	r.s.log.Info("machine registration task enqueued, polling for completion", "info", info)

	if _, err := r.s.Task().WatchForTaskCompletion(ctx, nil, info.Queue, info.ID); err != nil {
		return nil, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
	}

	return m, nil
}

func (r *machineRepository) InstallationSucceeded(ctx context.Context, req *infrav2.BootServiceInstallationSucceededRequest) (*metal.Machine, error) {
	m, err := r.s.ds.Machine().Get(ctx, req.Uuid)
	if err != nil {
		return nil, err
	}
	if m.Allocation == nil {
		return nil, fmt.Errorf("the machine %q is not allocated", req.Uuid)
	}

	vrf := ""
	switch role := m.Allocation.Role; role {
	case metal.RoleFirewall:
		// firewalls are not connected into tenant vrfs
		vrf = "default"
	case metal.RoleMachine:
		// TODO machineNetworks still are old-fashioned
		for _, mn := range m.Allocation.MachineNetworks {
			if mn.Private {
				vrf = fmt.Sprintf("vrf%d", mn.Vrf)
				break
			}
		}
	default:
		return nil, fmt.Errorf("unknown allocation role:%q found", role)
	}
	if vrf == "" {
		return nil, fmt.Errorf("the machine %q could not be put into the vrf because no vrf was found", req.Uuid)
	}

	info, err := r.s.task.NewTask(&task.MachineInstallationSucceededPayload{
		UUID:            m.ID,
		AllocationUUID:  m.Allocation.UUID,
		ConsolePassword: req.ConsolePassword,
		Vrf:             vrf,
	})
	if err != nil {
		return nil, err
	}

	r.s.log.Info("machine installation succeed enqueued, polling for completion", "info", info)

	if _, err := r.s.Task().WatchForTaskCompletion(ctx, nil, info.Queue, info.ID); err != nil {
		return nil, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
	}

	return m, nil
}

func (r *machineRepository) UpdateBMCInfo(ctx context.Context, req *infrav2.UpdateBMCInfoRequest) (*infrav2.UpdateBMCInfoResponse, error) {
	if req.Partition == "" {
		return nil, errorutil.InvalidArgument("partition id must not be empty")
	}

	partition, err := r.s.ds.Partition().Get(ctx, req.Partition)
	if err != nil {
		return nil, err
	}

	ms, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{Partition: &partition.ID}))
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
	machines, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(req.Query))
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

type machineBMCCommandOption any

type syncOpt struct {
	sync bool
}

func RunSync(sync bool) machineBMCCommandOption {
	return &syncOpt{
		sync: sync,
	}
}

func (r *machineRepository) MachineBMCCommand(ctx context.Context, machineUUID, partition string, command apiv2.MachineBMCCommand, opts ...machineBMCCommandOption) (string, error) {
	cmdString, err := enum.GetStringValue(command)
	if err != nil {
		return "", errorutil.InvalidArgument("unknown command: %s", command)
	}

	// as we have a write timeout of 60 seconds, we choose something lower
	const bmcCommandTimeout = 45 * time.Second

	var (
		runSync   = true
		cmd       = *cmdString
		commandId = machineUUID + ":machine-bmc-command:" + cmd
	)

	for _, opt := range opts {
		switch o := opt.(type) {
		case *syncOpt:
			runSync = o.sync
		default:
			return "", fmt.Errorf("unknown bmc command opt: %T", o)
		}
	}

	info, err := r.s.task.NewTask(&task.MachineBMCCommandPayload{
		UUID:      machineUUID,
		Partition: partition,
		Command:   cmd,
		CommandID: commandId,
	},
		asynq.Timeout(bmcCommandTimeout),
		asynq.MaxRetry(0),
	)
	if err != nil {
		return "", err
	}

	r.s.log.Info("machine bmc command enqueued", "info", info)

	if runSync {
		if _, err = r.s.Task().WatchForTaskCompletion(ctx, &task.WatchConfig{
			Timeout:  new(bmcCommandTimeout),
			Interval: new(1 * time.Second),
		}, info.Queue, info.ID); err != nil {
			return info.ID, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
		}
	}

	return info.ID, nil
}

func (r *machineRepository) Wait(ctx context.Context, req *infrav2.BootServiceWaitRequest, srv *connect.ServerStream[infrav2.BootServiceWaitResponse]) error {
	var (
		machineID = req.Uuid
		log       = r.s.log.With("machine-id", machineID)

		getAllocation = func() (*apiv2.MachineAllocation, error) {
			machine, err := r.s.UnscopedMachine().Get(ctx, machineID)
			if err != nil {
				return nil, err
			}

			if machine.Allocation != nil {
				return machine.Allocation, nil
			}

			return nil, nil
		}
	)

	alloc, err := getAllocation()
	if err != nil {
		return err
	}

	if alloc != nil {
		log.Debug("wait for machine allocation called, allocation for machine already exists", "allocation", alloc)

		err = srv.Send(&infrav2.BootServiceWaitResponse{
			Allocation: alloc,
		})
		if err != nil {
			return err
		}

		return nil
	}

	log.Debug("set machine waiting flag to true")

	err = r.setMachineWaitingFlag(ctx, machineID, true)
	if err != nil {
		return err
	}
	defer func() {
		log.Debug("set machine waiting flag to false")

		err = r.setMachineWaitingFlag(context.Background(), machineID, false)
		if err != nil {
			log.Error("unable to toggle machine waiting flag back to false", "error", err)
		}
	}()

	changes, err := r.s.ds.Machine().Watch(ctx, machineID)
	if err != nil {
		return err
	}

	for {
		select {
		case change, ok := <-changes:
			if !ok {
				return fmt.Errorf("stream was closed unexpectedly")
			}

			if change.New == nil || change.New.Allocation == nil {
				continue
			}

			log.Debug("machine was allocated, noticed by watching db", "allocation", alloc)

			machine, err := r.convertToProto(ctx, change.New)
			if err != nil {
				return err
			}

			err = srv.Send(&infrav2.BootServiceWaitResponse{
				Allocation: machine.Allocation,
			})
			if err != nil {
				return err
			}

			return nil

		case <-time.Tick(1 * time.Minute):
			alloc, err := getAllocation()
			if err != nil {
				return err
			}

			if alloc == nil {
				// re-ensure this one is really set
				err = r.setMachineWaitingFlag(ctx, machineID, true)
				if err != nil {
					return err
				}

				continue
			}

			log.Debug("machine was allocated, noticed by polling db", "allocation", alloc)

			err = srv.Send(&infrav2.BootServiceWaitResponse{
				Allocation: alloc,
			})
			if err != nil {
				return err
			}

			return nil

		case <-ctx.Done():
			log.Debug("machine wait ended", "allocation", alloc)

			return nil
		}
	}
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

func (r *machineRepository) SetState(ctx context.Context, req *adminv2.MachineServiceSetStateRequest) (*adminv2.MachineServiceSetStateResponse, error) {
	ms, err := r.s.ds.Machine().Get(ctx, req.Uuid)
	if err != nil {
		return nil, err
	}
	issuer := "unknown issuer"
	tok, ok := token.TokenFromContext(ctx)
	if ok {
		issuer = tok.User
	}
	ms.State.Description = req.Description
	ms.State.Issuer = issuer

	switch req.State {
	case apiv2.MachineState_MACHINE_STATE_LOCKED:
		ms.State.Value = metal.LockedState
	case apiv2.MachineState_MACHINE_STATE_TAINTED:
		ms.State.Value = metal.TaintedState
	case apiv2.MachineState_MACHINE_STATE_AVAILABLE:
		ms.State.Value = metal.AvailableState
	default:
		return nil, errorutil.InvalidArgument("given state %q is not supported", req.State)
	}

	err = r.s.ds.Machine().Update(ctx, ms)
	if err != nil {
		return nil, err
	}

	apiv2Machine, err := r.convertToProto(ctx, ms)
	if err != nil {
		return nil, err
	}

	return &adminv2.MachineServiceSetStateResponse{
		Machine: apiv2Machine,
	}, nil
}

func (r *machineRepository) Issues(ctx context.Context, req *adminv2.MachineServiceIssuesRequest) (*adminv2.MachineServiceIssuesResponse, error) {

	var (
		ms []*metal.Machine

		severity           = issues.SeverityMinor
		only               []issues.Type
		omit               []issues.Type
		lastErrorThreshold = issues.DefaultLastErrorThreshold()
	)

	if req.Query == nil {
		req.Query = &apiv2.MachineIssuesQuery{
			MachineQuery: &apiv2.MachineQuery{},
		}
	}

	if req.Query.Severity != nil && *req.Query.Severity != apiv2.MachineIssueSeverity_MACHINE_ISSUE_SEVERITY_UNSPECIFIED {
		severityString, err := enum.GetStringValue(*req.Query.Severity)
		if err != nil {
			return nil, err
		}
		severity, err = issues.SeverityFromString(*severityString)
		if err != nil {
			return nil, err
		}
	}

	if len(req.Query.Omit) > 0 {
		for _, o := range req.Query.Omit {
			it, err := issues.FromAPIV2Type(o)
			if err != nil {
				return nil, err
			}
			_, err = issues.NewIssueFromType(it)
			if err != nil {
				return nil, err
			}

			omit = append(omit, it)
		}
	}

	if len(req.Query.Only) > 0 {
		for _, o := range req.Query.Only {
			it, err := issues.FromAPIV2Type(o)
			if err != nil {
				return nil, err
			}
			_, err = issues.NewIssueFromType(it)
			if err != nil {
				return nil, err
			}

			only = append(only, it)
		}
	}

	if req.Query.LastErrorThreshold != nil {
		lastErrorThreshold = req.Query.LastErrorThreshold.AsDuration()
	}

	// TODO if only some machines are specified in the machine query the certain issues cannot
	// be identified because the comparison with other machines is not possible.
	// One example would be bmc_without_distinct_ip
	ms, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(req.Query.MachineQuery))
	if err != nil {
		return nil, err
	}

	ecs, err := r.s.ds.Event().List(ctx, nil)
	if err != nil {
		return nil, err
	}

	machinesWithIssues, err := issues.Find(&issues.Config{
		Machines:           ms,
		EventContainers:    ecs,
		Severity:           severity,
		Only:               only,
		Omit:               omit,
		LastErrorThreshold: lastErrorThreshold,
	})
	if err != nil {
		return nil, err
	}

	var allIssues []*apiv2.MachineIssues
	for _, machineWithIssues := range machinesWithIssues.ToList() {
		entry := &apiv2.MachineIssues{
			Uuid: machineWithIssues.Machine.ID,
		}
		for _, issue := range machineWithIssues.Issues {
			issueType, err := issues.ToAPIV2Type(issue.Type)
			if err != nil {
				return nil, err
			}
			var severity apiv2.MachineIssueSeverity
			switch issue.Severity {
			case issues.SeverityMinor:
				severity = apiv2.MachineIssueSeverity_MACHINE_ISSUE_SEVERITY_MINOR
			case issues.SeverityMajor:
				severity = apiv2.MachineIssueSeverity_MACHINE_ISSUE_SEVERITY_MAJOR
			case issues.SeverityCritical:
				severity = apiv2.MachineIssueSeverity_MACHINE_ISSUE_SEVERITY_CRITICAL
			default:
				return nil, fmt.Errorf("unknown issue severity:%s", issue.Severity)
			}
			entry.Issues = append(entry.Issues, &apiv2.MachineIssue{
				Type:         issueType,
				Severity:     severity,
				Details:      issue.Details,
				Description:  issue.Description,
				ReferenceUrl: issue.RefURL,
			})
		}

		allIssues = append(allIssues, entry)
	}

	return &adminv2.MachineServiceIssuesResponse{Issues: allIssues}, nil
}

func (r *machineRepository) Resurrect(ctx context.Context) ([]*apiv2.Machine, error) {
	r.s.log.Info("machine resurrection was requested")

	machines, err := r.s.ds.Machine().List(ctx, queries.MachineFilter(&apiv2.MachineQuery{
		NotAllocated: new(true),
	}))
	if err != nil {
		return nil, err
	}

	var processedMachines []*apiv2.Machine

	for _, m := range machines {
		log := r.s.log.With("machineID", m.ID)

		if m.State.Value == metal.LockedState || m.State.Value == metal.TaintedState {
			log.Debug("not considering machine for resurrection because locked or tainted")
			continue
		}

		provisioningEvents, err := r.s.ds.Event().Get(ctx, m.ID)
		if err != nil {
			// we have no provisioning events... we cannot tell
			log.Debug("no provisioning events found for resurrection", "error", err)
			continue
		}

		if provisioningEvents.LastEventTime == nil {
			continue
		}

		var (
			isDead = provisioningEvents.Liveliness == metal.MachineLivelinessDead && time.Since(*provisioningEvents.LastEventTime) > metal.MachineResurrectAfter
		)

		if isDead || provisioningEvents.FailedMachineReclaim {
			log.Info("resurrecting machine", "liveliness", provisioningEvents.Liveliness, "since", time.Since(*provisioningEvents.LastEventTime).String())

			if _, err := r.MachineBMCCommand(ctx, m.ID, m.PartitionID, apiv2.MachineBMCCommand_MACHINE_BMC_COMMAND_MACHINE_DELETED, RunSync(false)); err != nil {
				log.Error("error during machine resurrection", "error", err)
				continue
			}

			if err := r.SendEvent(ctx, m.ID, &apiv2.MachineProvisioningEvent{
				Time:    timestamppb.Now(),
				Event:   apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_PLANNED_REBOOT,
				Message: "machine housekeeping resurrected machine",
			}); err != nil {
				log.Error("unable to send machine event", "error", err)
			}

			v2machine, err := r.convertToProto(ctx, m)
			if err != nil {
				return nil, err
			}

			processedMachines = append(processedMachines, v2machine)

			continue
		}
	}

	r.s.log.Info("finished machine resurrection")

	return processedMachines, nil
}

func (r *machineRepository) MachineLiveliness(ctx context.Context) ([]*adminv2.MachineWithLiveliness, error) {
	r.s.log.Info("machine liveliness was requested")

	machines, err := r.list(ctx, &apiv2.MachineQuery{})
	if err != nil {
		return nil, err
	}

	var (
		unknown           = 0
		alive             = 0
		dead              = 0
		errs              = 0
		processedMachines []*adminv2.MachineWithLiveliness
	)

	for _, m := range machines {
		lvlness, changed, err := r.evaluateMachineLiveliness(ctx, m)
		if err != nil {
			r.s.log.Error("cannot update liveliness", "error", err, "machine", m)
			errs++
			// fall through, so the rest of the machines is getting evaluated
			continue
		}
		var v2lvlness apiv2.MachineLiveliness
		switch lvlness {
		case metal.MachineLivelinessAlive:
			alive++
			v2lvlness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_ALIVE
		case metal.MachineLivelinessDead:
			dead++
			v2lvlness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_DEAD
		case metal.MachineLivelinessUnknown:
			unknown++
			v2lvlness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_UNKNOWN
		}
		if !changed {
			continue
		}
		processedMachines = append(processedMachines, &adminv2.MachineWithLiveliness{
			Uuid:       m.ID,
			Liveliness: v2lvlness,
		})
	}

	r.s.log.Info("machine liveliness evaluated", "alive", alive, "dead", dead, "unknown", unknown, "errors", errs)

	return processedMachines, nil
}

func (r *machineRepository) evaluateMachineLiveliness(ctx context.Context, m *metal.Machine) (metal.MachineLiveliness, bool, error) {
	provisioningEvents, err := r.s.ds.Event().Find(ctx, queries.EventFilter(m.ID))
	if err != nil {
		// we have no provisioning events... we cannot tell
		return metal.MachineLivelinessUnknown, false, fmt.Errorf("no provisioning event container found for machine: %s", m.ID)
	}

	if provisioningEvents.LastEventTime == nil {
		return provisioningEvents.Liveliness, false, nil
	}

	previousLiveliness := provisioningEvents.Liveliness
	if time.Since(*provisioningEvents.LastEventTime) > metal.MachineDeadAfter {
		if m.Allocation != nil {
			// the machine is either dead or the customer did turn off the phone home service
			provisioningEvents.Liveliness = metal.MachineLivelinessUnknown
		} else {
			// the machine is just dead
			provisioningEvents.Liveliness = metal.MachineLivelinessDead
		}
	} else {
		provisioningEvents.Liveliness = metal.MachineLivelinessAlive
	}

	if previousLiveliness == provisioningEvents.Liveliness {
		return previousLiveliness, false, nil
	}

	if err = r.s.ds.Event().Update(ctx, provisioningEvents); err != nil {
		return provisioningEvents.Liveliness, true, err
	}
	return provisioningEvents.Liveliness, true, nil

}

func (r *machineRepository) setMachineWaitingFlag(ctx context.Context, machineUUID string, waiting bool) error {
	return retry.Do(
		func() error {
			m, err := r.s.ds.Machine().Get(ctx, machineUUID)
			if err != nil {
				return err
			}

			if m.Waiting == waiting {
				return nil
			}

			m.Waiting = waiting

			return r.s.ds.Machine().Update(ctx, m)
		},
		retry.Attempts(10),
		retry.MaxDelay(100*time.Millisecond),
		retry.LastErrorOnly(true),
	)
}

func (r *Store) MachineDeleteHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineDeletePayload](t.Payload())
	if err != nil {
		return err
	}

	// we remove the machine from all switches to be sure there are no leftovers from history machine movements.
	if err := r.Switch().AdditionalMethods().RemoveMachineFromSwitches(ctx, payload.UUID); err != nil {
		return err
	}

	if err := r.ds.Machine().Delete(ctx, &metal.Machine{ID: payload.UUID}); err != nil && !errorutil.IsNotFound(err) {
		return err
	}

	ec, err := r.ds.Event().Get(ctx, payload.UUID)
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}

	if ec != nil {
		if err := r.ds.Event().Delete(ctx, ec); err != nil {
			return err
		}
	}

	return nil
}

func (r *Store) MachineInstallationSucceededHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineInstallationSucceededPayload](t.Payload())
	if err != nil {
		return err
	}

	m, err := r.ds.Machine().Get(ctx, payload.UUID)
	if err != nil {
		return err
	}
	if m.Allocation == nil || m.Allocation.UUID != payload.AllocationUUID {
		return fmt.Errorf("%w machine %q because allocation changed", asynq.SkipRetry, payload.UUID)
	}

	if m.Allocation.ConsolePassword != payload.ConsolePassword {
		m.Allocation.ConsolePassword = payload.ConsolePassword

		if err := r.ds.Machine().Update(ctx, m); err != nil {
			return err
		}
	}

	if _, err := r.Switch().AdditionalMethods().SetVrfAtSwitches(ctx, m, payload.Vrf); err != nil {
		return err
	}
	_, err = r.UnscopedMachine().AdditionalMethods().MachineBMCCommand(ctx, m.ID, m.PartitionID, apiv2.MachineBMCCommand_MACHINE_BMC_COMMAND_MACHINE_CREATED, RunSync(false))
	if err != nil {
		return fmt.Errorf("unable to send machine bmc command to trigger boot to disk: %w", err)
	}
	r.log.Debug("machine was enslaved into vrf", "vrf", payload.Vrf, "machine", payload.UUID)
	return nil
}

func (r *Store) MachineRegisterHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineRegisterPayload](t.Payload())
	if err != nil {
		return err
	}

	m, err := r.ds.Machine().Get(ctx, payload.UUID)
	if err != nil {
		return err
	}

	ec, err := r.ds.Event().Get(ctx, m.ID)
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}
	if ec == nil {
		_, err = r.ds.Event().Create(ctx, &metal.ProvisioningEventContainer{
			ID: m.ID,
			Events: metal.ProvisioningEvents{
				{
					Event:   metal.ProvisioningEventAlive,
					Time:    time.Now(),
					Message: "machine registered",
				},
			},
		},
		)
		if err != nil {
			return err
		}
	}

	machine, err := r.UnscopedMachine().AdditionalMethods().convertToProto(ctx, m)
	if err != nil {
		return err
	}

	if err := r.Switch().AdditionalMethods().ConnectMachineWithSwitches(ctx, machine); err != nil {
		return err
	}

	// Rack and Room are calculated during previous call
	if m.RackID != machine.Rack || m.RoomID != machine.Room {
		m.RackID = machine.Rack
		m.RoomID = machine.Room
		if err := r.ds.Machine().Update(ctx, m); err != nil {
			return err
		}
	}

	r.log.Debug("machine was registered", "machine", payload.UUID)
	return nil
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

	// this task might be retried, e.g. when the bmc command did not complete in time.
	// in the meantime the machine might already have been allocated again, in this case
	// it must neither be rebooted nor taken out of the vrf of the new allocation.
	m, err := r.ds.Machine().Get(ctx, payload.UUID)
	if err != nil && !errorutil.IsNotFound(err) {
		return fmt.Errorf("unable to get machine: %w", err)
	}
	if m != nil && m.Allocation != nil && m.Allocation.UUID != payload.AllocationUUID {
		r.log.Info("machine was allocated again in the meantime, skipping switch reconfiguration and bmc command", "machine", payload.UUID, "allocation-uuid", m.Allocation.UUID)
		return nil
	}

	// the switch ports must be taken out of the tenant vrf before the machine is rebooted,
	// otherwise it can not pxe boot. this is the same order as in the metal-api.
	// TODO: the function signature is a bit unfortunate for the machine deletion because we do not have the full machine in the payload but only id and rack id is needed
	if _, err := r.Switch().AdditionalMethods().SetVrfAtSwitches(ctx, &metal.Machine{
		ID:     payload.UUID,
		RackID: payload.RackID,
	}, ""); err != nil {
		return fmt.Errorf("unable to set machine back into pxe boot vrf: %w", err)
	}

	r.log.Debug("machine decommission triggered switch reconfiguration")

	r.log.Debug("send bmc command to decommission machine")

	taskID, err := r.UnscopedMachine().AdditionalMethods().MachineBMCCommand(ctx, payload.UUID, payload.Partition, apiv2.MachineBMCCommand_MACHINE_BMC_COMMAND_MACHINE_DELETED)
	if err != nil {
		return fmt.Errorf("unable to send machine delete bmc command: %w", err)
	}

	if _, err := r.Task().WatchForTaskCompletion(ctx, nil, "default", taskID); err != nil {
		return fmt.Errorf("metal-bmc did not complete machine delete task: %w", err)
	}

	r.log.Debug("machine delete bmc command issued")

	return nil
}

func (r *Store) MachineBMCCommandHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.MachineBMCCommandPayload](t.Payload())
	if err != nil {
		return err
	}

	r.log.Info("machine bmc command handler", "machine", payload.UUID, "command", payload.Command)

	if err := r.queue.PushMachineCommand(ctx, payload.Partition, payload); err != nil {
		return err
	}

	select {
	case result := <-r.queue.WaitMachineCommandDone(ctx, payload.CommandID):
		r.log.Debug("machine bmc command handler done received", "result", result)
		if result.Error != nil {
			if _, writeErr := t.ResultWriter().Write([]byte(*result.Error)); writeErr != nil {
				r.log.Warn("machine bmc command handler could not command execution error to task result", "error", writeErr)
			}
			return errors.New(*result.Error)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *machineRepository) scopedMachineFilters(filter generic.EntityQuery) []generic.EntityQuery {
	var qs []generic.EntityQuery

	if r.scope != nil {
		qs = append(qs, queries.MachineProjectScoped(r.scope.projectID))
	}

	if filter != nil {
		qs = append(qs, filter)
	}

	return qs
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
