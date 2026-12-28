package repository

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/tag"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/samber/lo"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func Test_updateNicNames(t *testing.T) {
	tests := []struct {
		name string
		old  metal.Nics
		new  metal.Nics
		want metal.Nics
	}{
		{
			name: "new nics just get added",
			old: metal.Nics{
				{
					Identifier: "Eth1/1",
					Name:       "Ethernet0",
				},
			},
			new: metal.Nics{
				{
					Identifier: "Eth1/2",
					Name:       "Ethernet1",
				},
			},
			want: metal.Nics{
				{
					Identifier: "Eth1/2",
					Name:       "Ethernet1",
				},
			},
		},
		{
			name: "existing nics can only be renamed",
			old: metal.Nics{
				{
					Identifier: "Eth1/1",
					Name:       "Ethernet0",
					Vrf:        "Vrf100",
				},
			},
			new: metal.Nics{
				{
					Identifier: "Eth1/1",
					Name:       "Ethernet2",
				},
				{
					Identifier: "Eth1/2",
					Name:       "Ethernet1",
				},
			},
			want: metal.Nics{
				{
					Identifier: "Eth1/1",
					Name:       "Ethernet2",
					Vrf:        "Vrf100",
				},
				{
					Identifier: "Eth1/2",
					Name:       "Ethernet1",
				},
			},
		},
		{
			name: "existing nic with empty identifier keeps its vrf when the report provides the mac as identifier",
			old: metal.Nics{
				{
					Identifier: "",
					Name:       "Ethernet0",
					Vrf:        "Vrf100",
				},
			},
			new: metal.Nics{
				{
					Identifier: "aa:bb:cc:dd:ee:ff",
					Name:       "Ethernet0",
				},
			},
			want: metal.Nics{
				{
					Identifier: "aa:bb:cc:dd:ee:ff",
					Name:       "Ethernet0",
					Vrf:        "Vrf100",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := updateNicNames(tt.old, tt.new)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("updateNics() diff = %s", diff)
			}
		})
	}
}

func Test_makeBGPFilterFirewall(t *testing.T) {
	tests := []struct {
		name            string
		machineNetworks []*metal.MachineNetwork
		want            *apiv2.BGPFilter
		wantErr         bool
	}{
		{
			name:    "machine networks empty",
			want:    &apiv2.BGPFilter{},
			wantErr: false,
		},
		{
			name: "add cidrs and vnis",
			machineNetworks: []*metal.MachineNetwork{
				{
					Underlay: true,
					Vrf:      100,
					IPs:      []string{"1.1.1.1", "2.2.2.2"},
				},
				{
					Vrf: 200,
					IPs: []string{"3.3.3.3", "4.4.4.4"},
				},
				{
					Vrf: 0,
					IPs: []string{"5.5.5.5", "6.6.6.6"},
				},
			},
			want: &apiv2.BGPFilter{
				Cidrs: []string{"1.1.1.1/32", "2.2.2.2/32"},
				Vnis:  []string{"200"},
			},
			wantErr: false,
		},
		{
			name: "error",
			machineNetworks: []*metal.MachineNetwork{
				{
					Underlay: true,
					IPs:      []string{"1.1.1.1", "2.2.2"},
				},
			},
			want:    nil,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := makeBGPFilterFirewall(tt.machineNetworks)
			if (err != nil) != tt.wantErr {
				t.Errorf("makeBGPFilterFirewall() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("makeBGPFilterFirewall() diff = %s", diff)
			}
		})
	}
}

func Test_makeBGPFilterMachine(t *testing.T) {
	tests := []struct {
		name      string
		m         *metal.Machine
		networks  metal.NetworkMap
		ips       metal.IPsMap
		firewalls map[string]*metal.Machine
		want      *apiv2.BGPFilter
		wantErr   error
	}{
		{
			name:     "no allocation",
			m:        &metal.Machine{},
			networks: metal.NetworkMap{},
			ips:      metal.IPsMap{},
			want:     &apiv2.BGPFilter{},
			wantErr:  nil,
		},
		{
			name: "add cidrs, skip firewall ips",
			m: &metal.Machine{
				Allocation: &metal.MachineAllocation{
					MachineNetworks: []*metal.MachineNetwork{
						{
							NetworkID:   "private-1",
							NetworkType: metal.NetworkTypeChild,
						},
						{
							NetworkID:   "external",
							NetworkType: metal.NetworkTypeExternal,
						},
					},
					Project: "project-a",
				},
			},
			firewalls: map[string]*metal.Machine{
				"fw1": {
					Base: metal.Base{
						ID: "fw1",
					},
				},
			},
			networks: metal.NetworkMap{
				"private-1": &metal.Network{
					ParentNetworkID: "private",
					NetworkType:     metal.NetworkTypeChild,
					Prefixes: metal.Prefixes{
						{
							IP:     "1.1.2.0",
							Length: "24",
						},
					},
				},
				"private": &metal.Network{
					AdditionalAnnouncableCIDRs: []string{"2.2.2.0/30"},
					NetworkType:                metal.NetworkTypeSuper,
				},
				"external": &metal.Network{
					NetworkType: metal.NetworkTypeExternal,
					Prefixes: metal.Prefixes{
						{
							IP:     "1.1.1.0",
							Length: "24",
						},
						{
							IP:     "3.3.3.0",
							Length: "24",
						},
					},
				},
				"private-2": &metal.Network{
					NetworkType: metal.NetworkTypeChildShared,
					Prefixes: metal.Prefixes{
						{
							IP:     "4.4.4.0",
							Length: "24",
						},
					},
				},
			},
			ips: metal.IPsMap{
				"project-a": metal.IPs{
					{
						IPAddress: "1.1.1.1",
						NetworkID: "external",
					},
					{
						IPAddress: "1.1.2.1",
						NetworkID: "private-1",
					},
					{
						IPAddress: "3.3.3.3",
						Tags:      []string{metal.IpTag(tag.MachineID, "fw1")},
						NetworkID: "external",
					},
					{
						IPAddress: "4.4.4.4",
						NetworkID: "private-2",
					},
				},
				"project-b": metal.IPs{
					{
						IPAddress: "6.6.6.6",
					},
				},
			},
			want: &apiv2.BGPFilter{
				Cidrs: []string{"1.1.1.1/32", "1.1.2.0/24", "2.2.2.0/30"},
				Vnis:  []string{},
			},
			wantErr: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := makeBGPFilterMachine(tt.m, tt.firewalls, tt.networks, tt.ips)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ErrorStringComparer()); diff != "" {
				t.Errorf("makeBGPFilterMachine() error diff = %s", diff)
				return
			}
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("makeBGPFilterMachine() diff = %s", diff)
			}
		})
	}
}

