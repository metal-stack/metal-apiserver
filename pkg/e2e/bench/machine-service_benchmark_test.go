package bench

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/metal-stack/api/go/client"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metal-stack/metal-apiserver/pkg/e2e"
)

const (
	benchPartition = "partition-1"
	benchSize      = "c1-large-x86"
	benchImage     = "debian-12.0.0"
	maxMachines    = 256
)

func Benchmark_e2e_machineService_Create(b *testing.B) {
	log, baseURL, adminToken, _, closer := e2e.StartApiserver(b)
	defer closer()
	require.NotNil(b, baseURL, adminToken)

	apiClient, err := client.New(&client.DialConfig{
		BaseURL:   baseURL,
		Token:     adminToken,
		UserAgent: "integration test",
		Log:       log,
	})
	require.NoError(b, err)

	ctx := b.Context()

	projectNetwork, project := setupMachineCreateEnvironment(b, ctx, apiClient)

	i := 0
	for b.Loop() {
		b.StopTimer()
		if i >= maxMachines {
			b.Fatalf("benchmark supports at most %d iterations, use -benchtime=Nx", maxMachines)
		}
		registerWaitingMachine(b, ctx, apiClient, i)
		i++
		b.StartTimer()

		got, err := apiClient.Apiv2().Machine().Create(ctx, &apiv2.MachineServiceCreateRequest{
			Project:        project,
			Name:           fmt.Sprintf("bench-%d", i),
			Hostname:       new(fmt.Sprintf("bench-%d", i)),
			Partition:      new(benchPartition),
			Size:           new(benchSize),
			Image:          benchImage,
			AllocationType: apiv2.MachineAllocationType_MACHINE_ALLOCATION_TYPE_MACHINE,
			Networks: []*apiv2.MachineAllocationNetwork{
				{Network: projectNetwork},
			},
		})
		require.NoError(b, err)
		require.NotNil(b, got.Machine.Allocation)
	}
}

