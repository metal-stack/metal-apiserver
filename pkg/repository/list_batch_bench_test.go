package repository_test

import (
	"fmt"
	"testing"

	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/stretchr/testify/require"
)

// These benchmarks measure List performance including all lookups of referenced entities
// and report the number of datastore queries per List call.
//
//	go test ./pkg/repository/ -run '^$' -bench 'Benchmark(Machine|Switch)List' -benchtime 30x
const (
	// benchMachines is the total amount of machines, created by cloning the machines of the scenario
	benchMachines = 1000
	// benchSwitchReplicas is how often the switches of the scenario are replicated
	benchSwitches = 10
)

func BenchmarkMachineList(b *testing.B) {
	dc := test.NewDatacenter(b)
	defer dc.Close()
	defer dc.Cleanup()

	spec := &sc.DatacenterWithAllocations
	spec.MachineFns = nil
	spec.Machines = nil
	for i := range benchMachines {
		spec.Machines = append(spec.Machines, sc.MachineFunc(fmt.Sprintf("bench-machine-%d-%s", i, sc.Machine2), sc.Partition1, sc.SizeC1Large, "Tenant1Project1", "", metal.MachineLivelinessAlive, true))
	}
	dc.Create(&sc.DatacenterWithAllocations)

	ctx := b.Context()
	store, reads := newCountingStore(dc)

	reads.Store(0)
	b.ResetTimer()
	for b.Loop() {
		ms, err := store.UnscopedMachine().List(ctx, &apiv2.MachineQuery{})
		require.NoError(b, err)
		require.Len(b, ms, benchMachines)
	}

	b.ReportMetric(float64(reads.Load())/float64(b.N), "queries/op")

	require.NoError(b, dc.Assert(nil))
}

func BenchmarkSwitchList(b *testing.B) {
	const machinesPerSwitch = 32

	dc := test.NewDatacenter(b)
	defer dc.Close()
	defer dc.Cleanup()

	spec := &sc.SwitchesWithMachinesDatacenter

	spec.MachineFns = nil
	spec.Machines = nil
	spec.Switches = nil

	machineBatches := map[int][]string{}

	for i := range benchSwitches * machinesPerSwitch {
		var (
			batch = i % machinesPerSwitch
			name  = fmt.Sprintf("bench-machine-%d-%d", batch, i)
		)

		spec.Machines = append(spec.Machines, sc.MachineFunc(name, sc.Partition1, sc.SizeC1Large, fmt.Sprintf("p%d", batch), sc.ImageDebian11, metal.MachineLivelinessAlive, true))

		machineBatches[batch] = append(machineBatches[batch], name)

		spec.IPs = append(spec.IPs, &apiv2.IPServiceCreateRequest{
			Project: fmt.Sprintf("p%d", i%20),
			Network: sc.NetworkInternet,
		})
	}

	for i := range benchSwitches {
		var ports []string

		for j := range machineBatches[i] {
			ports = append(ports, fmt.Sprintf("Ethernet%d", j))
		}

		spec.Switches = append(spec.Switches, sc.SwitchFunc(fmt.Sprintf("bench-switch-%d", i), sc.Partition1, sc.SizeC1Large, ports, sc.SwitchOSSonic2021, apiv2.SwitchReplaceMode_SWITCH_REPLACE_MODE_OPERATIONAL, machineBatches[i]...))
	}

	dc.Create(spec)

	ctx := b.Context()
	store, reads := newCountingStore(dc)

	reads.Store(0)
	b.ResetTimer()
	for b.Loop() {
		sws, err := store.Switch().List(ctx, &apiv2.SwitchQuery{})
		require.NoError(b, err)
		require.Len(b, sws, benchSwitches)
	}

	b.ReportMetric(float64(reads.Load())/float64(b.N), "queries/op")

	require.NoError(b, dc.Assert(nil))
}