func Test_compactCidrs(t *testing.T) {
	tests := []struct {
		name    string
		cidrs   []string
		want    []string
		wantErr bool
	}{
		{
			name:    "error",
			cidrs:   []string{"1.1.1.1", "2.2.2.2/34"},
			want:    nil,
			wantErr: true,
		},
		{
			name:    "compact cidrs",
			cidrs:   []string{"1.1.1.1/32", "1.1.1.0/30", "2.2.2.0/24", "2.2.1.0/16"},
			want:    []string{"1.1.1.0/30", "2.2.0.0/16"},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := compactCidrs(tt.cidrs)
			if (err != nil) != tt.wantErr {
				t.Errorf("compactCidrs() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("compactCidrs() diff = %s", diff)
			}
		})
	}
}

func Test_ipWithMask(t *testing.T) {
	tests := []struct {
		name    string
		ip      string
		want    string
		wantErr bool
	}{
		{
			name:    "valid ipv4 address",
			ip:      "1.1.1.1",
			want:    "1.1.1.1/32",
			wantErr: false,
		},
		{
			name:    "valid ipv6 address",
			ip:      "::1",
			want:    "::1/128",
			wantErr: false,
		},
		{
			name:    "invalid address",
			ip:      "1.1.1",
			want:    "",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ipWithMask(tt.ip)
			if (err != nil) != tt.wantErr {
				t.Errorf("ipWithMask() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("ipWithMask() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_convertMachineConnections(t *testing.T) {
	tests := []struct {
		name               string
		machineConnections metal.ConnectionMap
		nics               []*apiv2.SwitchNic
		want               []*apiv2.MachineConnection
		wantErr            error
	}{
		{
			name: "ignore malformed empty connections",
			machineConnections: metal.ConnectionMap{
				"machine01": metal.Connections{},
			},
			nics: []*apiv2.SwitchNic{
				{
					Name: "Ethernet0",
				},
			},
			want: []*apiv2.MachineConnection{},
		},
		{
			name: "convert connections",
			machineConnections: metal.ConnectionMap{
				"machine01": metal.Connections{
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet0",
						},
					},
				},
				"machine02": metal.Connections{
					{
						MachineID: "machine02",
						Nic: metal.Nic{
							Name: "Ethernet1",
						},
					},
				},
			},
			nics: []*apiv2.SwitchNic{
				{
					Name: "Ethernet0",
				},
				{
					Name: "Ethernet1",
				},
			},
			want: []*apiv2.MachineConnection{
				{
					MachineId: "machine01",
					Nic: &apiv2.SwitchNic{
						Name: "Ethernet0",
					},
				},
				{
					MachineId: "machine02",
					Nic: &apiv2.SwitchNic{
						Name: "Ethernet1",
					},
				},
			},
		},
		{
			name: "convert connections with a machine connected multiple times",
			machineConnections: metal.ConnectionMap{
				"machine01": metal.Connections{
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet0",
						},
					},
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet1",
						},
					},
				},
			},
			nics: []*apiv2.SwitchNic{
				{
					Name: "Ethernet0",
				},
				{
					Name: "Ethernet1",
				},
			},
			want: []*apiv2.MachineConnection{
				{
					MachineId: "machine01",
					Nic: &apiv2.SwitchNic{
						Name: "Ethernet0",
					},
				},
				{
					MachineId: "machine01",
					Nic: &apiv2.SwitchNic{
						Name: "Ethernet1",
					},
				},
			},
		},
		{
			name: "connected nics not found",
			machineConnections: metal.ConnectionMap{
				"machine01": metal.Connections{
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet0",
						},
					},
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet1",
						},
					},
					{
						MachineID: "machine01",
						Nic: metal.Nic{
							Name: "Ethernet2",
						},
					},
				},
			},
			nics: []*apiv2.SwitchNic{
				{
					Name: "Ethernet0",
				},
			},
			want:    nil,
			wantErr: errorutil.InvalidArgument("nics [Ethernet1 Ethernet2] could not be found but are connected to machines"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := convertMachineConnections(tt.machineConnections, tt.nics)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ErrorStringComparer()); diff != "" {
				t.Errorf("convertMachineConnections() error diff = %s", diff)
			}

			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("convertMachineConnections() diff = %s", diff)
			}
		})
	}
}

