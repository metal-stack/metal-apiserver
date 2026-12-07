package repository

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
)

func Test_checkMachineUnconfiguredOnSwitch(t *testing.T) {
	tests := []struct {
		name      string
		sw        *metal.Switch
		machineID string
		wantErr   error
	}{
		{
			name: "machine is unconfigured",
			sw: &metal.Switch{
				ID: "switch-1",
				MachineConnections: metal.ConnectionMap{
					"0": metal.Connections{},
					"1": metal.Connections{
						{
							Nic: metal.Nic{
								Identifier: "Ethernet42",
							},
							MachineID: "1",
						},
					},
				},
				Nics: metal.Nics{
					{
						Identifier: "Ethernet0",
						Vrf:        "vrf104009",
					},
					{
						Identifier: "Ethernet42",
					},
				},
			},
			machineID: "1",
			wantErr:   nil,
		},
		{
			name: "machine still configured",
			sw: &metal.Switch{
				ID: "switch-1",
				MachineConnections: metal.ConnectionMap{
					"0": metal.Connections{},
					"1": metal.Connections{
						{
							Nic: metal.Nic{
								Identifier: "Ethernet42",
							},
							MachineID: "1",
						},
					},
				},
				Nics: metal.Nics{
					{
						Identifier: "Ethernet0",
						Vrf:        "vrf104009",
					},
					{
						Identifier: "Ethernet42",
						Vrf:        "vrf12",
					},
				},
			},
			machineID: "1",
			wantErr:   fmt.Errorf(`machine candidate "1" is still connected to another tenant vrf on switch "switch-1", aborting`),
		},
		{
			name: "switch has empty machine connections",
			sw: &metal.Switch{
				ID:                 "switch-1",
				MachineConnections: metal.ConnectionMap{},
				Nics: metal.Nics{
					{
						Identifier: "Ethernet0",
						Vrf:        "vrf104009",
					},
					{
						Identifier: "Ethernet42",
						Vrf:        "vrf12",
					},
				},
			},
			machineID: "1",
			wantErr:   fmt.Errorf(`machine candidate "1" is not connected to switch "switch-1", aborting`),
		},
		{
			name: "switch has empty machine connections",
			sw: &metal.Switch{
				ID: "switch-1",
				MachineConnections: metal.ConnectionMap{
					"1": {},
				},
				Nics: metal.Nics{
					{
						Identifier: "Ethernet0",
						Vrf:        "vrf104009",
					},
					{
						Identifier: "Ethernet42",
						Vrf:        "vrf12",
					},
				},
			},
			machineID: "1",
			wantErr:   fmt.Errorf(`machine candidate "1" has no connections on switch "switch-1", aborting`),
		},
		{
			name: "switch has no nic for the machine connection",
			sw: &metal.Switch{
				ID: "switch-1",
				MachineConnections: metal.ConnectionMap{
					"0": metal.Connections{},
					"1": metal.Connections{
						{
							Nic: metal.Nic{
								Identifier: "Ethernet42",
							},
							MachineID: "1",
						},
					},
				},
				Nics: metal.Nics{
					{
						Identifier: "Ethernet0",
						Vrf:        "vrf104009",
					},
				},
			},
			machineID: "1",
			wantErr:   fmt.Errorf(`machine candidate "1" has no nic on switch "switch-1", aborting`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkVrfUnconfiguredOnSwitch(tt.sw, tt.machineID)
			if diff := cmp.Diff(err, tt.wantErr, errorutil.ErrorStringComparer()); diff != "" {
				t.Errorf("diff = %s", diff)
			}
		})
	}
}
