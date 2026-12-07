package task_test

import (
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestClient_NewIPDeleteTask(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
	)

	type args struct {
		allocationUUID string
		ip             string
		project        string
	}
	tests := []struct {
		name    string
		args    args
		want    any
		wantErr bool
	}{
		{
			name: "simple",
			args: args{
				allocationUUID: "a-uuid",
				ip:             "1.2.3.4",
				project:        "project-a",
			},
			want:    task.IPDeletePayload{AllocationUUID: "a-uuid", IP: "1.2.3.4", Project: "project-a"},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.NewTask(&task.IPDeletePayload{
				AllocationUUID: tt.args.allocationUUID,
				IP:             tt.args.ip,
				Project:        tt.args.project,
			})
			if (err != nil) != tt.wantErr {
				t.Errorf("Client.NewIPDeleteTask() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			var payload task.IPDeletePayload
			err = json.Unmarshal(got.Payload, &payload)
			require.NoError(t, err)
			if !reflect.DeepEqual(payload, tt.want) {
				t.Errorf("Client.NewIPDeleteTask() = %v, want %v", payload, tt.want)
			}
		})
	}
}

func TestClient_NewNetworkDeleteTask(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
	)

	type args struct {
		uuid string
	}
	tests := []struct {
		name    string
		args    args
		want    task.NetworkDeletePayload
		wantErr bool
	}{
		{
			name: "simple",
			args: args{
				uuid: "network-uuid",
			},
			want: task.NetworkDeletePayload{UUID: "network-uuid"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.NewTask(&task.NetworkDeletePayload{
				UUID: tt.args.uuid,
			})
			if (err != nil) != tt.wantErr {
				t.Errorf("Client.NewNetworkDeleteTask() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			var payload task.NetworkDeletePayload
			err = json.Unmarshal(got.Payload, &payload)
			require.NoError(t, err)
			if !reflect.DeepEqual(payload, tt.want) {
				t.Errorf("Client.NewNetworkDeleteTask() = %v, want %v", payload, tt.want)
			}
		})
	}
}

func TestClient_NewMachineDeleteTask(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
	)

	type args struct {
		uuid           string
		allocationUUID string
	}
	tests := []struct {
		name    string
		args    args
		want    task.MachineDecommissionPayload
		wantErr bool
	}{
		{
			name: "simple with machine uuid",
			args: args{
				uuid: "machine-uuid",
			},
			want: task.MachineDecommissionPayload{UUID: "machine-uuid"},
		},
		{
			name: "simple with allocation uuid",
			args: args{
				allocationUUID: "allocation-uuid",
			},
			want: task.MachineDecommissionPayload{AllocationUUID: "allocation-uuid"},
		},
		{
			name: "simple with allocation and machine uuid",
			args: args{
				uuid:           "machine-uuid",
				allocationUUID: "allocation-uuid",
			},
			want: task.MachineDecommissionPayload{UUID: "machine-uuid", AllocationUUID: "allocation-uuid"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.NewTask(&task.MachineDecommissionPayload{
				UUID:           tt.args.uuid,
				AllocationUUID: tt.args.allocationUUID,
			})
			if (err != nil) != tt.wantErr {
				t.Errorf("Client.NewMachineDeleteTask() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			var payload task.MachineDecommissionPayload
			err = json.Unmarshal(got.Payload, &payload)
			require.NoError(t, err)
			if !reflect.DeepEqual(payload, tt.want) {
				t.Errorf("Client.NewMachineDeleteTask() = %v, want %v", payload, tt.want)
			}
		})
	}
}

func TestClient_Informers(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
	)

	task, err := c.NewTask(&task.MachineDecommissionPayload{
		UUID:           "machine-uuid",
		AllocationUUID: "allocation-uuid",
	})
	require.NoError(t, err)

	qs, err := c.GetQueues()
	require.NoError(t, err)
	require.NotEmpty(t, qs)

	taskInfo, err := c.GetTaskInfo("default", task.ID)
	require.NoError(t, err)
	require.NotNil(t, taskInfo)

	taskList, _, err := c.List(nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, taskList, 1)
	require.Equal(t, taskInfo.ID, taskList[0].ID)

}

func TestClient_ListPaging(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
		ptr = func(i uint32) *uint32 { return &i }
	)

	// 4 tasks in queue "default", 3 tasks in queue "other"
	for i := range 7 {
		var opts []asynq.Option
		if i >= 4 {
			opts = append(opts, asynq.Queue("other"))
		}
		_, err := c.NewTask(&task.MachineDecommissionPayload{UUID: "machine-uuid"}, opts...)
		require.NoError(t, err)
	}

	all, next, err := c.List(nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, all, 7)
	require.Nil(t, next)

	ids := func(tasks []*asynq.TaskInfo) []string {
		var res []string
		for _, t := range tasks {
			res = append(res, t.ID)
		}
		return res
	}

	tests := []struct {
		name  string
		queue *string
		count *uint32
		page  *uint32
		want  []*asynq.TaskInfo
		next  *uint32
	}{
		{name: "no count returns all", page: ptr(3), want: all},
		{name: "zero count returns all", count: ptr(0), want: all},
		{name: "first page without page", count: ptr(3), want: all[0:3], next: ptr(2)},
		{name: "page zero is first page", count: ptr(3), page: ptr(0), want: all[0:3], next: ptr(2)},
		{name: "first page", count: ptr(3), page: ptr(1), want: all[0:3], next: ptr(2)},
		{name: "second page spans queues", count: ptr(3), page: ptr(2), want: all[3:6], next: ptr(3)},
		{name: "last partial page", count: ptr(3), page: ptr(3), want: all[6:7]},
		{name: "last full page has no next page", count: ptr(7), want: all},
		{name: "page beyond end", count: ptr(3), page: ptr(4), want: nil},
		{name: "count larger than total", count: ptr(100), want: all},
		{name: "single item pages", count: ptr(1), page: ptr(5), want: all[4:5], next: ptr(6)},
		{name: "last single item page", count: ptr(1), page: ptr(7), want: all[6:7]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, next, err := c.List(tt.queue, tt.count, tt.page)
			require.NoError(t, err)
			require.Equal(t, ids(tt.want), ids(got))
			require.Equal(t, tt.next, next)
		})
	}

	t.Run("iterate all pages", func(t *testing.T) {
		var (
			collected []*asynq.TaskInfo
			page      *uint32
		)
		for {
			got, next, err := c.List(nil, ptr(2), page)
			require.NoError(t, err)
			collected = append(collected, got...)
			if next == nil {
				break
			}
			page = next
		}
		require.Equal(t, ids(all), ids(collected))
	})

	t.Run("paging within queue", func(t *testing.T) {
		q := "default"
		queueAll, _, err := c.List(&q, nil, nil)
		require.NoError(t, err)
		require.Len(t, queueAll, 4)

		got, next, err := c.List(&q, ptr(3), ptr(1))
		require.NoError(t, err)
		require.Equal(t, ids(queueAll[0:3]), ids(got))
		require.Equal(t, ptr(2), next)

		got, next, err = c.List(&q, ptr(3), ptr(2))
		require.NoError(t, err)
		require.Equal(t, ids(queueAll[3:4]), ids(got))
		require.Nil(t, next)
	})
}