func Test_isFirewallIP(t *testing.T) {
	tests := []struct {
		name     string
		ip       string
		machines []*metal.Machine
		want     bool
	}{
		{
			name: "no firewalls",
			ip:   "2.2.2.2",
			machines: []*metal.Machine{
				{
					Allocation: &metal.MachineAllocation{
						MachineNetworks: []*metal.MachineNetwork{
							{
								IPs: []string{"2.2.2.2"},
							},
						},
						Role: metal.RoleMachine,
					},
				},
				{
					Allocation: nil,
				},
			},
			want: false,
		},
		{
			name: "firewall includes ip",
			ip:   "2.2.2.2",
			machines: []*metal.Machine{
				{
					Allocation: &metal.MachineAllocation{
						MachineNetworks: []*metal.MachineNetwork{
							{
								IPs: []string{"2.2.2.2"},
							},
						},
						Role: metal.RoleFirewall,
					},
				},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isFirewallIP(tt.ip, tt.machines); got != tt.want {
				t.Errorf("checkIfFirewallIP() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestToMetalNics(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name       string
		switchNics []*apiv2.SwitchNic
		hostname   string
		want       metal.Nics
		wantErr    bool
	}{
		{
			name:       "empty nics",
			switchNics: nil,
			want:       nil,
			wantErr:    false,
		},
		{
			name: "bgp state unknown",
			switchNics: []*apiv2.SwitchNic{
				{
					BgpPortState: &apiv2.SwitchBGPPortState{
						BgpState: apiv2.BGPState_BGP_STATE_UNSPECIFIED,
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "port desired state invalid",
			switchNics: []*apiv2.SwitchNic{
				{
					State: &apiv2.NicState{
						Desired: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNSPECIFIED.Enum(),
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "port actual state invalid",
			switchNics: []*apiv2.SwitchNic{
				{
					State: &apiv2.NicState{
						Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNSPECIFIED,
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "successfully convert",
			switchNics: []*apiv2.SwitchNic{
				{
					Name:       "Ethernet0",
					Identifier: "Eth1/1",
					State: &apiv2.NicState{
						Desired: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP.Enum(),
						Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN,
					},
				},
				{
					Name:       "Ethernet1",
					Identifier: "Eth1/2",
					Vrf:        new("Vrf100"),
					State: &apiv2.NicState{
						Desired: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP.Enum(),
						Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
					},
					BgpPortState: &apiv2.SwitchBGPPortState{
						Neighbor:              new("lan0"),
						PeerGroup:             "external",
						VrfName:               "Vrf200",
						BgpState:              apiv2.BGPState_BGP_STATE_ESTABLISHED,
						BgpTimerUpEstablished: timestamppb.New(now.Add(time.Hour)),
						SentPrefixCounter:     200,
						AcceptedPrefixCounter: 1,
					},
				},
			},
			want: metal.Nics{
				{
					Name:       "Ethernet0",
					Identifier: "Eth1/1",
					State: &metal.NicState{
						Desired: new(metal.SwitchPortStatusUp),
						Actual:  metal.SwitchPortStatusDown,
					},
				},
				{
					Name:       "Ethernet1",
					Identifier: "Eth1/2",
					Vrf:        "Vrf100",
					State: &metal.NicState{
						Desired: new(metal.SwitchPortStatusUp),
						Actual:  metal.SwitchPortStatusUp,
					},
					BGPPortState: &metal.SwitchBGPPortState{
						Neighbor:              "lan0",
						PeerGroup:             "external",
						VrfName:               "Vrf200",
						BgpState:              metal.BGPStateEstablished,
						BgpTimerUpEstablished: uint64(now.Add(time.Hour).Unix()),
						SentPrefixCounter:     200,
						AcceptedPrefixCounter: 1,
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := toMetalNics(tt.switchNics, tt.hostname)
			if (err != nil) != tt.wantErr {
				t.Errorf("ToMetalNics() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ToMetalNics() diff = %s", diff)
			}
		})
	}
}

func TestToMachineConnections(t *testing.T) {
	tests := []struct {
		name        string
		connections []*apiv2.MachineConnection
		hostname    string
		want        metal.ConnectionMap
		wantErr     bool
	}{
		{
			name: "connections without multiple occurrences of the same machine",
			connections: []*apiv2.MachineConnection{
				{
					MachineId: "machine-a",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/1",
					},
				},
				{
					MachineId: "machine-b",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/2",
					},
				},
			},
			want: metal.ConnectionMap{
				"machine-a": {
					{
						Nic: metal.Nic{
							Identifier: "Eth1/1",
						},
						MachineID: "machine-a",
					},
				},
				"machine-b": {
					{
						Nic: metal.Nic{
							Identifier: "Eth1/2",
						},
						MachineID: "machine-b",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "connections with multiple occurrences of the same machine",
			connections: []*apiv2.MachineConnection{
				{
					MachineId: "machine-a",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/1",
					},
				},
				{
					MachineId: "machine-b",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/2",
					},
				},
				{
					MachineId: "machine-b",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/3",
					},
				},
			},
			want: metal.ConnectionMap{
				"machine-a": {
					{
						Nic: metal.Nic{
							Identifier: "Eth1/1",
						},
						MachineID: "machine-a",
					},
				},
				"machine-b": {
					{
						Nic: metal.Nic{
							Identifier: "Eth1/2",
						},
						MachineID: "machine-b",
					},
					{
						Nic: metal.Nic{
							Identifier: "Eth1/3",
						},
						MachineID: "machine-b",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "cannot connect multiple machines to the same nic",
			connections: []*apiv2.MachineConnection{
				{
					MachineId: "machine-a",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/1",
					},
				},
				{
					MachineId: "machine-b",
					Nic: &apiv2.SwitchNic{
						Identifier: "Eth1/1",
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := toMachineConnections(tt.connections, tt.hostname)
			if (err != nil) != tt.wantErr {
				t.Errorf("ToMachineConnections() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ToMachineConnections() diff = %s", diff)
			}
		})
	}
}

func TestGetNewNicState(t *testing.T) {
	tests := []struct {
		name        string
		current     *apiv2.NicState
		status      apiv2.SwitchPortStatus
		want        *apiv2.NicState
		wantChanged bool
	}{
		{
			name:    "current is nil",
			current: nil,
			status:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			want: &apiv2.NicState{
				Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			wantChanged: true,
		},
		{
			name: "state unchanged and matches desired",
			current: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			status: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			want: &apiv2.NicState{
				Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			wantChanged: true,
		},
		{
			name: "state unchanged and does not match desired",
			current: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			status: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			want: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			wantChanged: false,
		},
		{
			name: "state changed and desired empty",
			current: &apiv2.NicState{
				Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			status: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNKNOWN,
			want: &apiv2.NicState{
				Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNKNOWN,
			},
			wantChanged: true,
		},
		{
			name: "state changed and does not match desired",
			current: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN,
			},
			status: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNKNOWN,
			want: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UNKNOWN,
			},
			wantChanged: true,
		},
		{
			name: "state changed and matches desired",
			current: &apiv2.NicState{
				Desired: new(apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP),
				Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN,
			},
			status: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			want: &apiv2.NicState{
				Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP,
			},
			wantChanged: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotChanged := GetNewNicState(tt.current, tt.status)
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("GetNewNicState() diff = %v", diff)
			}
			if gotChanged != tt.wantChanged {
				t.Errorf("GetNewNicState() changed = %v, want %v", gotChanged, tt.wantChanged)
			}
		})
	}
}

func Test_toMetalSwitchSync(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		sync *apiv2.SwitchSync
		want *metal.SwitchSync
	}{
		{
			name: "sync nil",
			sync: nil,
			want: nil,
		},
		{
			name: "time nil",
			sync: &apiv2.SwitchSync{
				Duration: durationpb.New(time.Second),
			},
			want: &metal.SwitchSync{
				Duration: time.Second,
			},
		},
		{
			name: "duration nil",
			sync: &apiv2.SwitchSync{
				Time: timestamppb.New(now),
			},
			want: &metal.SwitchSync{
				Time: now,
			},
		},
		{
			name: "error occurred",
			sync: &apiv2.SwitchSync{
				Time:     timestamppb.New(now),
				Duration: durationpb.New(2 * time.Second),
				Error:    new("fail"),
			},
			want: &metal.SwitchSync{
				Time:     now,
				Duration: 2 * time.Second,
				Error:    new("fail"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := toMetalSwitchSync(tt.sync)
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("toMetalSwitchSync() diff = %v", diff)
			}
		})
	}
}

func Test_switchRepository_updateAllButNics(t *testing.T) {
	tests := []struct {
		name    string
		sw      *metal.Switch
		req     *adminv2.SwitchServiceUpdateRequest
		want    *metal.Switch
		wantErr bool
	}{
		{
			name: "update everything",
			sw: &metal.Switch{
				ID:             "sw1",
				Rack:           "rack01",
				Partition:      "partition-a",
				ReplaceMode:    metal.SwitchReplaceModeOperational,
				ManagementIP:   "1.1.1.1",
				ManagementUser: "admin",
				ConsoleCommand: "tty",
				OS: &metal.SwitchOS{
					Vendor:           metal.SwitchOSVendorSonic,
					Version:          "ec202211",
					MetalCoreVersion: "v0.13.1",
				},
				Nics: metal.Nics{
					{
						Name:       "Ethernet0",
						Identifier: "Eth1/1",
						Vrf:        "Vrf100",
						Hostname:   "sw1",
					},
				},
				MachineConnections: metal.ConnectionMap{
					"m1": metal.Connections{
						{
							Nic: metal.Nic{
								Name:       "Ethernet0",
								Identifier: "Eth1/1",
								Vrf:        "Vrf100",
								Hostname:   "sw1",
							},
							MachineID: "m1",
						},
					},
				},
			},
			req: &adminv2.SwitchServiceUpdateRequest{
				Id:             "sw1",
				Description:    new("new description"),
				ReplaceMode:    apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_REPLACE.Enum(),
				ManagementIp:   new("1.2.3.4"),
				ManagementUser: new("metal"),
				ConsoleCommand: new("ssh"),
				Nics: []*apiv2.SwitchNic{
					{
						Name:       "Ethernet2",
						Identifier: "Eth1/1",
						State: &apiv2.NicState{
							Desired: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP.Enum(),
							Actual:  apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_DOWN,
						},
						BgpFilter:    &apiv2.BGPFilter{},
						BgpPortState: &apiv2.SwitchBGPPortState{},
					},
				},
				Os: &apiv2.SwitchOS{
					Vendor:           apiv2.SwitchOSVendor_SWITCH_OS_VENDOR_CUMULUS,
					Version:          "ec202105",
					MetalCoreVersion: "v0.14.0",
				},
			},
			want: &metal.Switch{
				ID:             "sw1",
				Description:    "new description",
				Rack:           "rack01",
				Partition:      "partition-a",
				ReplaceMode:    metal.SwitchReplaceModeReplace,
				ManagementIP:   "1.2.3.4",
				ManagementUser: "metal",
				ConsoleCommand: "ssh",
				OS: &metal.SwitchOS{
					Vendor:           metal.SwitchOSVendorCumulus,
					Version:          "ec202105",
					MetalCoreVersion: "v0.14.0",
				},
				Nics: metal.Nics{
					{
						Name:       "Ethernet0",
						Identifier: "Eth1/1",
						Vrf:        "Vrf100",
						Hostname:   "sw1",
					},
				},
				MachineConnections: metal.ConnectionMap{
					"m1": metal.Connections{
						{
							Nic: metal.Nic{
								Name:       "Ethernet0",
								Identifier: "Eth1/1",
								Vrf:        "Vrf100",
								Hostname:   "sw1",
							},
							MachineID: "m1",
						},
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := updateAllButNics(tt.sw, tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("switchRepository.updateAllButNics() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, tt.sw); diff != "" {
				t.Errorf("switchRepository.updateAllButNics() diff = %v", diff)
			}
		})
	}
}

func Test_adoptFromTwin(t *testing.T) {
	type args struct {
		old       *metal.Switch
		twin      *metal.Switch
		newSwitch *metal.Switch
	}
	tests := []struct {
		name    string
		args    args
		want    *metal.Switch
		wantErr bool
	}{
		{
			name: "adopt machine connections and nic configuration from twin",
			args: args{
				old: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
				},
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
							Vrf:  "1",
						},
						metal.Nic{
							Name: "swp1s1",
						},
						metal.Nic{
							Name: "swp1s2",
						},
					},
					MachineConnections: metal.ConnectionMap{
						"m1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s0",
								},
							},
						},
						"fw1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s1",
								},
							},
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
						},
						metal.Nic{
							Name: "swp1s1",
						},
						metal.Nic{
							Name: "swp1s2",
						},
						metal.Nic{
							Name: "swp1s3",
						},
					},
				},
			},
			want: &metal.Switch{
				ReplaceMode: metal.SwitchReplaceModeOperational,
				OS:          &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
				Nics: metal.Nics{
					metal.Nic{
						Name: "swp1s0",
						Vrf:  "1",
					},
					metal.Nic{
						Name: "swp1s1",
					},
					metal.Nic{
						Name: "swp1s2",
					},
					metal.Nic{
						Name: "swp1s3",
					},
				},
				MachineConnections: metal.ConnectionMap{
					"m1": metal.Connections{
						metal.Connection{
							Nic: metal.Nic{
								Name: "swp1s0",
							},
						},
					},
					"fw1": metal.Connections{
						metal.Connection{
							Nic: metal.Nic{
								Name: "swp1s1",
							},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "fail if partition differs",
			args: args{
				old: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
					Partition:   "1",
				},
				newSwitch: &metal.Switch{
					Partition: "2",
				},
			},
			wantErr: true,
		},
		{
			name: "fail if rack differs",
			args: args{
				old: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
					Partition:   "1",
					Rack:        "1",
				},
				newSwitch: &metal.Switch{
					Partition: "1",
					Rack:      "2",
				},
			},
			wantErr: true,
		},
		{
			name: "fail if twin switch is also in replace mode",
			args: args{
				old: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
					Partition:   "1",
					Rack:        "1",
				},
				twin: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
					Partition:   "1",
					Rack:        "1",
				},
				newSwitch: &metal.Switch{
					Partition: "1",
					Rack:      "1",
				},
			},
			wantErr: true,
		},
		{
			name: "new switch is directly useable if twin has no machine connections",
			args: args{
				old: &metal.Switch{
					ReplaceMode: metal.SwitchReplaceModeReplace,
					Partition:   "1",
					Rack:        "1",
				},
				twin: &metal.Switch{
					OS:        &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Partition: "1",
					Rack:      "1",
				},
				newSwitch: &metal.Switch{
					Partition: "1",
					Rack:      "1",
				},
			},
			want: &metal.Switch{
				Partition:   "1",
				Rack:        "1",
				ReplaceMode: metal.SwitchReplaceModeOperational,
			},
			wantErr: false,
		},
		{
			name: "adopt machine connections and nic configuration from twin with different switch os",
			args: args{
				old: &metal.Switch{
					OS: &metal.SwitchOS{
						Vendor: metal.SwitchOSVendorCumulus,
					},
					ReplaceMode: metal.SwitchReplaceModeReplace,
				},
				twin: &metal.Switch{
					OS: &metal.SwitchOS{
						Vendor: metal.SwitchOSVendorCumulus,
					},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
							Vrf:  "1",
						},
						metal.Nic{
							Name: "swp1s1",
						},
						metal.Nic{
							Name: "swp1s2",
						},
					},
					MachineConnections: metal.ConnectionMap{
						"m1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s0",
								},
							},
						},
						"fw1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s1",
								},
							},
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{
						Vendor: metal.SwitchOSVendorSonic,
					},
					Nics: metal.Nics{
						metal.Nic{
							Name: "Ethernet0",
						},
						metal.Nic{
							Name: "Ethernet1",
						},
						metal.Nic{
							Name: "Ethernet2",
						},
						metal.Nic{
							Name: "Ethernet3",
						},
					},
				},
			},
			want: &metal.Switch{
				ReplaceMode: metal.SwitchReplaceModeOperational,
				OS: &metal.SwitchOS{
					Vendor: metal.SwitchOSVendorSonic,
				},
				Nics: metal.Nics{
					metal.Nic{
						Name: "Ethernet0",
						Vrf:  "1",
					},
					metal.Nic{
						Name: "Ethernet1",
					},
					metal.Nic{
						Name: "Ethernet2",
					},
					metal.Nic{
						Name: "Ethernet3",
					},
				},
				MachineConnections: metal.ConnectionMap{
					"m1": metal.Connections{
						metal.Connection{
							Nic: metal.Nic{
								Name: "Ethernet0",
							},
						},
					},
					"fw1": metal.Connections{
						metal.Connection{
							Nic: metal.Nic{
								Name: "Ethernet1",
							},
						},
					},
				},
			},
			wantErr: false,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			got, err := adoptFromTwin(tt.args.old, tt.args.twin, tt.args.newSwitch)
			if (err != nil) != tt.wantErr {
				t.Errorf("adoptFromTwin() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !cmp.Equal(got, tt.want) {
				t.Errorf("adoptFromTwin() = %v", cmp.Diff(got, tt.want))
			}
		})
	}
}

func Test_adoptNics(t *testing.T) {
	type args struct {
		twin      *metal.Switch
		newSwitch *metal.Switch
	}
	tests := []struct {
		name    string
		args    args
		want    metal.Nics
		wantErr bool
	}{
		{
			name: "adopt vrf configuration, leave underlay ports untouched, newSwitch might have additional ports",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
							Vrf:  "vrf1",
						},
						metal.Nic{
							Name: "swp1s1",
							Vrf:  "",
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
						},
						metal.Nic{
							Name: "swp1s1",
						},
						metal.Nic{
							Name: "swp99",
						},
					},
				},
			},
			want: metal.Nics{
				metal.Nic{
					Name: "swp1s0",
					Vrf:  "vrf1",
				},
				metal.Nic{
					Name: "swp1s1",
					Vrf:  "",
				},
				metal.Nic{
					Name: "swp99",
				},
			},
			wantErr: false,
		},
		{
			name: "new switch misses nic",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
							Vrf:  "vrf1",
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s1",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "switch os from cumulus to sonic",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{
						Vendor: metal.SwitchOSVendorCumulus,
					},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
							Vrf:  "vrf1",
						},
						metal.Nic{
							Name: "swp1s1",
							Vrf:  "",
						},
						metal.Nic{
							Name: "swp99",
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{
						Vendor: metal.SwitchOSVendorSonic,
					},
					Nics: metal.Nics{
						metal.Nic{
							Name: "Ethernet0",
						},
						metal.Nic{
							Name: "Ethernet1",
						},
						metal.Nic{
							Name: "Ethernet392",
						},
					},
				},
			},
			want: metal.Nics{
				metal.Nic{
					Name: "Ethernet0",
					Vrf:  "vrf1",
				},
				metal.Nic{
					Name: "Ethernet1",
					Vrf:  "",
				},
				metal.Nic{
					Name: "Ethernet392",
				},
			},
			wantErr: false,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			got, err := adoptNics(tt.args.twin, tt.args.newSwitch)
			if (err != nil) != tt.wantErr {
				t.Errorf("adoptNics() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(got, tt.want); diff != "" {
				t.Errorf("diff %v", diff)
			}
		})
	}
}