func setupMachineCreateEnvironment(b *testing.B, ctx context.Context, apiClient client.Client) (projectNetwork, project string) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "an image")
	}))
	b.Cleanup(ts.Close)

	tcr, err := apiClient.Adminv2().Tenant().Create(ctx, &adminv2.TenantServiceCreateRequest{
		Tenant: &apiv2.TenantServiceCreateRequest{Name: "benchmark"},
		Login:  new("benchmark"),
	})
	require.NoError(b, err)

	pcr, err := apiClient.Apiv2().Project().Create(ctx, &apiv2.ProjectServiceCreateRequest{
		Login: tcr.Tenant.Login,
		Name:  "Benchmark",
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Size().Create(ctx, &adminv2.SizeServiceCreateRequest{
		Size: &apiv2.Size{Id: benchSize, Constraints: []*apiv2.SizeConstraint{
			{Type: apiv2.SizeConstraintType_SIZE_CONSTRAINT_TYPE_CORES, Min: 4, Max: 4},
			{Type: apiv2.SizeConstraintType_SIZE_CONSTRAINT_TYPE_MEMORY, Min: 1024, Max: 1024},
			{Type: apiv2.SizeConstraintType_SIZE_CONSTRAINT_TYPE_STORAGE, Min: 1024, Max: 1024 * 1024 * 1024 * 1024},
		}},
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Filesystem().Create(ctx, &adminv2.FilesystemServiceCreateRequest{
		FilesystemLayout: &apiv2.FilesystemLayout{
			Id: "debian",
			Constraints: &apiv2.FilesystemLayoutConstraints{
				Sizes:  []string{benchSize},
				Images: map[string]string{"debian": ">= 12.0"},
			},
			Disks: []*apiv2.Disk{
				{
					Device: "/dev/sda",
					Partitions: []*apiv2.DiskPartition{
						{Number: 0, Size: 1024, GptType: apiv2.GPTType_GPT_TYPE_LINUX.Enum()},
					},
				},
			},
		},
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Image().Create(ctx, &adminv2.ImageServiceCreateRequest{
		Image: &apiv2.Image{
			Id:             benchImage,
			Url:            ts.URL,
			Features:       []apiv2.ImageFeature{apiv2.ImageFeature_IMAGE_FEATURE_MACHINE},
			Classification: apiv2.ImageClassification_IMAGE_CLASSIFICATION_SUPPORTED,
		},
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Partition().Create(ctx, &adminv2.PartitionServiceCreateRequest{
		Partition: &apiv2.Partition{Id: benchPartition, BootConfiguration: &apiv2.PartitionBootConfiguration{ImageUrl: ts.URL, KernelUrl: ts.URL}},
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Network().Create(ctx, &adminv2.NetworkServiceCreateRequest{
		Id:                       new("partition-super"),
		Partition:                new(benchPartition),
		Prefixes:                 []string{"192.168.0.0/16"},
		DefaultChildPrefixLength: &apiv2.ChildPrefixLength{Ipv4: new(uint32(22))},
		Type:                     apiv2.NetworkType_NETWORK_TYPE_SUPER,
	})
	require.NoError(b, err)

	_, err = apiClient.Adminv2().Network().Create(ctx, &adminv2.NetworkServiceCreateRequest{
		Id:        new("underlay"),
		Partition: new(benchPartition),
		Prefixes:  []string{"10.0.0.0/24"},
		Type:      apiv2.NetworkType_NETWORK_TYPE_UNDERLAY,
	})
	require.NoError(b, err)

	for idx, name := range []string{"sw1", "sw2"} {
		_, err = apiClient.Infrav2().Switch().Register(ctx, &infrav2.SwitchServiceRegisterRequest{
			Switch: benchSwitch(name, idx),
		})
		require.NoError(b, err)
	}

	nw, err := apiClient.Apiv2().Network().Create(ctx, &apiv2.NetworkServiceCreateRequest{
		Project:   pcr.Project.Uuid,
		Name:      new("project-network"),
		Partition: new(benchPartition),
	})
	require.NoError(b, err)

	return nw.Network.Id, pcr.Project.Uuid
}

func benchSwitch(name string, idx int) *apiv2.Switch {
	nics := make([]*apiv2.SwitchNic, 0, maxMachines)
	for port := range maxMachines {
		nics = append(nics, &apiv2.SwitchNic{
			Name:       fmt.Sprintf("Ethernet%d", port),
			Identifier: fmt.Sprintf("Eth1/%d", port+1),
			State:      &apiv2.NicState{Actual: apiv2.SwitchPortStatus_SWITCH_PORT_STATUS_UP},
			Mac:        new(benchMac(0xa0+idx, port)), // nolint:staticcheck
		})
	}

	return &apiv2.Switch{
		Id:           name,
		Meta:         &apiv2.Meta{},
		Partition:    benchPartition,
		Rack:         new("r01"),
		ManagementIp: fmt.Sprintf("10.0.1.%d", idx+1),
		ReplaceMode:  apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_OPERATIONAL,
		Nics:         nics,
		Os: &apiv2.SwitchOS{
			Version:          "1.0",
			MetalCoreVersion: "1.0",
			Vendor:           apiv2.SwitchOSVendor_SWITCH_OS_VENDOR_SONIC,
		},
	}
}

func benchMac(prefix, n int) string {
	return fmt.Sprintf("%02x:00:00:00:%02x:%02x", prefix, n>>8, n&0xff)
}

func registerWaitingMachine(b *testing.B, ctx context.Context, apiClient client.Client, i int) {
	uuid := fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1)

	_, err := apiClient.Infrav2().Boot().Dhcp(ctx, &infrav2.BootServiceDhcpRequest{Uuid: uuid, Partition: benchPartition})
	require.NoError(b, err)

	_, err = apiClient.Infrav2().Boot().Register(ctx, &infrav2.BootServiceRegisterRequest{
		Uuid: uuid,
		Hardware: &apiv2.MachineHardware{
			Memory: 1024,
			Cpus:   []*apiv2.MetalCPU{{Cores: 4}},
			Disks:  []*apiv2.MachineBlockDevice{{Name: "/dev/sda", Size: 10 * 1024 * 1024 * 1024}},
			Nics: []*apiv2.MachineNic{
				{Name: "lan0", Mac: benchMac(0x10, i), Neighbors: []*apiv2.MachineNic{{Name: fmt.Sprintf("Ethernet%d", i), Mac: benchMac(0xa0, i), Identifier: fmt.Sprintf("Eth1/%d", i+1), Hostname: "sw1"}}},
				{Name: "lan1", Mac: benchMac(0x11, i), Neighbors: []*apiv2.MachineNic{{Name: fmt.Sprintf("Ethernet%d", i), Mac: benchMac(0xa1, i), Identifier: fmt.Sprintf("Eth1/%d", i+1), Hostname: "sw2"}}},
			},
		},
		Bios:      &apiv2.MachineBios{Version: "1.0"},
		Partition: benchPartition,
	})
	require.NoError(b, err)

	go func() {
		stream, err := apiClient.Infrav2().Boot().Wait(ctx, &infrav2.BootServiceWaitRequest{Uuid: uuid})
		if err != nil {
			return
		}
		defer func() {
			_ = stream.Close()
		}()
		for stream.Receive() {
			return
		}
	}()

	require.EventuallyWithT(b, func(c *assert.CollectT) {
		resp, err := apiClient.Adminv2().Machine().List(ctx, &adminv2.MachineServiceListRequest{
			Query: &apiv2.MachineQuery{Uuid: new(uuid), Waiting: new(true)},
		})
		require.NoError(c, err)
		require.Len(c, resp.Machines, 1)
	}, 10*time.Second, 20*time.Millisecond)
}
