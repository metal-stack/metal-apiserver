package machine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"uuid"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/enum"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/metal-stack/metal-apiserver/pkg/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestMachineCreate_Rollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	testToken := apiv2.Token{
		User:      "unit-test-user",
		AdminRole: apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
	}
	ctx = token.ContextWithToken(ctx, &testToken)

	dc := test.NewDatacenter(t, test.WithInjectProvisioningError(true))
	log := dc.GetTestStore().GetLogger()

	testDC := sc.DefaultDatacenter
	testDC.Networks = append(testDC.Networks, &adminv2.NetworkServiceCreateRequest{
		Name:          new("project-network"),
		ParentNetwork: new(sc.NetworkTenantSuperPartition1),
		Project:       new(sc.Tenant1Project1),
		Type:          apiv2.NetworkType_NETWORK_TYPE_CHILD,
	})

	uid := uuid.New()
	testDC.Machines = append(testDC.Machines, &sc.MachineWithLiveliness{
		Machine: &metal.Machine{
			ID:          uid.String(),
			PartitionID: sc.Partition1,
			RackID:      "rack-01",
			SizeID:      sc.SizeC1Large,
			Waiting:     true,
			Hardware: metal.MachineHardware{
				Disks: []metal.BlockDevice{
					{
						Name: "/dev/sda",
						Size: 1024 * 1024 * 1024,
					},
				},
			},
		},
		Liveliness: metal.MachineLivelinessAlive,
	})
	testDC.IPs = append(testDC.IPs, &apiv2.IPServiceCreateRequest{
		Network: sc.NetworkInternet,
		Project: sc.Tenant1Project1,
		Name:    new("my internet service"),
		Type:    apiv2.IPType_IP_TYPE_STATIC.Enum(),
		Ip:      new("1.2.3.42"),
	})

	dc.Create(&testDC)
	projectNetworkId := dc.GetNetworkByName("project-network").Id

	m := &machineServiceServer{
		log:  log,
		repo: dc.GetTestStore().Store,
	}

	g, _ := errgroup.WithContext(t.Context())

	bmcCtx, bmcCancelWatch := context.WithCancel(t.Context())
	defer bmcCancelWatch()

	strVal, err := enum.GetStringValue(apiv2.MachineBMCCommand_MACHINE_BMC_COMMAND_MACHINE_DELETED)
	require.NoError(t, err)

	g.Go(func() error {
		msgs := dc.GetTestStore().GetQueue().WaitMachineCommand(bmcCtx, sc.Partition1)

		select {
		case msg := <-msgs:
			if diff := cmp.Diff(*strVal, msg.Command); diff != "" {
				return fmt.Errorf("bmc cmd diff: %s", diff)
			}

			_, err := dc.GetTestStore().UnscopedMachine().AdditionalMethods().BMCCommandDone(bmcCtx, &infrav2.BMCCommandDoneRequest{
				CommandId: msg.CommandID,
				Error:     nil,
			})
			if err != nil {
				return err
			}

			return nil
		case <-bmcCtx.Done():
			return nil
		}
	})

	machinesBefore, err := dc.GetTestStore().Store.Machine(sc.Tenant1Project1).List(ctx, &apiv2.MachineQuery{})
	require.NoError(t, err)

	ipsBefore, err := dc.GetTestStore().Store.UnscopedIP().List(ctx, &apiv2.IPQuery{})
	require.NoError(t, err)

	createCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	resp, err := m.Create(createCtx, &apiv2.MachineServiceCreateRequest{
		Name:           "testmachine",
		Project:        sc.Tenant1Project1,
		Partition:      new(sc.Partition1),
		Size:           new(sc.SizeC1Large),
		Image:          sc.ImageDebian12,
		AllocationType: apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_MACHINE,
		Networks: []*apiv2.MachineAllocationNetwork{
			{Network: sc.NetworkInternet, Ips: []string{"1.2.3.42"}},
			{Network: projectNetworkId},
		},
	})

	require.ErrorContains(t, err, "triggering provisioning error despite everything worked out nicely")
	require.Nil(t, resp)

	// Let the ip delete task do its work
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		machines, err := dc.GetTestStore().Store.Machine(sc.Tenant1Project1).List(ctx, &apiv2.MachineQuery{})
		require.NoError(c, err)
		// Same amount of machines as before
		require.Len(c, machines, len(machinesBefore))

		ips, err := dc.GetTestStore().Store.UnscopedIP().List(ctx, &apiv2.IPQuery{})
		require.NoError(c, err)
		// Same amount of ips as before
		require.Len(c, ips, len(ipsBefore))
		// TODO check ASN is released
	}, 90*time.Second, 1*time.Second)

	require.NoError(t, dc.Assert(nil, protocmp.IgnoreFields(
		&apiv2.MachineRecentProvisioningEvents{}, "events", "last_event_time",
	)))

	bmcCancelWatch()
	require.NoError(t, g.Wait())
}
