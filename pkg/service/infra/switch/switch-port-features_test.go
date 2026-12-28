package infra

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

const singleConnection = apiv2.SwitchPortFeature_SWITCH_PORT_FEATURE_SINGLE_MACHINE_CONNECTION_ALLOWED

type switchPort struct {
	sw, port string
}

func setPortFeatures(t *testing.T, dc *test.Datacenter, p switchPort, features ...apiv2.SwitchPortFeature) {
	t.Helper()
	_, err := dc.GetTestStore().Switch().AdditionalMethods().Port(t.Context(), &adminv2.SwitchServicePortRequest{
		Id:       p.sw,
		NicName:  p.port,
		Features: &adminv2.SwitchPortFeatures{Features: features},
	})
	require.NoError(t, err)
}

func getSwitchPort(t *testing.T, dc *test.Datacenter, p switchPort) *apiv2.SwitchNic {
	t.Helper()
	sw, err := dc.GetTestStore().Switch().Get(t.Context(), p.sw)
	require.NoError(t, err)
	nic, ok := lo.Find(sw.Nics, func(n *apiv2.SwitchNic) bool { return n.Name == p.port })
	require.True(t, ok)
	return nic
}

func Test_switchRepository_ConnectMachineWithSwitches_SingleMachineConnection(t *testing.T) {
	dc := test.NewDatacenter(t)
	defer dc.Close()

	var (
		sw1Port0 = switchPort{sc.P01Rack01Switch1, "Ethernet0"}
		sw1Port1 = switchPort{sc.P01Rack01Switch1, "Ethernet1"}
		sw2Port1 = switchPort{sc.P01Rack01Switch2, "Ethernet1"}
	)

	const missingFeature = "machine %s is only connected to switch %s, which requires the feature \"single-machine-connection-allowed\" on the ports %v"

	tests := []struct {
		name         string
		machineID    string
		features     []switchPort
		neighbors    []switchPort
		wantSwitches []string
		wantErr      error
	}{
		{
			name:      "single connection is rejected without the feature",
			machineID: sc.Machine8,
			neighbors: []switchPort{sw1Port1},
			wantErr:   errorutil.FailedPrecondition(missingFeature, sc.Machine8, sc.P01Rack01Switch1, []string{"Ethernet1"}),
		},
		{
			name:      "feature on another port does not help",
			machineID: sc.Machine8,
			features:  []switchPort{sw1Port0, sw2Port1},
			neighbors: []switchPort{sw1Port1},
			wantErr:   errorutil.FailedPrecondition(missingFeature, sc.Machine8, sc.P01Rack01Switch1, []string{"Ethernet1"}),
		},
		{
			name:         "single connection is allowed with the feature",
			machineID:    sc.Machine8,
			features:     []switchPort{sw1Port1},
			neighbors:    []switchPort{sw1Port1},
			wantSwitches: []string{sc.P01Rack01Switch1},
		},
		{
			name:         "two switches are still allowed with the feature",
			machineID:    sc.Machine8,
			features:     []switchPort{sw1Port1},
			neighbors:    []switchPort{sw1Port1, sw2Port1},
			wantSwitches: []string{sc.P01Rack01Switch1, sc.P01Rack01Switch2},
		},
		{
			name:      "port is unknown at the switch",
			machineID: sc.Machine8,
			neighbors: []switchPort{{sc.P01Rack01Switch1, "Ethernet99"}},
			wantErr:   errorutil.FailedPrecondition("machine %s is not connected to any known port of switch %s", sc.Machine8, sc.P01Rack01Switch1),
		},
		{
			name:      "machine connected to two switches cannot lose one of them",
			machineID: sc.Machine1,
			features:  []switchPort{sw1Port0},
			neighbors: []switchPort{sw1Port0},
			wantErr:   errorutil.FailedPrecondition("machine wants to register at switches %v but is already connected to switches %v; if you want to migrate machine connections from one switch to another call switch migrate first", []string{sc.P01Rack01Switch1}, []string{sc.P01Rack01Switch1, sc.P01Rack01Switch2}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc.Create(&sc.SwitchesWithMachinesDatacenter)
			defer dc.Cleanup()

			for _, p := range tt.features {
				setPortFeatures(t, dc, p, singleConnection)
			}

			m := &apiv2.Machine{
				Uuid:      tt.machineID,
				Partition: &apiv2.Partition{Id: sc.Partition1},
				Hardware:  &apiv2.MachineHardware{},
			}
			for i, n := range tt.neighbors {
				m.Hardware.Nics = append(m.Hardware.Nics, &apiv2.MachineNic{
					Name:      fmt.Sprintf("lan%d", i),
					Neighbors: []*apiv2.NeighborNic{{Name: n.port, Identifier: n.port, Hostname: n.sw}},
				})
			}

			err := dc.GetTestStore().Switch().AdditionalMethods().ConnectMachineWithSwitches(t.Context(), m)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ErrorStringComparer()); diff != "" {
				t.Fatalf("error diff = %s", diff)
			}
			if tt.wantErr != nil {
				return
			}

			switches, err := dc.GetTestStore().Switch().List(t.Context(), &apiv2.SwitchQuery{ConnectedMachineId: &tt.machineID})
			require.NoError(t, err)
			require.ElementsMatch(t, tt.wantSwitches, lo.Map(switches, func(sw *apiv2.Switch, _ int) string { return sw.Id }))
		})
	}
}

