package queries_test

import (
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/filters"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/stretchr/testify/require"
)

var (
	m1 = &metal.Machine{
		ID: "m1", Name: "m1",
		Allocation: &metal.MachineAllocation{
			Creator:     "",
			Created:     time.Time{},
			Name:        "shoot-worker-1",
			Description: "",
			Project:     "p1",
			ImageID:     "debian-12",
			FilesystemLayout: &metal.FilesystemLayout{
				ID:             "c1-medium-fsl",
				Filesystems:    []metal.Filesystem{},
				Disks:          []metal.Disk{},
				Raid:           []metal.Raid{},
				VolumeGroups:   []metal.VolumeGroup{},
				LogicalVolumes: metal.LogicalVolumes{},
				Constraints: metal.FilesystemLayoutConstraints{
					Sizes:  []string{},
					Images: map[string]string{},
				},
			},
			MachineNetworks: []*metal.MachineNetwork{},
			Hostname:        "shoot-worker-1",
			SSHPubKeys:      []string{},
			UserData:        "",
			ConsolePassword: "",
			Succeeded:       true,
			Role:            metal.RoleMachine,
			UUID:            "alloc-m1",
			FirewallRules: &metal.FirewallRules{
				Egress:  []metal.EgressRule{},
				Ingress: []metal.IngressRule{},
			},
			DNSServers: metal.DNSServers{},
			NTPServers: metal.NTPServers{},
			Labels: map[string]string{
				"color": "red",
			},
		},
		PartitionID:  "p1",
		SizeID:       "c1-medium",
		RackID:       "rack-1",
		RoomID:       "room-1",
		Waiting:      false,
		PreAllocated: false,
		Hardware: metal.MachineHardware{
			Memory:    0,
			Nics:      metal.Nics{},
			Disks:     []metal.BlockDevice{},
			MetalCPUs: []metal.MetalCPU{},
			MetalGPUs: []metal.MetalGPU{},
		},
		State:    metal.MachineState{},
		LEDState: metal.ChassisIdentifyLEDState{},
		Tags:     []string{"color=red"},
		IPMI: metal.IPMI{
			Address:       "",
			MacAddress:    "",
			User:          "",
			Password:      "",
			Interface:     "",
			Fru:           metal.Fru{},
			BMCVersion:    "",
			PowerState:    "",
			PowerMetric:   &metal.PowerMetric{},
			PowerSupplies: metal.PowerSupplies{},
			LastUpdated:   time.Time{},
		},
		BIOS: metal.BIOS{},
	}
	m2 = &metal.Machine{
		ID: "m2", Name: "m2",
		Allocation: &metal.MachineAllocation{
			Creator:     "",
			Created:     time.Time{},
			Name:        "shoot-fw-m2",
			Description: "",
			Project:     "p2",
			ImageID:     "firewall-ubuntu-3",
			FilesystemLayout: &metal.FilesystemLayout{
				ID:             "n1-medium-fsl",
				Filesystems:    []metal.Filesystem{},
				Disks:          []metal.Disk{},
				Raid:           []metal.Raid{},
				VolumeGroups:   []metal.VolumeGroup{},
				LogicalVolumes: metal.LogicalVolumes{},
				Constraints: metal.FilesystemLayoutConstraints{
					Sizes:  []string{},
					Images: map[string]string{},
				},
			},
			MachineNetworks: []*metal.MachineNetwork{
				{
					NetworkID:           "internet",
					Prefixes:            []string{"1.2.3.0/24", "2.3.4.0/24"},
					IPs:                 []string{"1.2.3.4", "2.3.4.5"},
					DestinationPrefixes: []string{"0.0.0.0/0"},
					Vrf:                 104009,
					ASN:                 4009,
				},
			},
			Hostname:        "shoot-fw-m2",
			SSHPubKeys:      []string{},
			UserData:        "",
			ConsolePassword: "",
			Succeeded:       true,
			Role:            metal.RoleFirewall,
			VPN:             &metal.MachineVPN{ControlPlaneAddress: "https://headscale.metal-stack.io", IPs: []string{}},
			UUID:            "alloc-m2",
			FirewallRules: &metal.FirewallRules{
				Egress:  []metal.EgressRule{},
				Ingress: []metal.IngressRule{},
			},
			DNSServers: metal.DNSServers{},
			NTPServers: metal.NTPServers{},
		},
		PartitionID:  "p2",
		SizeID:       "n1-medium",
		RackID:       "rack-2",
		Waiting:      false,
		PreAllocated: false,
		Hardware: metal.MachineHardware{
			Memory:    0,
			Nics:      metal.Nics{},
			Disks:     []metal.BlockDevice{},
			MetalCPUs: []metal.MetalCPU{},
			MetalGPUs: []metal.MetalGPU{},
		},
		State:    metal.MachineState{},
		LEDState: metal.ChassisIdentifyLEDState{},
		Tags:     []string{"size=medium"},
		IPMI: metal.IPMI{
			Address:       "",
			MacAddress:    "",
			User:          "",
			Password:      "",
			Interface:     "",
			Fru:           metal.Fru{},
			BMCVersion:    "",
			PowerState:    "",
			PowerMetric:   &metal.PowerMetric{},
			PowerSupplies: metal.PowerSupplies{},
			LastUpdated:   time.Time{},
		},
		BIOS: metal.BIOS{},
	}
	m3 = &metal.Machine{
		ID: "m3", Name: "m3",
		Allocation: &metal.MachineAllocation{
			Creator:     "",
			Created:     time.Time{},
			Name:        "",
			Description: "",
			Project:     "",
			ImageID:     "",
			FilesystemLayout: &metal.FilesystemLayout{
				ID:             "c1-large-fsl",
				Filesystems:    []metal.Filesystem{},
				Disks:          []metal.Disk{},
				Raid:           []metal.Raid{},
				VolumeGroups:   []metal.VolumeGroup{},
				LogicalVolumes: metal.LogicalVolumes{},
				Constraints: metal.FilesystemLayoutConstraints{
					Sizes:  []string{},
					Images: map[string]string{},
				},
			},
			MachineNetworks: []*metal.MachineNetwork{},
			Hostname:        "",
			SSHPubKeys:      []string{},
			UserData:        "",
			ConsolePassword: "",
			Succeeded:       false,
			Role:            "",
			UUID:            "",
			FirewallRules: &metal.FirewallRules{
				Egress:  []metal.EgressRule{},
				Ingress: []metal.IngressRule{},
			},
			DNSServers: metal.DNSServers{},
			NTPServers: metal.NTPServers{},
		},
		PartitionID:  "",
		SizeID:       "c1-large-x86",
		RackID:       "",
		Waiting:      false,
		PreAllocated: false,
		Hardware: metal.MachineHardware{
			Memory: 2048,
			Nics: metal.Nics{
				{
					MacAddress: "aa:bb",
					Name:       "eth0",
					Vrf:        "vrf104009",
					Neighbors: metal.Nics{
						{
							MacAddress: "cc:dd",
							Name:       "swp1",
							Vrf:        "vrf104009",
							Neighbors:  metal.Nics{},
						},
					},
				},
			},
			Disks: []metal.BlockDevice{
				{
					Name: "/dev/sda",
					Size: 4096,
				},
			},
			MetalCPUs: []metal.MetalCPU{
				{Cores: 4},
				{Cores: 6},
			},
			MetalGPUs: []metal.MetalGPU{},
		},
		State: metal.MachineState{
			Value: metal.LockedState,
		},
		LEDState: metal.ChassisIdentifyLEDState{},
		Tags:     []string{},
		IPMI: metal.IPMI{
			Address:    "192.168.0.1",
			MacAddress: "ee:ff",
			User:       "admin",
			Password:   "",
			Interface:  "eth1",
			Fru: metal.Fru{
				ChassisPartNumber:   "chass-1",
				ChassisPartSerial:   "chass-serial-1",
				BoardMfg:            "board-mfg-1",
				BoardMfgSerial:      "board-serial-1",
				BoardPartNumber:     "board-1",
				ProductManufacturer: "vendor-a",
				ProductPartNumber:   "vendor-a-1",
				ProductSerial:       "vendor-serial-1",
			},
			BMCVersion:    "",
			PowerState:    "",
			PowerMetric:   &metal.PowerMetric{},
			PowerSupplies: metal.PowerSupplies{},
			LastUpdated:   time.Time{},
		},
		BIOS: metal.BIOS{},
	}
	m4 = &metal.Machine{
		ID: "m4", Name: "m4",
		PartitionID:  "partition-1",
		SizeID:       "c1-xlarge",
		State:        metal.MachineState{Value: metal.AvailableState},
		Waiting:      true,
		PreAllocated: false,
		Hardware: metal.MachineHardware{
			Memory:    0,
			Nics:      metal.Nics{},
			Disks:     []metal.BlockDevice{},
			MetalCPUs: []metal.MetalCPU{},
			MetalGPUs: []metal.MetalGPU{},
		},
		Tags: []string{},
		IPMI: metal.IPMI{
			PowerSupplies: metal.PowerSupplies{},
		},
	}
	machines = []*metal.Machine{m1, m2, m3, m4}
)