func Test_adoptMachineConnections(t *testing.T) {
	type args struct {
		twin      *metal.Switch
		newSwitch *metal.Switch
	}
	tests := []struct {
		name    string
		args    args
		want    metal.ConnectionMap
		wantErr bool
	}{
		{
			name: "adopt machine connections from twin",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					MachineConnections: metal.ConnectionMap{
						"m1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s0",
								},
							},
						},
						"m2": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s1",
								},
							},
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s0",
						},
						metal.Nic{
							Name: "swp1s1",
						},
					},
				},
			},
			want: metal.ConnectionMap{
				"m1": metal.Connections{
					metal.Connection{
						Nic: metal.Nic{
							Name: "swp1s0",
						},
					},
				},
				"m2": metal.Connections{
					metal.Connection{
						Nic: metal.Nic{
							Name: "swp1s1",
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "new switch misses nic for existing machine connection at twin",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					MachineConnections: metal.ConnectionMap{
						"m1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s0",
								},
							},
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					Nics: metal.Nics{
						metal.Nic{
							Name: "swp1s1",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "adopt from twin with different switch os",
			args: args{
				twin: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
					MachineConnections: metal.ConnectionMap{
						"m1": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s0",
								},
							},
						},
						"m2": metal.Connections{
							metal.Connection{
								Nic: metal.Nic{
									Name: "swp1s1",
								},
							},
						},
					},
				},
				newSwitch: &metal.Switch{
					OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorSonic},
					Nics: metal.Nics{
						metal.Nic{
							Name: "Ethernet0",
						},
						metal.Nic{
							Name: "Ethernet1",
						},
					},
				},
			},
			want: metal.ConnectionMap{
				"m1": metal.Connections{
					metal.Connection{
						Nic: metal.Nic{
							Name: "Ethernet0",
						},
					},
				},
				"m2": metal.Connections{
					metal.Connection{
						Nic: metal.Nic{
							Name: "Ethernet1",
						},
					},
				},
			},
			wantErr: false,
		},
	}

	for i := range tests {
		tt := tests[i]
		t.Run(tt.name, func(t *testing.T) {
			got, err := adoptMachineConnections(tt.args.twin, tt.args.newSwitch)
			if (err != nil) != tt.wantErr {
				t.Errorf("adoptMachineConnections() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("adoptMachineConnections() diff = %s", diff)
			}
		})
	}
}

