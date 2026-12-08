package generic

import (
	"context"
	"sync"
	"time"

	"uuid"

	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
	rencoding "gopkg.in/rethinkdb/rethinkdb-go.v6/encoding"
)

const leaseTableName = "lease"

type (
	Lease struct {
		ds      *datastore
		table   r.Term
		id      string
		holder  string
		lost    chan struct{}
		cancel  context.CancelFunc
		release sync.Once
	}

	leaseDoc struct {
		ID         string    `rethinkdb:"id"`
		Holder     string    `rethinkdb:"holder"`
		AcquiredAt time.Time `rethinkdb:"acquired_at"`
	}
)

// AcquireLease acquires the lease with the given id, taking it over from any current holder.
// The previous holder is notified through its Lost channel.
//
// Leases do not expire yet. If a holder dies without releasing, its lease document stays
// in the database until the next AcquireLease with the same id replaces it. This is fine
// for the current use cases because acquiring never waits for a lease to become free, so a
// stale lease never blocks anyone.
func (ds *datastore) AcquireLease(ctx context.Context, id string) (*Lease, error) {
	var (
		table  = r.DB(ds.dbname).Table(leaseTableName)
		holder = uuid.NewV7().String()
	)

	_, err := table.Insert(&leaseDoc{
		ID:         id,
		Holder:     holder,
		AcquiredAt: time.Now(),
	}, r.InsertOpts{
		Conflict: "replace",
	}).RunWrite(ds.queryExecutor, r.RunOpts{Context: ctx})
	if err != nil {
		return nil, err
	}

	watchCtx, cancel := context.WithCancel(ctx)

	cursor, err := table.Get(id).Changes(r.ChangesOpts{
		IncludeInitial: true,
	}).Run(ds.queryExecutor, r.RunOpts{Context: watchCtx})
	if err != nil {
		cancel()
		return nil, err
	}

	l := &Lease{
		ds:     ds,
		table:  table,
		id:     id,
		holder: holder,
		lost:   make(chan struct{}),
		cancel: cancel,
	}

	go l.watch(watchCtx, cursor)

	ds.log.Debug("lease acquired", "id", id, "holder", holder)

	return l, nil
}

func (l *Lease) Lost() <-chan struct{} {
	return l.lost
}

func (l *Lease) Release(ctx context.Context) {
	l.release.Do(func() {
		l.cancel()

		_, err := l.table.Get(l.id).Replace(func(row r.Term) any {
			return r.Branch(row.Eq(nil), nil, r.Branch(row.Field("holder").Eq(l.holder), nil, row))
		}).RunWrite(l.ds.queryExecutor, r.RunOpts{Context: ctx})
		if err != nil {
			l.ds.log.Error("unable to release lease", "id", l.id, "error", err)
		}
	})
}

func (l *Lease) watch(ctx context.Context, cursor *r.Cursor) {
	defer func() {
		if err := cursor.Close(); err != nil {
			l.ds.log.Error("error while closing lease cursor", "id", l.id, "error", err)
		}
	}()

	changes := make(chan r.ChangeResponse)
	cursor.Listen(changes)

	for {
		select {
		case change, ok := <-changes:
			if !ok {
				if ctx.Err() == nil {
					close(l.lost)
				}
				return
			}

			var doc *leaseDoc
			if err := rencoding.Decode(&doc, change.NewValue); err != nil {
				l.ds.log.Error("unable to decode lease", "id", l.id, "error", err)
				close(l.lost)
				return
			}

			if doc != nil && doc.Holder == l.holder {
				continue
			}

			l.ds.log.Debug("lease lost", "id", l.id, "holder", l.holder)
			close(l.lost)
			return

		case <-ctx.Done():
			return
		}
	}
}
