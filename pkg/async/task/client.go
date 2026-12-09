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
	metaluuid "github.com/metal-stack/metal-apiserver/pkg/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	defaultTaskRetention         = 14 * 24 * time.Hour // only with retention a task will be stored after task failure
	defaultTaskDeadline          = 5 * time.Minute
	defaultTaskWatchTimeout      = 10 * time.Second
	defaultTaskWatchPollInterval = 100 * time.Millisecond

	// unfortunately, this is internal in asynq
	DefaultQueueName = "default"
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

// CancelTask attempts to cancel an active task.
// if the task is currently active, it sends a context cancellation and waits for the task to complete (independent of the outcome).
// if the task is still pending, scheduled or retried, it will be moved to archived.
// if the task is already in a final state, the function returns immediately.
func (c *Client) CancelTask(ctx context.Context, queue, id string) error {
	info, err := c.GetTaskInfo(queue, id)
	if err != nil {
		return fmt.Errorf("unable to cancel task %q because info could not be retrieved: %w", id, err)
	}

	switch info.State {
	case asynq.TaskStateActive:
		err := c.inspector.CancelProcessing(id)
		if err != nil {
			return fmt.Errorf("unable to cancel task %q: %w", id, err)
		}

		if _, err := c.WatchForTaskCompletion(ctx, &WatchConfig{
			Timeout: new(time.Duration(0)),
		}, queue, id); err != nil {
			return fmt.Errorf("task %q did not go into completion state, please retry again later", id)
		}

		return nil
	case asynq.TaskStateArchived, asynq.TaskStateCompleted:
		return nil
	case asynq.TaskStatePending, asynq.TaskStateScheduled, asynq.TaskStateRetry:
		if err := c.inspector.ArchiveTask(queue, id); err != nil {
			return fmt.Errorf("unable to move task %q from state %s into archived state: %w", id, info.State.String(), err)
		}

		return nil
	default:
		return fmt.Errorf("unable to cancel task %q in state %s", id, info.State.String())
	}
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
				if info.State == asynq.TaskStateArchived {
					if taskErr := errorFromResult(info); taskErr != nil {
						return nil, taskErr
					}
				}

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

func (c *Client) ListActiveTasks(queue *string, taskType TaskType) ([]*asynq.TaskInfo, error) {
	if queue == nil {
		queue = new(DefaultQueueName)
	}

	infos, err := listAll(*queue, c.inspector.ListActiveTasks)
	if err != nil {
		return nil, fmt.Errorf("unable to list active tasks: %w", err)
	}

	var res []*asynq.TaskInfo

	for _, info := range infos {
		if info.Type != string(taskType) {
			continue
		}

		res = append(res, info)
	}

	return res, nil
}

// ListOpts restricts the result of a task list.
type ListOpts struct {
	// Queue limits the result to tasks of the given queue, all queues are considered if nil.
	Queue *string
	// Count limits the result to the given amount of the most recent tasks.
	Count *uint32
	// Since limits the result to tasks which are not older than the given duration from now.
	Since *time.Duration
}

// List returns the tasks matching the given options, sorted from newest to oldest.
// If count and since are both given, whichever condition fires first restricts the result.
func (c *Client) List(opts *ListOpts) ([]*asynq.TaskInfo, error) {
	if opts == nil {
		opts = &ListOpts{}
	}

	var queues []string
	if opts.Queue != nil {
		queues = []string{*opts.Queue}
	} else {
		var err error
		queues, err = c.GetQueues()
		if err != nil {
			return nil, err
		}
	}

	var tasks []*asynq.TaskInfo

	for _, q := range queues {
		ts, err := c.listQueueTasks(q)
		if err != nil {
			return nil, err
		}

		tasks = append(tasks, ts...)
	}

	return filterTasks(tasks, opts, time.Now()), nil
}

func filterTasks(tasks []*asynq.TaskInfo, opts *ListOpts, now time.Time) []*asynq.TaskInfo {
	slices.SortStableFunc(tasks, func(a, b *asynq.TaskInfo) int {
		return taskTime(b).Compare(taskTime(a))
	})

	if opts.Since != nil {
		oldest := now.Add(-*opts.Since)
		// tasks are sorted descending, so cut off at the first task which is too old
		idx := slices.IndexFunc(tasks, func(t *asynq.TaskInfo) bool {
			return taskTime(t).Before(oldest)
		})
		if idx >= 0 {
			tasks = tasks[:idx]
		}
	}

	if opts.Count != nil && int(*opts.Count) < len(tasks) {
		tasks = tasks[:*opts.Count]
	}

	return tasks
}

// taskTime returns the creation time of a task.
// asynq does not record an enqueue time, but task ids are UUIDv7 (see NewTask) which contain
// the creation time.
func taskTime(t *asynq.TaskInfo) time.Time {
	if created, ok := metaluuid.V7Time(t.ID); ok {
		return created
	}

	return time.Time{}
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
		// the default queue gets only created once a task was pushed, so we need to ignore not found queue
		if errors.Is(err, asynq.ErrQueueNotFound) {
			return nil, nil
		}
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
