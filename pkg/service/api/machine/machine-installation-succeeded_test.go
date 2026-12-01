package machine

import (
	"testing"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/stretchr/testify/require"
)

func Test_MachineInstallationSucceededHandleFn_FreedMachine(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	dc := test.NewDatacenter(t)
	defer dc.Close()

	dc.Create(&sc.DatacenterWithAllocations)
	defer dc.Cleanup()

	var (
		store = dc.GetTestStore().Store
		ds    = dc.GetTestStore().GetDatastore()
	)

	m, err := ds.Machine().Get(ctx, sc.Machine1)
	require.NoError(t, err)
	require.NotNil(t, m.Allocation)

	allocationUUID := m.Allocation.UUID

	// the machine was freed before the task got executed
	m.Allocation = nil
	require.NoError(t, ds.Machine().Update(ctx, m))

	payload, err := task.EncodePayload(&task.MachineInstallationSucceededPayload{
		UUID:           m.ID,
		AllocationUUID: allocationUUID,
		Vrf:            "vrf100",
	})
	require.NoError(t, err)

	require.NotPanics(t, func() {
		err = store.MachineInstallationSucceededHandleFn(ctx, asynq.NewTask(string(task.TypeMachineInstallationSucceeded), payload))
	})
	require.ErrorIs(t, err, asynq.SkipRetry)
	require.ErrorContains(t, err, "because allocation changed")
}