func TestMachineByIDs(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ds, _, rethinkCloser := test.StartRethink(t, log)
	defer func() {
		rethinkCloser()
	}()

	ctx := t.Context()

	for _, m := range machines {
		createdMachine, err := ds.Machine().Create(ctx, m)
		require.NoError(t, err)
		require.NotNil(t, createdMachine)
	}

	tests := []struct {
		name string
		ids  []string
		want []*metal.Machine
	}{
		{name: "no ids matches nothing", ids: nil, want: nil},
		{name: "single id", ids: []string{m1.ID}, want: []*metal.Machine{m1}},
		{name: "multiple ids", ids: []string{m1.ID, m3.ID}, want: []*metal.Machine{m1, m3}},
		{name: "all ids", ids: []string{m1.ID, m2.ID, m3.ID, m4.ID}, want: machines},
		{name: "duplicate ids are collapsed", ids: []string{m2.ID, m2.ID}, want: []*metal.Machine{m2}},
		{name: "unknown id yields nothing", ids: []string{"unknown"}, want: nil},
		{name: "mix of known and unknown", ids: []string{m4.ID, "unknown"}, want: []*metal.Machine{m4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ds.Machine().List(ctx, filters.MachineByIDs(tt.ids...)...)
			require.NoError(t, err)

			slices.SortFunc(got, func(a, b *metal.Machine) int {
				return strings.Compare(a.ID, b.ID)
			})

			if diff := cmp.Diff(
				tt.want, got,
				cmpopts.EquateEmpty(),
				cmpopts.IgnoreFields(
					metal.Machine{}, "Created", "Changed",
				),
			); diff != "" {
				t.Errorf("MachineByIDs() = %v, want %v\ndiff: %s", got, tt.want, diff)
			}
		})
	}
}

