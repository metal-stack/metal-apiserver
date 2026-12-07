package task

import (
	"testing"
	"time"

	"uuid"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func Test_filterTasks(t *testing.T) {
	var (
		now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

		created3h  = uuidV7At(t, now.Add(-3*time.Hour))
		created2h  = uuidV7At(t, now.Add(-2*time.Hour))
		created10m = uuidV7At(t, now.Add(-10*time.Minute))
		created1m  = uuidV7At(t, now.Add(-time.Minute))
	)

	newTasks := func() []*asynq.TaskInfo {
		return []*asynq.TaskInfo{
			// creation time is taken from the uuidv7 task id
			{ID: created2h, State: asynq.TaskStateCompleted, CompletedAt: now.Add(-time.Minute)},
			{ID: created10m, State: asynq.TaskStateActive},
			{ID: created3h, State: asynq.TaskStateRetry, LastFailedAt: now.Add(-time.Minute), NextProcessAt: now.Add(time.Minute)},
			{ID: created1m, State: asynq.TaskStatePending, NextProcessAt: now.Add(-time.Minute)},
			// no uuidv7, falls back to the latest timestamp of the task
			{ID: "archived-1d", State: asynq.TaskStateArchived, LastFailedAt: now.Add(-24 * time.Hour)},
			{ID: "active", State: asynq.TaskStateActive},
		}
	}

	all := []string{"active", created1m, created10m, created2h, created3h, "archived-1d"}

	tests := []struct {
		name string
		opts *ListOpts
		want []string
	}{
		{
			name: "no restrictions returns all sorted newest first",
			opts: &ListOpts{},
			want: all,
		},
		{
			name: "count",
			opts: &ListOpts{Count: new(uint32(2))},
			want: []string{"active", created1m},
		},
		{
			name: "count larger than result",
			opts: &ListOpts{Count: new(uint32(100))},
			want: all,
		},
		{
			name: "since",
			opts: &ListOpts{Since: new(150 * time.Minute)},
			want: []string{"active", created1m, created10m, created2h},
		},
		{
			name: "since fires before count",
			opts: &ListOpts{Since: new(time.Hour), Count: new(uint32(5))},
			want: []string{"active", created1m, created10m},
		},
		{
			name: "count fires before since",
			opts: &ListOpts{Since: new(48 * time.Hour), Count: new(uint32(1))},
			want: []string{"active"},
		},
		{
			name: "count zero",
			opts: &ListOpts{Count: new(uint32(0))},
			want: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterTasks(newTasks(), tt.opts, now)

			ids := []string{}
			for _, task := range got {
				ids = append(ids, task.ID)
			}

			require.Equal(t, tt.want, ids)
		})
	}
}

func Test_uuidV7Time(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	id := uuid.NewV7().String()
	after := time.Now()

	created, ok := uuidV7Time(id)
	require.True(t, ok)
	require.False(t, created.Before(before), "%s is before %s", created, before)
	require.False(t, created.After(after), "%s is after %s", created, after)

	_, ok = uuidV7Time(uuid.NewV4().String())
	require.False(t, ok)

	_, ok = uuidV7Time("not-a-uuid")
	require.False(t, ok)
}

// uuidV7At returns a uuidv7 with the given creation time.
func uuidV7At(t *testing.T, ts time.Time) string {
	t.Helper()

	u := uuid.NewV7()
	ms := ts.UnixMilli()
	for i := range 6 {
		u[i] = byte(ms >> (8 * (5 - i)))
	}

	created, ok := uuidV7Time(u.String())
	require.True(t, ok)
	require.True(t, created.Equal(ts))

	return u.String()
}
