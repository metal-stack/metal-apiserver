package generic_test

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/stretchr/testify/require"
)

func Test_lease(t *testing.T) {
	t.Parallel()
	var (
		log = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx = t.Context()
	)

	ds, _, rethinkCloser := test.StartRethink(t, log)
	defer func() {
		rethinkCloser()
	}()

	first, err := ds.AcquireLease(ctx, "test")
	require.NoError(t, err)

	other, err := ds.AcquireLease(ctx, "other")
	require.NoError(t, err)

	select {
	case <-first.Lost():
		t.Fatal("first lease must not be lost yet")
	case <-time.After(300 * time.Millisecond):
	}

	second, err := ds.AcquireLease(ctx, "test")
	require.NoError(t, err)

	select {
	case <-first.Lost():
	case <-time.After(3 * time.Second):
		t.Fatal("first lease was not lost after second acquisition")
	}

	first.Release(ctx)

	select {
	case <-second.Lost():
		t.Fatal("release of a lost lease must not affect the current holder")
	case <-other.Lost():
		t.Fatal("lease with different id must not be lost")
	case <-time.After(300 * time.Millisecond):
	}

	second.Release(ctx)
	other.Release(ctx)

	select {
	case <-second.Lost():
		t.Fatal("own release must not signal lost")
	case <-time.After(300 * time.Millisecond):
	}
}
