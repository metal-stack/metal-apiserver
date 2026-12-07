package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/errorutil"
	"github.com/redis/go-redis/v9"
)

const (
	defaultTaskRetention         = 14 * 24 * time.Hour // only with retention a task will be stored after task failure
	defaultTaskDeadline          = 5 * time.Minute
	defaultTaskWatchTimeout      = 10 * time.Second
	defaultTaskWatchPollInterval = 100 * time.Millisecond
)

var (
	ErrTaskIsStillRunning = errors.New("task did not finish yet and keeps running in the background")

	defaultAsynqRetries = asynq.MaxRetry(25)
	defaultAsynqTimeout = asynq.Timeout(30 * time.Second)
)

type (
	Client struct {
		log       *slog.Logger
		client    *asynq.Client
		inspector *asynq.Inspector
		opts      []asynq.Option
	}

	taskListFn func(queue string, opts ...asynq.ListOption) ([]*asynq.TaskInfo, error)
)

func NewClient(log *slog.Logger, redis *redis.Client, opts ...asynq.Option) *Client {
	client := asynq.NewClientFromRedisClient(redis)

	// Set default opts
	if len(opts) == 0 {
		opts = []asynq.Option{defaultAsynqRetries, defaultAsynqTimeout}
	}

	return &Client{
		log:       log,
		client:    client,
		inspector: asynq.NewInspectorFromRedisClient(redis),
		opts:      opts,
	}
}

func (c *Client) GetQueues() ([]string, error) {
	return c.inspector.Queues()
}

func (c *Client) GetTaskInfo(queue, id string) (*asynq.TaskInfo, error) {
	return c.inspector.GetTaskInfo(queue, id)
}

func (c *Client) DeleteTask(queue, id string) error {
	return c.inspector.DeleteTask(queue, id)
}

func (c *Client) Ping() error {
	return c.client.Ping()
}

// WatchConfig can be used to overwrite some watch configuration defaults.
// Can be provided optionally by callers.
type WatchConfig struct {
	// Timeout specifies when the watch cancels in case no state is getting reached.
	// Set to 0 to only depend on parent context cancellation.
	Timeout *time.Duration
	// Interval specifies how often the state is checked in the backend.
	Interval *time.Duration
}

func (c *Client) WatchForTaskCompletion(ctx context.Context, cfg *WatchConfig, queue, id string) (*asynq.TaskInfo, error) {
	// a task is put to archive if it failed and will not be retried, to completed if it succeeds successfully
	return c.watchTask(ctx, cfg, queue, id, asynq.TaskStateArchived, asynq.TaskStateCompleted)
}

func (c *Client) WatchForTaskSuccess(ctx context.Context, cfg *WatchConfig, queue, id string) (*asynq.TaskInfo, error) {
	return c.watchTask(ctx, cfg, queue, id, asynq.TaskStateCompleted)
}

