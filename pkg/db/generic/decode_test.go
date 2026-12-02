package generic_test

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	legacy "github.com/metal-stack/metal-apiserver/pkg/test/legacy/metal"
	sc "github.com/metal-stack/metal-apiserver/pkg/test/scenarios"
	"github.com/stretchr/testify/require"
	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
	rencoding "gopkg.in/rethinkdb/rethinkdb-go.v6/encoding"
	"sigs.k8s.io/randfill"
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

func TestDecode_EquivalentToLegacyEntities(t *testing.T) {
	t.Parallel()

	ds, opts, closer := test.StartRethink(t, slog.New(slog.DiscardHandler))
	defer closer()

	session, err := r.Connect(opts)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, session.Close())
	}()

	db := r.DB(opts.Database)

	requireLegacyEquivalent[legacy.IP](t, session, db.Table("ip"), ds.IP())
	requireLegacyEquivalent[legacy.Machine](t, session, db.Table("machine"), ds.Machine())
	requireLegacyEquivalent[legacy.Size](t, session, db.Table("size"), ds.Size())
	requireLegacyEquivalent[legacy.SizeImageConstraint](t, session, db.Table("sizeimageconstraint"), ds.SizeImageConstraint())
	requireLegacyEquivalent[legacy.SizeReservation](t, session, db.Table("sizereservation"), ds.SizeReservation())
	requireLegacyEquivalent[legacy.Partition](t, session, db.Table("partition"), ds.Partition())
	requireLegacyEquivalent[legacy.Network](t, session, db.Table("network"), ds.Network())
	requireLegacyEquivalent[legacy.FilesystemLayout](t, session, db.Table("filesystemlayout"), ds.FilesystemLayout())
	requireLegacyEquivalent[legacy.Image](t, session, db.Table("image"), ds.Image())
	requireLegacyEquivalent[legacy.ProvisioningEventContainer](t, session, db.Table("event"), ds.Event())
	requireLegacyEquivalent[legacy.Switch](t, session, db.Table("switch"), ds.Switch())
	requireLegacyEquivalent[legacy.SwitchStatus](t, session, db.Table("switchstatus"), ds.SwitchStatus())
}

func requireLegacyEquivalent[L any, E generic.Entity](t *testing.T, session *r.Session, table r.Term, s generic.Storage[E]) {
	ctx := t.Context()

	filler := randfill.NewWithSeed(1).NilChance(0).NumElements(1, 3).MaxDepth(6).Funcs(
		func(t *time.Time, c randfill.Continue) {
			*t = time.UnixMilli(c.Int63n(4102444800000)).In(time.FixedZone("+05:30", 5*3600+30*60))
		},
		func(i *uint64, c randfill.Continue) { *i = uint64(c.Int63n(1 << 53)) },
		func(i *int64, c randfill.Continue) { *i = c.Int63n(1 << 53) },
		func(i *uint, c randfill.Continue) { *i = uint(c.Int63n(1 << 53)) },
		func(i *int, c randfill.Continue) { *i = int(c.Int63n(1 << 53)) },
		func(d *time.Duration, c randfill.Continue) { *d = time.Duration(c.Int63n(1 << 53)) },
	)

	for i := range 10 {
		var l L
		if i > 0 {
			filler.Fill(&l)
		}

		doc, err := rencoding.Encode(l)
		require.NoError(t, err)

		id := fmt.Sprintf("e%d", i)
		doc.(map[string]any)["id"] = id

		_, err = table.Insert(doc).RunWrite(session, r.RunOpts{Context: ctx})
		require.NoError(t, err)

		cursor, err := table.Get(id).Run(session, r.RunOpts{Context: ctx})
		require.NoError(t, err)

		var stored L
		require.NoError(t, cursor.One(&stored))

		got, err := s.Get(ctx, id)
		require.NoError(t, err)

		want, err := rencoding.Encode(stored)
		require.NoError(t, err)

		encoded, err := rencoding.Encode(got)
		require.NoError(t, err)

		require.Empty(t, cmp.Diff(want, encoded), "%T %s (-legacy +new)", stored, id)
	}
}
