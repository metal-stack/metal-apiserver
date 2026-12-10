package server

import (
	"log/slog"
	"time"

	"connectrpc.com/connect"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/repository"
	"github.com/redis/go-redis/v9"
)

func NewServer(log *slog.Logger, store *repository.Store, redis *redis.Client) (*asynq.Server, *asynq.ServeMux) {
	srv := asynq.NewServerFromRedisClient(
		redis,
		asynq.Config{
			Concurrency: 10,
			// waits 1s, 2s, 3s, ... up to 30s between retries, e.g. 20 retries take ~210s in total
			RetryDelayFunc: func(n int, e error, t *asynq.Task) time.Duration {
				return min(time.Duration(n+1)*time.Second, 30*time.Second)
			},
			DelayedTaskCheckInterval: 200 * time.Millisecond,
			TaskCheckInterval:        50 * time.Millisecond,
			// Optionally specify multiple queues with different priority.
			// Queues: map[string]int{
			// 	"critical": 6,
			// 	"default":  3,
			// 	"low":      1,
			// },
		},
	)

	// mux maps a type to a handler

	mux := asynq.NewServeMux()
	mux.HandleFunc(string(task.TypeIpCreate), task.HandleWithConnectErr(
		store.IpCreateHandleFn,
		connect.CodeInvalidArgument,
		connect.CodeAlreadyExists,
	))
	mux.HandleFunc(string(task.TypeIpDelete), store.IpDeleteHandleFn)
	mux.HandleFunc(string(task.TypeNetworkDelete), store.NetworkDeleteHandleFn)
	mux.HandleFunc(string(task.TypeMachineProvision), task.HandleWithConnectErr(
		store.MachineProvisionHandleFn,
		connect.CodeInvalidArgument,
		connect.CodeFailedPrecondition,
		connect.CodeResourceExhausted,
	))
	mux.HandleFunc(string(task.TypeMachineDelete), store.MachineDeleteHandleFn)
	mux.HandleFunc(string(task.TypeMachineDecommission), store.MachineDecommissionHandleFn)
	mux.HandleFunc(string(task.TypeMachineBMCCommand), store.MachineBMCCommandHandleFn)
	mux.HandleFunc(string(task.TypeMachineInstallationSucceeded), store.MachineInstallationSucceededHandleFn)
	mux.HandleFunc(string(task.TypeMachineRegister), store.MachineRegisterHandleFn)

	// ...register other handlers...
	return srv, mux
}
