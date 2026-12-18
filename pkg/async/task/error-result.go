package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	"github.com/hibiken/asynq"
)

type errorResult struct {
	Code    connect.Code `json:"code"`
	Message string       `json:"message"`
}

func HandleWithConnectErr(fn asynq.HandlerFunc, nonRetryableCodes ...connect.Code) asynq.HandlerFunc {
	return func(ctx context.Context, t *asynq.Task) error {
		err := fn(ctx, t)
		if err == nil {
			return nil
		}

		var (
			connectErr *connect.Error
			isConnect  = errors.As(err, &connectErr)
			data       []byte
		)

		if isConnect {
			data, _ = json.Marshal(errorResult{Code: connectErr.Code(), Message: connectErr.Message()})
		}

		if w := t.ResultWriter(); w != nil {
			_, _ = w.Write(data)
		}

		if isConnect && slices.Contains(nonRetryableCodes, connectErr.Code()) {
			return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
		}

		return err
	}
}

func errorFromResult(info *asynq.TaskInfo) error {
	var res errorResult

	if info == nil || len(info.Result) == 0 || json.Unmarshal(info.Result, &res) != nil {
		return nil
	}

	return connect.NewError(res.Code, errors.New(res.Message))
}
