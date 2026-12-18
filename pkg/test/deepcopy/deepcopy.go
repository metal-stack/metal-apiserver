package deepcopy

import (
	"encoding/json"

	"github.com/metal-stack/metal-apiserver/pkg/repository/api"
	"google.golang.org/protobuf/proto"
)

func DeepCopy[T any](in T) (T, error) {
	var out T
	bytes, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(bytes, &out)
	if err != nil {
		return out, err
	}
	return out, nil
}

func DeepCopyMsgMaps[T proto.Message](in map[string]T) (map[string]T, error) {
	if in == nil {
		return nil, nil
	}
	out := map[string]T{}
	for k, v := range in {
		out[k] = proto.CloneOf(v)
	}
	return out, nil
}

func DeepCopySwitchStatuses(statuses []*api.SwitchStatus) []*api.SwitchStatus {
	var copied []*api.SwitchStatus
	for _, s := range statuses {
		copied = append(copied, &api.SwitchStatus{
			ID:            s.ID,
			LastSync:      proto.CloneOf(s.LastSync),
			LastSyncError: proto.CloneOf(s.LastSyncError),
		})
	}
	return copied
}

func DeepCopyMsgs[T proto.Message](in []T) []T {
	var out []T
	for _, v := range in {
		out = append(out, proto.CloneOf(v))
	}
	return out
}
