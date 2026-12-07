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
	"github.com/redis/go-redis/v9"
)

const (
	defaultTaskRetention         = 14 * 24 * time.Hour // only with retention a task will be stored after task failure
	defaultTaskWatchTimeout      = 10 * time.Second
	defaultTaskWatchPollInterval = 100 * time.Millisecond
)

var (
	defaultAsynqRetries = asynq.MaxRetry(50)
	defaultAsynqTimeout = asynq.Timeout(20 * time.Minute)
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
	var (
		timeout  = defaultTaskWatchTimeout
		interval = defaultTaskWatchPollInterval

		// a task is put to archive if it failed and will not be retried, to completed if it succeeds successfully
		finalStates = []asynq.TaskState{asynq.TaskStateArchived, asynq.TaskStateCompleted}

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
				return nil, err
			}

			if slices.Contains(finalStates, info.State) {
				c.log.Debug("watched task reached expected state", "task-id", info.ID, "task-type", info.Type, "got", info.State.String(), "want", finalStatesString)
				return info, nil
			}

			c.log.Debug("watched task state not yet reached", "task-id", info.ID, "task-type", info.Type, "got", info.State.String(), "want", finalStatesString, "last-err", info.LastErr)
			continue

		case <-ctx.Done():
			if info != nil {
				return nil, fmt.Errorf("context cancelled, task %q of type %q did not reach one of expected states %q (had %q), last error: %s", info.ID, info.Type, finalStatesString, info.State.String(), info.LastErr)
			}

			return nil, fmt.Errorf("context cancelled before the task %q was even received once", id)
		}
	}
}

// List returns the tasks of the given queue, or of all queues if queue is nil.
//
// Tasks are returned in a stable order: queue by queue, and within a queue grouped
// by state (active, pending, retry, archived, completed).
//
// If count is nil or zero, all tasks are returned, page is ignored and nextPage is nil.
// Otherwise at most count tasks are returned, starting at the given page.
// Pages start at 1, a nil or zero page refers to the first page.
// If there are more tasks after the returned page, nextPage contains the number of the next page,
// otherwise it is nil.
func (c *Client) List(queue *string, count, page *uint32) (tasks []*asynq.TaskInfo, nextPage *uint32, err error) {
	var queues []string

	if queue != nil {
		queues = []string{*queue}
	} else {
		queues, err = c.GetQueues()
		if err != nil {
			return nil, nil, err
		}
	}

	if count == nil || *count == 0 {
		for _, q := range queues {
			ts, err := c.listQueueTasks(q)
			if err != nil {
				return nil, nil, err
			}

			tasks = append(tasks, ts...)
		}

		return tasks, nil, nil
	}

	pageNum := uint32(1)
	if page != nil && *page > 0 {
		pageNum = *page
	}

	var (
		limit = int(*count)
		skip  = int(pageNum-1) * limit
		// fetch one more task than requested to find out whether there is a next page
		fetch = limit + 1
	)

	tasks = make([]*asynq.TaskInfo, 0, fetch)

	collect := func() ([]*asynq.TaskInfo, *uint32, error) {
		if len(tasks) > limit {
			next := pageNum + 1
			return tasks[:limit], &next, nil
		}
		return tasks, nil, nil
	}

	for _, q := range queues {
		info, err := c.inspector.GetQueueInfo(q)
		if err != nil {
			return nil, nil, fmt.Errorf("unable to get info of queue %q: %w", q, err)
		}

		for _, src := range c.listSources(info) {
			// skip whole task lists which are entirely before the requested page
			if skip >= src.size {
				skip -= src.size
				continue
			}

			res, err := listRange(q, src.listFn, skip, fetch-len(tasks))
			if err != nil {
				return nil, nil, err
			}

			skip = 0
			tasks = append(tasks, res...)

			if len(tasks) >= fetch {
				return collect()
			}
		}
	}

	return collect()
}

type listSource struct {
	listFn taskListFn
	size   int
}

// listSources returns the task lists of a queue in the order they are listed together with their current size.
func (c *Client) listSources(info *asynq.QueueInfo) []listSource {
	return []listSource{
		{listFn: c.inspector.ListActiveTasks, size: info.Active},
		{listFn: c.inspector.ListPendingTasks, size: info.Pending},
		{listFn: c.inspector.ListRetryTasks, size: info.Retry},
		{listFn: c.inspector.ListArchivedTasks, size: info.Archived},
		{listFn: c.inspector.ListCompletedTasks, size: info.Completed},
	}
}

func (c *Client) listQueueTasks(queue string) ([]*asynq.TaskInfo, error) {
	var all []*asynq.TaskInfo

	for _, src := range c.listSources(&asynq.QueueInfo{}) {
		res, err := listAll(queue, src.listFn)
		if err != nil {
			return nil, err
		}

		all = append(all, res...)
	}

	return all, nil
}

// listRange returns at most n tasks of the given list, starting at offset.
// It uses n as page size, so at most two pages need to be fetched from the backend.
func listRange(queue string, callFn taskListFn, offset, n int) ([]*asynq.TaskInfo, error) {
	var (
		pageNum = offset/n + 1 // asynq pages start at 1
		start   = offset % n
		result  []*asynq.TaskInfo
	)

	for len(result) < n {
		res, err := callFn(queue, asynq.PageSize(n), asynq.Page(pageNum))
		if err != nil {
			return nil, fmt.Errorf("unable to list tasks in queue %q: %w", queue, err)
		}

		if start < len(res) {
			result = append(result, res[start:]...)
		}

		if len(res) < n {
			break
		}

		start = 0
		pageNum++
	}

	if len(result) > n {
		result = result[:n]
	}

	return result, nil
}

func listAll(queue string, callFn taskListFn) ([]*asynq.TaskInfo, error) {
	var (
		size = 1000
		page = 1 // asynq pages start at 1, page 0 would result in a negative redis range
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
