package task_test

import (
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/errorutil"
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

	newTask, err := c.NewTask(&task.MachineDecommissionPayload{
		UUID:           "machine-uuid",
		AllocationUUID: "allocation-uuid",
	})
	require.NoError(t, err)

	qs, err := c.GetQueues()
	require.NoError(t, err)
	require.NotEmpty(t, qs)

	taskInfo, err := c.GetTaskInfo(task.DefaultQueueName, newTask.ID)
	require.NoError(t, err)
	require.NotNil(t, taskInfo)

	taskList, err := c.List(nil)
	require.NoError(t, err)
	require.Len(t, taskList, 1)
	require.Equal(t, taskInfo.ID, taskList[0].ID)

}

func TestClient_WatchForTaskSuccess_TaskIsStillRunning(t *testing.T) {
	var (
		log = slog.Default()
		r   = miniredis.RunT(t)
		rc  = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c   = task.NewClient(log, rc)
	)

	info, err := c.NewTask(&task.IPDeletePayload{AllocationUUID: "a-uuid"})
	require.NoError(t, err)

	_, err = c.WatchForTaskSuccess(t.Context(), &task.WatchConfig{Timeout: new(300 * time.Millisecond)}, info.Queue, info.ID)
	require.ErrorIs(t, err, task.ErrTaskIsStillRunning)
	require.True(t, errorutil.IsCodeDeadlineExceeded(err))
}

func TestClient_WatchForTaskSuccess_TaskFailed(t *testing.T) {
	var (
		log       = slog.Default()
		r         = miniredis.RunT(t)
		rc        = redis.NewClient(&redis.Options{Addr: r.Addr()})
		c         = task.NewClient(log, rc)
		inspector = asynq.NewInspectorFromRedisClient(rc)
	)

	info, err := c.NewTask(&task.IPDeletePayload{AllocationUUID: "a-uuid"})
	require.NoError(t, err)

	require.NoError(t, inspector.ArchiveTask(info.Queue, info.ID))

	_, err = c.WatchForTaskSuccess(t.Context(), &task.WatchConfig{Timeout: new(3 * time.Second)}, info.Queue, info.ID)
	require.True(t, errorutil.IsInternal(err), "expected internal error, got: %v", err)
}
