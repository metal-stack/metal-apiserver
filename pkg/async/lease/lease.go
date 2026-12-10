package lease

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"uuid"

	valkeygo "github.com/valkey-io/valkey-go"
)

const (
	keyPrefix = "lease:"

	defaultTTL           = 30 * time.Second
	defaultRenewInterval = 5 * time.Second
)

type (
	Config struct {
		TTL           time.Duration
		RenewInterval time.Duration
	}

	Client struct {
		log           *slog.Logger
		client        valkeygo.Client
		ttl           time.Duration
		renewInterval time.Duration
	}

	Lease struct {
		c       *Client
		key     string
		holder  string
		lost    chan struct{}
		cancel  context.CancelFunc
		stopped chan struct{}
		release sync.Once
		held    bool
	}
)

func New(log *slog.Logger, client valkeygo.Client, config Config) *Client {
	c := &Client{
		log:           log,
		client:        client,
		ttl:           config.TTL,
		renewInterval: config.RenewInterval,
	}

	if c.ttl <= 0 {
		c.ttl = defaultTTL
	}
	if c.renewInterval <= 0 {
		c.renewInterval = defaultRenewInterval
	}

	return c
}

// Acquire acquires the lease with the given id, taking it over from any current holder.
// The previous holder notices the takeover at its next renewal and is notified through its Lost channel.
// A lease expires after the configured TTL if its holder stops renewing it, e.g. because the process died.
func (c *Client) Acquire(ctx context.Context, id string) (*Lease, error) {
	var (
		key    = keyPrefix + id
		holder = uuid.NewV7().String()
	)

	err := c.client.Do(ctx,
		c.client.B().
			Set().Key(key).Value(holder).
			Px(c.ttl).Build(),
	).Error()
	if err != nil {
		return nil, err
	}

	renewCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	l := &Lease{
		c:       c,
		key:     key,
		holder:  holder,
		lost:    make(chan struct{}),
		cancel:  cancel,
		stopped: make(chan struct{}),
	}

	go l.renewLoop(renewCtx)

	c.log.Debug("lease acquired", "key", key, "holder", holder)

	return l, nil
}

// Lost is closed when the lease was taken over by someone else or could not be renewed before it expired.
// It is not closed by Release.
func (l *Lease) Lost() <-chan struct{} {
	return l.lost
}

// Release stops renewing the lease and deletes it if it is still held by this holder.
// It returns whether the lease was still held at the time of release.
func (l *Lease) Release(ctx context.Context) bool {
	l.release.Do(func() {
		l.cancel()
		<-l.stopped

		deleted, err := l.c.client.Do(ctx,
			l.c.client.B().
				Delifeq().Key(l.key).Value(l.holder).Build(),
		).AsInt64()
		if err != nil {
			l.c.log.Error("unable to release lease", "key", l.key, "error", err)
			return
		}

		l.held = deleted == 1
	})

	return l.held
}

func (l *Lease) renewLoop(ctx context.Context) {
	defer close(l.stopped)

	var (
		ticker      = time.NewTicker(l.c.renewInterval)
		lastRenewed = time.Now()
	)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			err := l.c.client.Do(ctx,
				l.c.client.B().
					Set().Key(l.key).Value(l.holder).
					Ifeq(l.holder).
					PxMilliseconds(l.c.ttl.Milliseconds()).Build(),
			).Error()
			if valkeygo.IsValkeyNil(err) {
				l.c.log.Debug("lease lost", "key", l.key, "holder", l.holder)
				close(l.lost)
				return
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}

				l.c.log.Error("unable to renew lease", "key", l.key, "error", err)

				if time.Since(lastRenewed) >= l.c.ttl {
					l.c.log.Debug("lease expired because it could not be renewed", "key", l.key, "holder", l.holder)
					close(l.lost)
					return
				}

				continue
			}

			lastRenewed = time.Now()

		case <-ctx.Done():
			return
		}
	}
}