func TestMachineFilter(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ds, _, rethinkCloser := test.StartRethink(t, log)
	defer func() {
		rethinkCloser()
	}()

	ctx := t.Context()

	for _, m := range machines {
		createdMachine, err := ds.Machine().Create(ctx, m)
		require.NoError(t, err)
		require.NotNil(t, createdMachine)
		require.Equal(t, m.ID, createdMachine.ID)
	}

	tests := []struct {
		name string
		rq   *apiv2.MachineQuery
		want []*metal.Machine
	}{
		{
			name: "empty request returns unfiltered",
			rq:   nil,
			want: []*metal.Machine{m1, m2, m3, m4},
		},
		{
			name: "by id",
			rq:   &apiv2.MachineQuery{Uuid: &m1.ID},
			want: []*metal.Machine{m1},
		},
		{
			name: "by id 2",
			rq:   &apiv2.MachineQuery{Uuid: &m2.ID},
			want: []*metal.Machine{m2},
		},
		{
			name: "by allocation uuid 1",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Uuid: new("alloc-m1")}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by name",
			rq:   &apiv2.MachineQuery{Name: &m1.Name},
			want: []*metal.Machine{m1},
		},
		{
			name: "by label",
			rq:   &apiv2.MachineQuery{Labels: &apiv2.Labels{Labels: map[string]string{"color": "red"}}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by label 2",
			rq:   &apiv2.MachineQuery{Labels: &apiv2.Labels{Labels: map[string]string{"size": "medium"}}},
			want: []*metal.Machine{m2},
		},

		{
			name: "by partition",
			rq:   &apiv2.MachineQuery{Partition: &m1.PartitionID},
			want: []*metal.Machine{m1},
		},
		{
			name: "by size",
			rq:   &apiv2.MachineQuery{Size: new("n1-medium")},
			want: []*metal.Machine{m2},
		},
		{
			name: "by rack",
			rq:   &apiv2.MachineQuery{Rack: new("rack-2")},
			want: []*metal.Machine{m2},
		},
		{
			name: "by room",
			rq:   &apiv2.MachineQuery{Room: new("room-1")},
			want: []*metal.Machine{m1},
		},
		{
			name: "by state",
			rq:   &apiv2.MachineQuery{State: apiv2.MachineState_MACHINE_STATE_LOCKED.Enum()},
			want: []*metal.Machine{m3},
		},
		// Allocation Queries
		{
			name: "by allocation name",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Name: new("shoot-worker-1")}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation hostname",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Hostname: new("shoot-worker-1")}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation project",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Project: new("p1")}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation role machine",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{AllocationType: apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_MACHINE.Enum()}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation role firewall",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{AllocationType: apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_FIREWALL.Enum()}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by allocation image",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Image: new("debian-12")}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation fsl",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{FilesystemLayout: new("n1-medium-fsl")}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by allocation labels",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Labels: &apiv2.Labels{Labels: map[string]string{"color": "red"}}}},
			want: []*metal.Machine{m1},
		},
		{
			name: "by allocation vpn",
			rq:   &apiv2.MachineQuery{Allocation: &apiv2.MachineAllocationQuery{Vpn: &apiv2.MachineVPN{}}},
			want: []*metal.Machine{m2},
		},
		// Network Queries
		{
			name: "by network id",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{Networks: []string{"internet"}}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by network prefixes",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{Prefixes: []string{"1.2.3.0/24"}}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by network destinationprefixes",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{DestinationPrefixes: []string{"0.0.0.0/0"}}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by network ips",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{Ips: []string{"1.2.3.4"}}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by network vrf",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{Vrfs: []uint64{104009}}},
			want: []*metal.Machine{m2},
		},
		{
			name: "by network asn",
			rq:   &apiv2.MachineQuery{Network: &apiv2.MachineNetworkQuery{Asns: []uint32{4009}}},
			want: []*metal.Machine{m2},
		},

		// Hardware Queries
		{
			name: "by hardware memory",
			rq:   &apiv2.MachineQuery{Hardware: &apiv2.MachineHardwareQuery{Memory: new(uint64(2048))}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by hardware cpus",
			rq:   &apiv2.MachineQuery{Hardware: &apiv2.MachineHardwareQuery{CpuCores: new(uint32(10))}},
			want: []*metal.Machine{m3},
		},

		// Nic Queries
		{
			name: "by nic mac",
			rq:   &apiv2.MachineQuery{Nic: &apiv2.MachineNicQuery{Macs: []string{"aa:bb"}}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by nic name",
			rq:   &apiv2.MachineQuery{Nic: &apiv2.MachineNicQuery{Names: []string{"eth0"}}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by nic neighbor mac",
			rq:   &apiv2.MachineQuery{Nic: &apiv2.MachineNicQuery{NeighborMacs: []string{"cc:dd"}}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by nic neighbor name",
			rq:   &apiv2.MachineQuery{Nic: &apiv2.MachineNicQuery{NeighborNames: []string{"swp1"}}},
			want: []*metal.Machine{m3},
		},

		// Disk Queries
		{
			name: "by disk name",
			rq:   &apiv2.MachineQuery{Disk: &apiv2.MachineDiskQuery{Names: []string{"/dev/sda"}}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by disk size",
			rq:   &apiv2.MachineQuery{Disk: &apiv2.MachineDiskQuery{Sizes: []uint64{4096}}},
			want: []*metal.Machine{m3},
		},

		// IPMI Queries
		{
			name: "by ipmi address",
			rq:   &apiv2.MachineQuery{Bmc: &apiv2.MachineBMCQuery{Address: new("192.168.0.1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by ipmi mac",
			rq:   &apiv2.MachineQuery{Bmc: &apiv2.MachineBMCQuery{Mac: new("ee:ff")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by ipmi user",
			rq:   &apiv2.MachineQuery{Bmc: &apiv2.MachineBMCQuery{User: new("admin")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by ipmi interface",
			rq:   &apiv2.MachineQuery{Bmc: &apiv2.MachineBMCQuery{Interface: new("eth1")}},
			want: []*metal.Machine{m3},
		},

		// FRU Queries
		{
			name: "by fru chassispartnumber",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{ChassisPartNumber: new("chass-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru chassispartserial",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{ChassisPartSerial: new("chass-serial-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru boardmfg",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{BoardMfg: new("board-mfg-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru boardserial",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{BoardSerial: new("board-serial-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru boardpartnumber",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{BoardPartNumber: new("board-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru productmanufacturer",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{ProductManufacturer: new("vendor-a")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru productpartnumber",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{ProductPartNumber: new("vendor-a-1")}},
			want: []*metal.Machine{m3},
		},
		{
			name: "by fru productserial",
			rq:   &apiv2.MachineQuery{Fru: &apiv2.MachineFRUQuery{ProductSerial: new("vendor-serial-1")}},
			want: []*metal.Machine{m3},
		},
		// Machines without allocation, query from machine-create
		{
			name: "find a waiting machine not allocated nor preallocate and available",
			rq: &apiv2.MachineQuery{
				Partition:    new("partition-1"),
				Size:         new("c1-xlarge"),
				State:        apiv2.MachineState_MACHINE_STATE_AVAILABLE.Enum(),
				Waiting:      new(true),
				Preallocated: new(false),
				NotAllocated: new(true),
			},
			want: []*metal.Machine{m4},
		},
		{
			name: "find a not allocated machine",
			rq: &apiv2.MachineQuery{
				NotAllocated: new(true),
			},
			want: []*metal.Machine{m4},
		},
		{
			name: "find allocated machine",
			rq: &apiv2.MachineQuery{
				Allocation: &apiv2.MachineAllocationQuery{},
			},
			want: []*metal.Machine{m1, m2, m3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ds.Machine().List(ctx, filters.MachineQuery(tt.rq)...)
			require.NoError(t, err)

			slices.SortFunc(got, func(a, b *metal.Machine) int {
				return strings.Compare(a.ID, b.ID)
			})

			if diff := cmp.Diff(
				tt.want, got,
				cmpopts.IgnoreFields(
					metal.Machine{}, "Created", "Changed",
				),
			); diff != "" {
				t.Errorf("machineServiceServer.List() = %v, want %vņdiff: %s", got, tt.want, diff)
			}

		})
	}
}

func TestProjectFirewallsFilter(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ds, _, rethinkCloser := test.StartRethink(t, log)
	defer rethinkCloser()

	ctx := t.Context()

	for _, m := range []*metal.Machine{
		{ID: "fw-p1-a", Allocation: &metal.MachineAllocation{Project: "p1", Role: metal.RoleFirewall}},
		{ID: "fw-p2-a", Allocation: &metal.MachineAllocation{Project: "p2", Role: metal.RoleFirewall}},
		{ID: "fw-p1-b", Allocation: &metal.MachineAllocation{Project: "p1", Role: metal.RoleFirewall}},
		{ID: "m-p1-a", Allocation: &metal.MachineAllocation{Project: "p1", Role: metal.RoleMachine}},
		{ID: "free-a"},
	} {
		_, err := ds.Machine().Create(ctx, m)
		require.NoError(t, err)
	}

	tests := []struct {
		name     string
		projects []string
		want     []string
	}{
		{
			name:     "no project",
			projects: nil,
			want:     nil,
		},
		{
			name:     "empty project",
			projects: []string{},
			want:     nil,
		},
		{
			name:     "one project",
			projects: []string{"p1"},
			want:     []string{"fw-p1-a", "fw-p1-b"},
		},
		{
			name:     "many projects",
			projects: []string{"p1", "p2"},
			want:     []string{"fw-p1-a", "fw-p1-b", "fw-p2-a"},
		},
		{
			name:     "unknown project",
			projects: []string{"p3"},
			want:     nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms, err := ds.Machine().List(ctx, filters.MachineProjectFirewalls(tt.projects)...)
			require.NoError(t, err)

			var got []string
			for _, m := range ms {
				got = append(got, m.ID)
			}
			slices.Sort(got)

			require.Equal(t, tt.want, got)
		})
	}
}