func Test_adjustMachineNics(t *testing.T) {
	tests := []struct {
		name        string
		machineNics metal.Nics
		connections metal.Connections
		nicMap      metal.NicMap
		want        metal.Nics
		wantErr     bool
	}{
		{
			name: "nothing to adjust",
			machineNics: []metal.Nic{
				{
					Name: "eth0",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf01",
						},
					},
				},
				{
					Name: "eth1",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf02",
						},
					},
				},
			},
			connections: []metal.Connection{
				{
					Nic: metal.Nic{
						Name:     "swp2",
						Hostname: "leaf02",
					},
				},
			},
			want: []metal.Nic{
				{
					Name: "eth0",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf01",
						},
					},
				},
				{
					Name: "eth1",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf02",
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "unrealistic error case",
			machineNics: []metal.Nic{
				{
					Name: "eth0",
					Neighbors: []metal.Nic{
						{
							Name:     "swp2",
							Hostname: "leaf01",
						},
					},
				},
				{
					Name: "eth1",
					Neighbors: []metal.Nic{
						{
							Name:     "swp2",
							Hostname: "leaf02",
						},
					},
				},
			},
			connections: []metal.Connection{
				{
					Nic: metal.Nic{
						Name:     "swp2",
						Hostname: "leaf01",
					},
				},
			},
			nicMap: map[string]*metal.Nic{
				"swp1": {
					Name:     "Ethernet0",
					Hostname: "leaf01-1",
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "adjust nics from cumulus to sonic",
			machineNics: []metal.Nic{
				{
					Name: "eth0",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf01",
						},
					},
				},
				{
					Name: "eth1",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf02",
						},
					},
				},
			},
			connections: []metal.Connection{
				{
					Nic: metal.Nic{
						Name:     "swp1",
						Hostname: "leaf01",
					},
				},
			},
			nicMap: map[string]*metal.Nic{
				"swp1": {
					Name:     "Ethernet0",
					Hostname: "leaf01-1",
				},
			},
			want: []metal.Nic{
				{
					Name: "eth0",
					Neighbors: []metal.Nic{
						{
							Name:     "Ethernet0",
							Hostname: "leaf01-1",
						},
					},
				},
				{
					Name: "eth1",
					Neighbors: []metal.Nic{
						{
							Name:     "swp1",
							Hostname: "leaf02",
						},
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := adjustMachineNics(tt.machineNics, tt.connections, tt.nicMap)
			if (err != nil) != tt.wantErr {
				t.Errorf("adjustMachineNics() error = %v, wantErr %v", err, tt.wantErr)
			}
			if diff := cmp.Diff(got, tt.want); diff != "" {
				t.Errorf("adjustMachineNics() diff = %v", diff)
			}
		})
	}
}

