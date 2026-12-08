package lease_test

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/metal-stack/metal-apiserver/pkg/async/lease"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/stretchr/testify/require"
)

func Test_lease(t *testing.T) {
	t.Parallel()
	var (
		log = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx = t.Context()
	)

	_, vc, _, closer := test.StartValkey(t)
	defer closer()

	c := lease.New(log, vc, lease.Config{TTL: 2 * time.Second, RenewInterval: 50 * time.Millisecond})

	first, err := c.Acquire(ctx, "test")
	require.NoError(t, err)

	other, err := c.Acquire(ctx, "other")
	require.NoError(t, err)

	select {
	case <-first.Lost():
		t.Fatal("first lease must not be lost yet")
	case <-time.After(300 * time.Millisecond):
	}

	second, err := c.Acquire(ctx, "test")
	require.NoError(t, err)

	select {
	case <-first.Lost():
	case <-time.After(3 * time.Second):
		t.Fatal("first lease was not lost after second acquisition")
	}

	require.False(t, first.Release(ctx))

	select {
	case <-second.Lost():
		t.Fatal("release of a lost lease must not affect the current holder")
	case <-other.Lost():
		t.Fatal("lease with different id must not be lost")
	case <-time.After(300 * time.Millisecond):
	}

	require.True(t, second.Release(ctx))
	require.True(t, other.Release(ctx))

	select {
	case <-second.Lost():
		t.Fatal("own release must not signal lost")
	case <-time.After(300 * time.Millisecond):
	}
}

func Test_lease_expires(t *testing.T) {
	t.Parallel()
	var (
		log = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx = t.Context()
	)

	_, vc, _, closer := test.StartValkey(t)
	defer closer()

	c := lease.New(log, vc, lease.Config{TTL: time.Second, RenewInterval: time.Hour})

	l, err := c.Acquire(ctx, "test")
	require.NoError(t, err)

	time.Sleep(1500 * time.Millisecond)

	require.False(t, l.Release(ctx))
}