func (c *Client) watchTask(ctx context.Context, cfg *WatchConfig, queue, id string, finalStates ...asynq.TaskState) (*asynq.TaskInfo, error) {
	var (
		timeout  = defaultTaskWatchTimeout
		interval = defaultTaskWatchPollInterval

		// this is just for nicer error messages
		finalStatesString = func() string {
			var res []string
			for _, state := range finalStates {
				res = append(res, state.String())
			}
			return strings.Join(res, ",")
		}()
	)

	if cfg != nil {
		if cfg.Timeout != nil {
			timeout = *cfg.Timeout
		}
		if cfg.Interval != nil {
			interval = *cfg.Interval
		}
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var (
		info *asynq.TaskInfo
	)

	for {
		select {
		case <-ticker.C:
			var err error

			info, err = c.GetTaskInfo(queue, id)
			if err != nil {
				return nil, errorutil.Internal("unable to get task info of task %q: %w", id, err)
			}

			if slices.Contains(finalStates, info.State) {
				c.log.Debug("watched task reached expected state", "task-id", info.ID, "task-type", info.Type, "got", info.State.String(), "want", finalStatesString)
				return info, nil
			}

			if info.State == asynq.TaskStateArchived || info.State == asynq.TaskStateCompleted {
				return nil, errorutil.Internal("task %q of type %q reached state %q instead of one of expected states %q, last error: %s", info.ID, info.Type, info.State.String(), finalStatesString, info.LastErr)
			}

			c.log.Debug("watched task state not yet reached", "task-id", info.ID, "task-type", info.Type, "got", info.State.String(), "want", finalStatesString, "last-err", info.LastErr)
			continue

		case <-ctx.Done():
			if info != nil {
				return nil, errorutil.CodeDeadlineExceeded("%w, task %q of type %q did not reach one of expected states %q (had %q), last error: %s", ErrTaskIsStillRunning, info.ID, info.Type, finalStatesString, info.State.String(), info.LastErr)
			}

			return nil, errorutil.CodeDeadlineExceeded("%w, task %q was not received once", ErrTaskIsStillRunning, id)
		}
	}
}

func (c *Client) List(queue *string) ([]*asynq.TaskInfo, error) {
	if queue != nil {
		return c.listQueueTasks(*queue)
	}

	queues, err := c.GetQueues()
	if err != nil {
		return nil, err
	}

	var tasks []*asynq.TaskInfo

	for _, q := range queues {
		ts, err := c.listQueueTasks(q)
		if err != nil {
			return nil, err
		}

		tasks = append(tasks, ts...)
	}

	return tasks, nil
}

func (c *Client) listQueueTasks(queue string) ([]*asynq.TaskInfo, error) {
	var all []*asynq.TaskInfo

	for _, listFn := range []taskListFn{
		c.inspector.ListActiveTasks,
		c.inspector.ListPendingTasks,
		c.inspector.ListRetryTasks,
		c.inspector.ListArchivedTasks,
		c.inspector.ListCompletedTasks,
	} {
		res, err := listAll(queue, listFn)
		if err != nil {
			return nil, err
		}

		all = append(all, res...)
	}

	return all, nil
}

func listAll(queue string, callFn taskListFn) ([]*asynq.TaskInfo, error) {
	var (
		size = 1000
		page = 1
		all  []*asynq.TaskInfo
	)

	for {
		res, err := callFn(queue, asynq.PageSize(size), asynq.Page(page))
		if err != nil {
			return nil, fmt.Errorf("unable to list tasks in queue %q: %w", queue, err)
		}

		all = append(all, res...)
		page++

		if len(res) >= size {
			continue
		}

		return all, nil
	}
}

func (c *Client) NewTask(payload TaskPayload, additionalOpts ...asynq.Option) (*asynq.TaskInfo, error) {
	encoded, err := EncodePayload(payload)
	if err != nil {
		return nil, err
	}

	var (
		// see: https://github.com/hibiken/asynq/wiki/Unique-Tasks
		taskId = uuid.NewV7().String()
		opts   = append(c.opts, asynq.TaskID(taskId))
	)

	if !slices.ContainsFunc(additionalOpts, func(opt asynq.Option) bool {
		return opt.Type() == asynq.RetentionOpt
	}) {
		opts = append(opts, asynq.Retention(defaultTaskRetention))
	}

	if !slices.ContainsFunc(additionalOpts, func(opt asynq.Option) bool {
		return opt.Type() == asynq.DeadlineOpt
	}) {
		opts = append(opts, asynq.Deadline(time.Now().Add(defaultTaskDeadline)))
	}

	task := asynq.NewTask(string(payload.Type()), encoded, append(opts, additionalOpts...)...)

	taskInfo, err := c.client.Enqueue(task)

	switch {
	case errors.Is(err, asynq.ErrDuplicateTask):
		return nil, fmt.Errorf("a task is already enqueued: %w", err)
	case err != nil:
		return nil, fmt.Errorf("unable to enqueue task: %w", err)
	}

	return taskInfo, nil
}