func Test_adoptNicFeatures(t *testing.T) {
	features := []metal.SwitchPortFeature{metal.SwitchPortFeatureSingleMachineConnectionAllowed}

	old := &metal.Switch{
		OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorCumulus},
		Nics: metal.Nics{
			{Name: "swp1s0"},
			{Name: "swp1s1", Features: features},
		},
	}
	newSwitch := &metal.Switch{
		OS: &metal.SwitchOS{Vendor: metal.SwitchOSVendorSonic},
		Nics: metal.Nics{
			{Name: "Ethernet0"},
			{Name: "Ethernet1"},
			{Name: "Ethernet2"},
		},
	}

	if err := adoptNicFeatures(old, newSwitch); err != nil {
		t.Fatalf("adoptNicFeatures() error = %v", err)
	}

	want := metal.Nics{
		{Name: "Ethernet0"},
		{Name: "Ethernet1", Features: features},
		{Name: "Ethernet2"},
	}
	if diff := cmp.Diff(want, newSwitch.Nics); diff != "" {
		t.Errorf("adoptNicFeatures() diff = %s", diff)
	}
}

func Test_adoptFromTwin_SingleMachineConnections(t *testing.T) {
	type port struct {
		vrf     string
		machine string
		single  bool
	}

	var (
		cumulusNames = []string{"swp1s0", "swp1s1", "swp1s2"}
		sonicNames   = []string{"Ethernet0", "Ethernet1", "Ethernet2"}
	)

	newSwitch := func(id string, vendor metal.SwitchOSVendor, ports ...port) *metal.Switch {
		names := sonicNames
		if vendor == metal.SwitchOSVendorCumulus {
			names = cumulusNames
		}
		sw := &metal.Switch{
			ID:                 id,
			OS:                 &metal.SwitchOS{Vendor: vendor},
			MachineConnections: metal.ConnectionMap{},
		}
		for i, p := range ports {
			nic := metal.Nic{Name: names[i], Identifier: names[i], Vrf: p.vrf}
			if p.machine != "" {
				// connections contain an outdated copy of the nic without features
				sw.MachineConnections[p.machine] = append(sw.MachineConnections[p.machine], metal.Connection{Nic: nic, MachineID: p.machine})
			}
			if p.single {
				nic.Features = []metal.SwitchPortFeature{metal.SwitchPortFeatureSingleMachineConnectionAllowed}
			}
			sw.Nics = append(sw.Nics, nic)
		}
		return sw
	}

	const (
		sonic   = metal.SwitchOSVendorSonic
		cumulus = metal.SwitchOSVendorCumulus
	)

	tests := []struct {
		name    string
		old     *metal.Switch
		twin    *metal.Switch
		want    []port // vrf and machine by port of the new switch
		wantErr bool
	}{
		{
			name: "machines at both switches are adopted from twin, even with the feature",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", true}, port{"old", "m2", false}),
			twin: newSwitch("leaf02", sonic, port{"twin", "m1", true}, port{"twin", "m2", false}),
			want: []port{{vrf: "twin", machine: "m1"}, {vrf: "twin", machine: "m2"}},
		},
		{
			name: "machine only at old switch is kept",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", false}, port{"old", "m2", true}),
			twin: newSwitch("leaf02", sonic, port{"twin", "m1", false}, port{}),
			want: []port{{vrf: "twin", machine: "m1"}, {vrf: "old", machine: "m2"}},
		},
		{
			name: "machine only at twin is not adopted",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", false}, port{}),
			twin: newSwitch("leaf02", sonic, port{"twin", "m1", false}, port{"twin", "m2", true}),
			want: []port{{vrf: "twin", machine: "m1"}, {}},
		},
		{
			name: "different machines at the same port",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", true}),
			twin: newSwitch("leaf02", sonic, port{"twin", "m2", true}),
			want: []port{{vrf: "old", machine: "m1"}},
		},
		{
			name: "without the feature the twin is decisive",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", false}, port{}),
			twin: newSwitch("leaf02", sonic, port{}, port{"twin", "m2", false}),
			want: []port{{}, {vrf: "twin", machine: "m2"}},
		},
		{
			name: "twin without machines",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", true}),
			twin: newSwitch("leaf02", sonic, port{}),
			want: []port{{vrf: "old", machine: "m1"}},
		},
		{
			name: "machine with multiple connections to the old switch and a twin with fewer ports",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", true}, port{"old", "m1", true}, port{"old", "m2", true}),
			twin: newSwitch("leaf02", sonic, port{}, port{}),
			want: []port{{vrf: "old", machine: "m1"}, {vrf: "old", machine: "m1"}, {vrf: "old", machine: "m2"}},
		},
		{
			name: "different switch os",
			old:  newSwitch("leaf01", sonic, port{"old", "m1", false}, port{"old", "m2", true}, port{}),
			twin: newSwitch("leaf02", cumulus, port{"twin", "m1", false}, port{}, port{"twin", "m3", true}),
			want: []port{{vrf: "twin", machine: "m1"}, {vrf: "old", machine: "m2"}, {}},
		},
		{
			name:    "two machines would end up at the same port",
			old:     newSwitch("leaf01", sonic, port{"old", "m1", true}),
			twin:    newSwitch("leaf02", sonic, port{"twin", "m2", false}),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		for _, vendor := range []metal.SwitchOSVendor{sonic, cumulus} {
			t.Run(tt.name+" to "+string(vendor), func(t *testing.T) {
				got, err := adoptFromTwin(tt.old, tt.twin, newSwitch("leaf01", vendor, make([]port, len(tt.old.Nics))...))
				if (err != nil) != tt.wantErr {
					t.Fatalf("adoptFromTwin() error = %v, wantErr %v", err, tt.wantErr)
				}
				if tt.wantErr {
					return
				}

				byName, err := got.MachineConnections.ByNicName()
				if err != nil {
					t.Fatal(err)
				}
				var gotPorts []port
				for _, nic := range got.Nics {
					con, ok := byName[nic.Name]
					if ok && con.Nic.Identifier != nic.Identifier {
						t.Errorf("connection at port %s has identifier %s", nic.Name, con.Nic.Identifier)
					}
					gotPorts = append(gotPorts, port{vrf: nic.Vrf, machine: con.MachineID})
				}
				if diff := cmp.Diff(tt.want, gotPorts, cmp.AllowUnexported(port{})); diff != "" {
					t.Errorf("adoptFromTwin() diff = %s", diff)
				}
				if len(byName) != len(lo.Filter(tt.want, func(p port, _ int) bool { return p.machine != "" })) {
					t.Errorf("unexpected machine connections: %v", got.MachineConnections)
				}
			})
		}
	}
}
