package q_test

import (
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	_ "github.com/lib/pq"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic/pg"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic/pg/q"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/stretchr/testify/require"
)

func TestByIDsPostgres(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, closer := test.StartPostgres(t, log)
	defer closer()

	repo, err := pg.NewGenericRepository[*metal.Machine](log, db)
	require.NoError(t, err)

	ctx := t.Context()

	for _, id := range []string{"a", "b", "c", "d"} {
		require.NoError(t, repo.Create(ctx, id, &metal.Machine{ID: id, PartitionID: "p-" + id}))
	}

	ids := func(filters []pg.QueryFilter) []string {
		t.Helper()
		var res []string
		for _, m := range queryData(t, ctx, repo, filters) {
			res = append(res, m.ID)
		}
		slices.SortFunc(res, strings.Compare)
		return res
	}

	tests := []struct {
		name    string
		filters []pg.QueryFilter
		want    []string
	}{
		{
			name:    "single id",
			filters: q.ByIDs("a"),
			want:    []string{"a"},
		},
		{
			name:    "multiple ids, duplicates and missing ids",
			filters: q.ByIDs("c", "a", "a", "x"),
			want:    []string{"a", "c"},
		},
		{
			name:    "combined with a subsequent filter",
			filters: append(q.ByIDs("a", "b", "c"), pg.QueryFilter{Path: pg.SelectorPath[*metal.Machine]("PartitionID"), Op: "=", Value: "p-b"}),
			want:    []string{"b"},
		},
		{
			name:    "empty ids",
			filters: q.ByIDs(),
			want:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ids(tt.filters))
		})
	}
}

func TestIPProjectsFilterPostgres(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, closer := test.StartPostgres(t, log)
	defer closer()

	repo, err := pg.NewGenericRepository[*metal.IP](log, db)
	require.NoError(t, err)

	ctx := t.Context()

	for _, ip := range []*metal.IP{
		{IPAddress: "10.0.0.1", ProjectID: "p1"},
		{IPAddress: "10.0.0.2", ProjectID: "p2"},
		{IPAddress: "10.0.0.3", ProjectID: "p3"},
	} {
		require.NoError(t, repo.Create(ctx, ip.IPAddress, ip))
	}

	addresses := func(projects ...string) []string {
		t.Helper()
		var res []string
		for _, ip := range queryData(t, ctx, repo, q.IPProjectsFilter(projects)) {
			res = append(res, ip.IPAddress)
		}
		slices.SortFunc(res, strings.Compare)
		return res
	}

	require.Equal(t, []string{"10.0.0.1"}, addresses("p1"))
	require.Equal(t, []string{"10.0.0.1", "10.0.0.3"}, addresses("p1", "p3"))
	require.Nil(t, addresses("unknown"))
	require.Nil(t, addresses())
}

func TestProjectFirewallsFilterPostgres(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, closer := test.StartPostgres(t, log)
	defer closer()

	repo, err := pg.NewGenericRepository[*metal.Machine](log, db)
	require.NoError(t, err)

	ctx := t.Context()

	for _, m := range []*metal.Machine{
		{ID: "fw-p1", Allocation: &metal.MachineAllocation{Project: "p1", Role: metal.RoleFirewall}},
		{ID: "fw-p2", Allocation: &metal.MachineAllocation{Project: "p2", Role: metal.RoleFirewall}},
		{ID: "m-p1", Allocation: &metal.MachineAllocation{Project: "p1", Role: metal.RoleMachine}},
		{ID: "unallocated"},
	} {
		require.NoError(t, repo.Create(ctx, m.ID, m))
	}

	firewalls := func(projects ...string) []string {
		t.Helper()
		var res []string
		for _, m := range queryData(t, ctx, repo, q.ProjectFirewallsFilter(projects)) {
			res = append(res, m.ID)
		}
		slices.SortFunc(res, strings.Compare)
		return res
	}

	require.Equal(t, []string{"fw-p1"}, firewalls("p1"))
	require.Equal(t, []string{"fw-p1", "fw-p2"}, firewalls("p1", "p2"))
	require.Nil(t, firewalls("p3"))
	require.Nil(t, firewalls())
}