func Test_switchPortFeatures_OnlyChangeThroughPort(t *testing.T) {
	dc := test.NewDatacenter(t)
	defer dc.Close()

	var (
		with    = switchPort{sc.P01Rack01Switch1, "Ethernet0"}
		without = switchPort{sc.P01Rack01Switch1, "Ethernet1"}
	)

	// the client sends exactly the opposite of what is stored
	invert := func(sw *apiv2.Switch) {
		for _, nic := range sw.Nics {
			if nic.Name == with.port {
				nic.Features = nil
			} else {
				nic.Features = []apiv2.SwitchPortFeature{singleConnection}
			}
		}
	}

	tests := []struct {
		name string
		do   func(t *testing.T, sw *apiv2.Switch) error
	}{
		{
			name: "register",
			do: func(t *testing.T, sw *apiv2.Switch) error {
				_, err := dc.GetTestStore().Switch().AdditionalMethods().Register(t.Context(), &infrav2.SwitchServiceRegisterRequest{Switch: sw})
				return err
			},
		},
		{
			name: "update",
			do: func(t *testing.T, sw *apiv2.Switch) error {
				_, err := dc.GetTestStore().Switch().Update(t.Context(), sw.Id, &adminv2.SwitchServiceUpdateRequest{
					Id:         sw.Id,
					UpdateMeta: &apiv2.UpdateMeta{LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER},
					Nics:       sw.Nics,
				})
				return err
			},
		},
		{
			name: "replace",
			do: func(t *testing.T, sw *apiv2.Switch) error {
				_, err := dc.GetTestStore().Switch().Update(t.Context(), sw.Id, &adminv2.SwitchServiceUpdateRequest{
					Id:          sw.Id,
					UpdateMeta:  &apiv2.UpdateMeta{LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER},
					ReplaceMode: apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_REPLACE.Enum(),
				})
				require.NoError(t, err)
				_, err = dc.GetTestStore().Switch().AdditionalMethods().Register(t.Context(), &infrav2.SwitchServiceRegisterRequest{Switch: sw})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc.Create(&sc.SwitchesWithMachinesDatacenter)
			defer dc.Cleanup()

			if tt.name == "replace" {
				// there must be exactly one twin
				_, err := dc.GetTestStore().Switch().AdditionalMethods().ForceDelete(t.Context(), sc.P01Rack01Switch2_1)
				require.NoError(t, err)
			}

			setPortFeatures(t, dc, with, singleConnection)

			sw, err := dc.GetTestStore().Switch().Get(t.Context(), with.sw)
			require.NoError(t, err)
			invert(sw)
			require.NoError(t, tt.do(t, sw))

			require.Equal(t, []apiv2.SwitchPortFeature{singleConnection}, getSwitchPort(t, dc, with).Features)
			require.Empty(t, getSwitchPort(t, dc, without).Features)

			setPortFeatures(t, dc, with)
			require.Empty(t, getSwitchPort(t, dc, with).Features, "an empty list disables all features")
		})
	}
}

func Test_switchServiceServer_Register_ReplaceWithoutTwin(t *testing.T) {
	dc := test.NewDatacenter(t)
	defer dc.Close()

	leaf := switchPort{sc.P01Rack04Switch1, "Ethernet0"}

	for _, single := range []bool{true, false} {
		t.Run(fmt.Sprintf("feature enabled: %t", single), func(t *testing.T) {
			dc.Create(&sc.SwitchesWithMachinesDatacenter)
			defer dc.Cleanup()

			var (
				ctx       = t.Context()
				store     = dc.GetTestStore().Switch()
				machineID = sc.Machine8
			)

			connect := func() error {
				return store.AdditionalMethods().ConnectMachineWithSwitches(ctx, &apiv2.Machine{
					Uuid:      machineID,
					Partition: &apiv2.Partition{Id: sc.Partition1},
					Hardware: &apiv2.MachineHardware{Nics: []*apiv2.MachineNic{{
						Name:      "lan0",
						Neighbors: []*apiv2.NeighborNic{{Name: leaf.port, Identifier: leaf.port, Hostname: leaf.sw}},
					}}},
				})
			}

			setPortFeatures(t, dc, leaf, singleConnection)
			require.NoError(t, connect())
			if !single {
				setPortFeatures(t, dc, leaf)
			}

			sw, err := store.Get(ctx, leaf.sw)
			require.NoError(t, err)
			_, err = store.Update(ctx, sw.Id, &adminv2.SwitchServiceUpdateRequest{
				Id:          sw.Id,
				UpdateMeta:  &apiv2.UpdateMeta{LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER},
				ReplaceMode: apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_REPLACE.Enum(),
			})
			require.NoError(t, err)

			// a new switch does not know anything about machines
			sw.MachineConnections = nil
			got, err := store.AdditionalMethods().Register(ctx, &infrav2.SwitchServiceRegisterRequest{Switch: sw})
			if !single {
				require.ErrorContains(t, err, "no twin found for switch")
				return
			}
			require.NoError(t, err)

			require.Equal(t, apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_OPERATIONAL, got.ReplaceMode)
			require.Len(t, got.MachineConnections, 1)
			require.Equal(t, machineID, got.MachineConnections[0].MachineId)
			require.Equal(t, []apiv2.SwitchPortFeature{singleConnection}, getSwitchPort(t, dc, leaf).Features)
			require.NoError(t, connect(), "machine can register again after the replacement")
		})
	}
}
