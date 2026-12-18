package generic

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
)

const demotedUser = "metal"

// rethinkStorage satisfies the neutral Entity Storage port.
var _ Storage[*metal.IP] = (*rethinkStorage[*metal.IP])(nil)

type (
	datastore struct {
		log           *slog.Logger
		queryExecutor r.QueryExecutor
		dbname        string

		ip                  *rethinkStorage[*metal.IP]
		machine             *rethinkStorage[*metal.Machine]
		event               *rethinkStorage[*metal.ProvisioningEventContainer]
		size                *rethinkStorage[*metal.Size]
		sizeImageConstraint *rethinkStorage[*metal.SizeImageConstraint]
		sizeReservation     *rethinkStorage[*metal.SizeReservation]
		partition           *rethinkStorage[*metal.Partition]
		network             *rethinkStorage[*metal.Network]
		fsl                 *rethinkStorage[*metal.FilesystemLayout]
		image               *rethinkStorage[*metal.Image]
		sw                  *rethinkStorage[*metal.Switch]
		switchStatus        *rethinkStorage[*metal.SwitchStatus]
		environment         *rethinkStorage[*metal.Environment]

		asnPool *integerPool
		vrfPool *integerPool

		sharedMutex *sharedMutex

		tableNames []string
	}
)

func New(log *slog.Logger, opts r.ConnectOpts, dsOpts ...dataStoreOption) (*datastore, error) {
	// the datastore runs with the metal user (not admin user) that cannot write during migrations
	opts.Username = demotedUser
	log = log.WithGroup("datastore")

	log.Info("create rethinkdb client", "addresses", opts.Addresses, "dbname", opts.Database, "user", opts.Username)

	session, err := r.Connect(opts)
	if err != nil {
		return nil, err
	}

	ds := &datastore{
		log:           log,
		queryExecutor: session,
		dbname:        opts.Database,
	}

	ds.ip = newStorage[*metal.IP](ds, "ip")
	ds.machine = newStorage[*metal.Machine](ds, "machine")
	ds.size = newStorage[*metal.Size](ds, "size")
	ds.sizeImageConstraint = newStorage[*metal.SizeImageConstraint](ds, "sizeimageconstraint")
	ds.sizeReservation = newStorage[*metal.SizeReservation](ds, "sizereservation")
	ds.partition = newStorage[*metal.Partition](ds, "partition")
	ds.network = newStorage[*metal.Network](ds, "network")
	ds.fsl = newStorage[*metal.FilesystemLayout](ds, "filesystemlayout")
	ds.image = newStorage[*metal.Image](ds, "image")
	ds.event = newStorage[*metal.ProvisioningEventContainer](ds, "event")
	ds.sw = newStorage[*metal.Switch](ds, "switch")
	ds.switchStatus = newStorage[*metal.SwitchStatus](ds, "switchstatus")
	ds.environment = newStorage[*metal.Environment](ds, "environment")

	var (
		vrfMin  = uint(1)
		vrfMax  = uint(131072)
		asnMin  = uint(1)
		asnMax  = uint(131072)
		mtxOpts []mutexOpt
	)

	for _, opt := range dsOpts {
		switch o := opt.(type) {
		case *vrfPoolRange:
			vrfMin = o.min
			vrfMax = o.max
		case *asnPoolRange:
			asnMin = o.min
			asnMax = o.max
		case *mutexOptCheckInterval:
			mtxOpts = append(mtxOpts, o)
		default:
			return nil, fmt.Errorf("unknown datastore opt: %T", opt)
		}
	}

	ds.asnPool = newIntegerPool(ds, asnIntegerPool, "asnpool", asnMin, asnMax)
	ds.vrfPool = newIntegerPool(ds, vrfIntegerPool, "integerpool", vrfMin, vrfMax)

	ds.sharedMutex, err = newSharedMutex(context.Background(), log, session, mtxOpts...)
	if err != nil {
		return nil, fmt.Errorf("unable to create shared mutex: %w", err)
	}

	return ds, nil
}

func (ds *datastore) Version(ctx context.Context) (string, error) {
	cursor, err := r.DB("rethinkdb").Table("server_status").Field("process").Field("version").Run(ds.queryExecutor, r.RunOpts{Context: ctx})
	if err != nil {
		return "", err
	}

	var version string

	err = cursor.One(&version)
	if err != nil {
		return "", err
	}

	return version, nil
}

func (ds *datastore) Lock(ctx context.Context, key string, opts ...lockOpt) error {
	return ds.sharedMutex.lock(ctx, key, opts...)
}

func (ds *datastore) Unlock(ctx context.Context, key string, opts ...lockOpt) {
	ds.sharedMutex.unlock(ctx, key)
}

func (ds *datastore) IP() Storage[*metal.IP] {
	return ds.ip
}

func (ds *datastore) Machine() Storage[*metal.Machine] {
	return ds.machine
}

func (ds *datastore) Size() Storage[*metal.Size] {
	return ds.size
}

func (ds *datastore) SizeImageConstraint() Storage[*metal.SizeImageConstraint] {
	return ds.sizeImageConstraint
}

func (ds *datastore) SizeReservation() Storage[*metal.SizeReservation] {
	return ds.sizeReservation
}

func (ds *datastore) Partition() Storage[*metal.Partition] {
	return ds.partition
}

func (ds *datastore) Network() Storage[*metal.Network] {
	return ds.network
}

func (ds *datastore) FilesystemLayout() Storage[*metal.FilesystemLayout] {
	return ds.fsl
}

func (ds *datastore) Image() Storage[*metal.Image] {
	return ds.image
}

func (ds *datastore) Switch() Storage[*metal.Switch] {
	return ds.sw
}

func (ds *datastore) SwitchStatus() Storage[*metal.SwitchStatus] {
	return ds.switchStatus
}

func (ds *datastore) Event() Storage[*metal.ProvisioningEventContainer] {
	return ds.event
}

func (ds *datastore) Environment() Storage[*metal.Environment] {
	return ds.environment
}

func (ds *datastore) AsnPool() *integerPool {
	return ds.asnPool
}

func (ds *datastore) VrfPool() *integerPool {
	return ds.vrfPool
}

func (ds *datastore) GetTableNames() []string {
	return ds.tableNames
}
