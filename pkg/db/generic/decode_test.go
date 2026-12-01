package generic_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/stretchr/testify/require"
	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
)

func TestDecode_EquivalentToRethinkDBDriver_Allocations(t *testing.T) {
	t.Parallel()

	dc := test.NewDatacenter(t)
	defer dc.Close()
	dc.Create(&sc.DatacenterWithAllocations)

	requireAllTablesDecodeEquivalent(t, dc)
}

func TestDecode_EquivalentToRethinkDBDriver_Switches(t *testing.T) {
	t.Parallel()

	dc := test.NewDatacenter(t)
	defer dc.Close()
	dc.Create(&sc.SwitchesWithMachinesDatacenter)

	requireAllTablesDecodeEquivalent(t, dc)
}

func requireAllTablesDecodeEquivalent(t *testing.T, dc *test.Datacenter) {
	ds := dc.GetTestStore().GetDatastore()

	_, opts, _ := test.StartRethink(t, dc.GetTestStore().GetLogger())
	session, err := r.Connect(opts)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, session.Close())
	}()

	db := r.DB(opts.Database)

	requireDecodeEquivalent(t, session, db.Table("ip"), ds.IP())
	requireDecodeEquivalent(t, session, db.Table("machine"), ds.Machine())
	requireDecodeEquivalent(t, session, db.Table("size"), ds.Size())
	requireDecodeEquivalent(t, session, db.Table("sizeimageconstraint"), ds.SizeImageConstraint())
	requireDecodeEquivalent(t, session, db.Table("sizereservation"), ds.SizeReservation())
	requireDecodeEquivalent(t, session, db.Table("partition"), ds.Partition())
	requireDecodeEquivalent(t, session, db.Table("network"), ds.Network())
	requireDecodeEquivalent(t, session, db.Table("filesystemlayout"), ds.FilesystemLayout())
	requireDecodeEquivalent(t, session, db.Table("image"), ds.Image())
	requireDecodeEquivalent(t, session, db.Table("switch"), ds.Switch())
	requireDecodeEquivalent(t, session, db.Table("switchstatus"), ds.SwitchStatus())
	requireDecodeEquivalent(t, session, db.Table("event"), ds.Event())
}

func requireDecodeEquivalent[E generic.Entity](t *testing.T, session *r.Session, table r.Term, s generic.Storage[E]) {
	ctx := t.Context()

	cursor, err := table.Run(session, r.RunOpts{Context: ctx})
	require.NoError(t, err)

	var want []E
	require.NoError(t, cursor.All(&want))

	got, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, got, len(want), "%T", s)

	byID := map[string]E{}
	for _, e := range want {
		byID[e.GetID()] = e
	}

	for _, e := range got {
		if diff := cmp.Diff(byID[e.GetID()], e); diff != "" {
			t.Errorf("%T: list of %s differs from rethinkdb driver decoding (-driver +list):\n%s", s, e.GetID(), diff)
		}

		single, err := s.Get(ctx, e.GetID())
		require.NoError(t, err)
		if diff := cmp.Diff(byID[e.GetID()], single); diff != "" {
			t.Errorf("%T: get of %s differs from rethinkdb driver decoding (-driver +get):\n%s", s, e.GetID(), diff)
		}
	}
}
