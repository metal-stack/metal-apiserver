package generic

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/avast/retry-go/v4"
	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
)

type dataStoreOption any

type vrfPoolRange struct {
	min, max uint
}

func VrfPoolRange(min, max uint) dataStoreOption {
	return &vrfPoolRange{
		min: min,
		max: max,
	}
}

type asnPoolRange struct {
	min, max uint
}

func AsnPoolRange(min, max uint) dataStoreOption {
	return &asnPoolRange{
		min: min,
		max: max,
	}
}

func Initialize(ctx context.Context, log *slog.Logger, opts r.ConnectOpts, dsOpts ...dataStoreOption) (*datastore, error) {
	db := r.DB(opts.Database)

	session, err := r.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("unable to connect to database: %w", err)
	}

	log.Info("creating / updating runtime user metal")

	_, err = r.DB("rethinkdb").Table("users").Insert(map[string]any{"id": demotedUser, "password": opts.Password}, r.InsertOpts{
		Conflict: "update",
	}).RunWrite(session, r.RunOpts{Context: ctx})
	if err != nil {
		return nil, fmt.Errorf("unable to ensure runtime user metal: %w", err)
	}

	log.Info("initializing database", "database", opts.Database)

	err = r.DBList().Contains(opts.Database).Do(func(row r.Term) r.Term {
		return r.Branch(row, nil, r.DBCreate(opts.Database))
	}).Exec(session, r.ExecOpts{Context: ctx})
	if err != nil {
		return nil, fmt.Errorf("cannot create database: %w", err)
	}

	log.Info("ensuring demoted user can read and write")

	// sometimes it needs a bit until rethinkdb really has the database available
	// (especially when running CI tests), so we just retry for a short period of time
	err = retry.Do(
		func() error {
			_, err = db.Grant(demotedUser, map[string]any{"read": true, "write": true}).RunWrite(session, r.RunOpts{Context: ctx})
			if err != nil {
				return fmt.Errorf("unable to grant read / write permissions to metal user on database %s: %w", opts.Database, err)
			}

			return nil
		},
		retry.Attempts(10),
		retry.MaxDelay(100*time.Millisecond),
		retry.LastErrorOnly(true),
	)
	if err != nil {
		return nil, err
	}

	_, err = r.DB("rethinkdb").Grant(demotedUser, map[string]any{"read": true}).RunWrite(session, r.RunOpts{Context: ctx})
	if err != nil {
		return nil, fmt.Errorf("unable to grant read / write permissions to metal user on rethinkdb database: %w", err)
	}

	log.Info("initializing tables")

	ds, err := New(log, opts, dsOpts...)
	if err != nil {
		return nil, fmt.Errorf("unable to create datastore: %w", err)
	}

	ds.queryExecutor = session // the metal user cannot create tables

	err = ds.createTable(ctx, migrationTableName)
	if err != nil {
		return nil, fmt.Errorf("cannot create migration table: %w", err)
	}

	err = ds.createTable(ctx, sharedMutexTableName)
	if err != nil {
		return nil, fmt.Errorf("cannot create shared mutex table: %w", err)
	}

	err = ds.createTable(ctx, leaseTableName)
	if err != nil {
		return nil, fmt.Errorf("cannot create lease table: %w", err)
	}

	for _, tableName := range ds.tableNames {
		if err := ds.createTable(ctx, tableName); err != nil {
			return nil, fmt.Errorf("cannot create %s table: %w", tableName, err)
		}
	}

	ds.log.Info("waiting for tables to be ready")

	// be graceful after table creation and wait until ready
	res, err := db.Wait().Run(session, r.RunOpts{Context: ctx})
	if err != nil {
		return nil, fmt.Errorf("unable to wait for database creation")
	}
	defer func() {
		if err := res.Close(); err != nil {
			ds.log.Error("unable to close database connection", "error", err)
		}
	}()

	ds.log.Info("initializing pools")

	if err := ds.asnPool.initialize(); err != nil {
		return nil, fmt.Errorf("unable to initialize asn pool: %w", err)
	}
	if err := ds.vrfPool.initialize(); err != nil {
		return nil, fmt.Errorf("unable to initialize vrf pool: %w", err)
	}

	ds.log.Info("database init complete")

	return ds, nil
}

func (ds *datastore) createTable(ctx context.Context, tableName string) error {
	ds.log.Info("init table", "db", ds.dbname, "table", tableName)

	err := r.DB(ds.dbname).TableList().Contains(tableName).Do(func(row r.Term) r.Term {
		return r.Branch(row, nil, r.DB(ds.dbname).TableCreate(tableName, r.TableCreateOpts{Shards: 1, Replicas: 1}))
	}).Exec(ds.queryExecutor, r.ExecOpts{Context: ctx})
	if err != nil {
		return fmt.Errorf("cannot create table %s: %w", tableName, err)
	}

	return nil
}
