package housekeeping

import (
	"testing"
	"time"

	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"
)

func Test_machineServiceServer_MachineLiveliness(t *testing.T) {
	t.Parallel()

	dc := test.NewDatacenter(t)
	defer dc.Close()

	testDC := sc.DefaultDatacenter

	machines := []*sc.MachineWithLiveliness{
		{
			Machine:    &metal.Machine{ID: sc.Machine2, PartitionID: sc.Partition1, SizeID: sc.SizeC1Large},
			Liveliness: metal.MachineLivelinessAlive,
		},
		{
			Machine:    &metal.Machine{ID: sc.Machine3, PartitionID: sc.Partition1, SizeID: sc.SizeC1Large, Allocation: &metal.MachineAllocation{Project: sc.Tenant1Project1, ImageID: sc.ImageDebian13}},
			Liveliness: metal.MachineLivelinessAlive,
		},
		{
			Machine:    &metal.Machine{ID: sc.Machine4, PartitionID: sc.Partition1, SizeID: sc.SizeC1Large},
			Liveliness: metal.MachineLivelinessAlive,
		},
	}

	testDC.Machines = append(testDC.Machines, machines...)
	dc.Create(&testDC)
	defer dc.Cleanup()

	var (
		recent = time.Now().Add(-1 * time.Minute) // younger than metal.MachineDeadAfter
		old    = time.Now().Add(-1 * time.Hour)   // older than metal.MachineDeadAfter
	)

	setLastEventTime := func(id string, lastEventTime *time.Time) {
		ec := dc.GetTestStore().GetEventContainer(id)
		ec.LastEventTime = lastEventTime
		err := dc.GetTestStore().GetDatastore().Event().Update(t.Context(), ec)
		require.NoError(t, err)
	}

	// m1: recent event -> alive
	setLastEventTime(sc.Machine1, &recent)
	// m2: stale event, not allocated -> dead
	setLastEventTime(sc.Machine2, &old)
	// m3: stale event, allocated -> unknown, because the customer may have turned off phone home
	setLastEventTime(sc.Machine3, &old)
	// m4: no event time at all -> liveliness must be left untouched

	hk := &housekeepingServiceServer{
		repo: dc.GetTestStore().Store,
		log:  dc.GetTestStore().GetLogger(),
	}

	modifiedMachines, err := hk.MachineLiveliness(t.Context(), &adminv2.HousekeepingServiceMachineLivelinessRequest{})
	require.NoError(t, err)
	require.NotNil(t, modifiedMachines)
	require.Len(t, modifiedMachines.ModifiedMachines, 2)

	require.NoError(t, dc.Assert(&test.Asserters{
		Machines: func(machines map[string]*apiv2.Machine) {
			machines[sc.Machine1].Status.Liveliness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_ALIVE
			machines[sc.Machine2].Status.Liveliness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_DEAD
			machines[sc.Machine3].Status.Liveliness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_UNKNOWN
			machines[sc.Machine4].Status.Liveliness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_ALIVE
		},
	}, protocmp.IgnoreFields(&apiv2.MachineRecentProvisioningEvents{}, "last_event_time")))
}

func Test_machineServiceServer_Resurrect(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	// older than metal.MachineResurrectAfter so that a dead machine qualifies for resurrection
	resurrectableLastEventTime := time.Now().Add(-1*time.Hour - metal.MachineResurrectAfter)

	tests := []struct {
		name            string
		configureEC     func(ec *metal.ProvisioningEventContainer)
		wantResurrected bool
		mods            *test.Asserters
	}{
		{
			name: "resurrects a dead machine",
			configureEC: func(ec *metal.ProvisioningEventContainer) {
				ec.Liveliness = metal.MachineLivelinessDead
				ec.LastEventTime = &resurrectableLastEventTime
			},
			wantResurrected: true,
			mods: &test.Asserters{
				Machines: func(machines map[string]*apiv2.Machine) {
					machines[sc.Machine2].RecentProvisioningEvents.Events = append([]*apiv2.MachineProvisioningEvent{
						{
							Event:   apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_PLANNED_REBOOT,
							Message: "machine housekeeping resurrected machine",
						},
					}, machines[sc.Machine2].RecentProvisioningEvents.Events...)
				},
			},
		},
		{
			name: "resurrects a machine with failed machine reclaim",
			configureEC: func(ec *metal.ProvisioningEventContainer) {
				ec.FailedMachineReclaim = true
				ec.LastEventTime = &resurrectableLastEventTime
			},
			wantResurrected: true,
			mods: &test.Asserters{
				Machines: func(machines map[string]*apiv2.Machine) {
					machines[sc.Machine2].RecentProvisioningEvents.Events = append([]*apiv2.MachineProvisioningEvent{
						{
							Event:   apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_PLANNED_REBOOT,
							Message: "machine housekeeping resurrected machine",
						},
					}, machines[sc.Machine2].RecentProvisioningEvents.Events...)
				},
			},
		},
		{
			name: "does not resurrect an alive machine",
			configureEC: func(ec *metal.ProvisioningEventContainer) {
				ec.Liveliness = metal.MachineLivelinessAlive
				ec.LastEventTime = &resurrectableLastEventTime
			},
			wantResurrected: false,
			mods:            nil,
		},
		{
			name: "does not resurrect a machine without last event time",
			configureEC: func(ec *metal.ProvisioningEventContainer) {
				ec.Liveliness = metal.MachineLivelinessDead
			},
			wantResurrected: false,
			mods: &test.Asserters{
				Machines: func(machines map[string]*apiv2.Machine) {
					machines[sc.Machine2].Status.Liveliness = apiv2.MachineLiveliness_MACHINE_LIVELINESS_DEAD
				},
			},
		},
	}

	dc := test.NewDatacenter(t)
	defer dc.Close()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc.Create(&sc.DatacenterWithAllocations)
			defer dc.Cleanup()

			testStore := dc.GetTestStore()

			// Machine2 is not allocated, so it is the one that is evaluated for resurrection.
			ec := testStore.GetEventContainer(sc.Machine2)
			tt.configureEC(ec)
			err := testStore.GetDatastore().Event().Update(ctx, ec)
			require.NoError(t, err)

			var (
				simErr  error
				simDone chan struct{}
			)

			if tt.wantResurrected {
				simDone = make(chan struct{})

				go func() {
					defer close(simDone)

					select {
					case msg := <-testStore.GetQueue().WaitMachineCommand(t.Context(), sc.Partition1):
						if _, err := testStore.UnscopedMachine().AdditionalMethods().BMCCommandDone(t.Context(), &infrav2.BMCCommandDoneRequest{
							CommandId: msg.CommandID,
						}); err != nil {
							simErr = err
						}
					case <-t.Context().Done():
						simErr = t.Context().Err()
					}
				}()
			}

			hk := &housekeepingServiceServer{
				repo: dc.GetTestStore().Store,
				log:  dc.GetTestStore().GetLogger(),
			}
			modifiedMachines, err := hk.MachineResurrect(t.Context(), &adminv2.HousekeepingServiceMachineResurrectRequest{})
			require.NoError(t, err)
			require.NotNil(t, modifiedMachines)

			if tt.wantResurrected {
				<-simDone
				require.NoError(t, simErr)
			}

			require.NoError(t, dc.Assert(tt.mods,
				protocmp.IgnoreFields(&apiv2.MachineRecentProvisioningEvents{}, "last_event_time"),
				protocmp.IgnoreFields(&apiv2.MachineProvisioningEvent{}, "time"),
			))
		})
	}
}
