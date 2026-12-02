package generic

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/stretchr/testify/require"
)

func Test_decodeEntities(t *testing.T) {
	var (
		utc     = time.Unix(1700000000, 123000000)
		minus   = time.Unix(1700000000, 0).In(time.FixedZone("-05:30", -(5*60+30)*60))
		rounded = time.Unix(1700000000, 124000000)
	)

	tests := []struct {
		name    string
		raw     string
		want    []*metal.ProvisioningEventContainer
		wantErr string
	}{
		{
			name: "times with timezones, null pointer and duplicated names",
			raw: `{
				"id": "m1",
				"created": {"$reql_type$": "TIME", "epoch_time": 1700000000.123, "timezone": "+00:00"},
				"changed": {"$reql_type$": "TIME", "epoch_time": 1700000000, "timezone": "-05:30"},
				"last_event_time": null,
				"events": [{"time": {"$reql_type$": "TIME", "epoch_time": 1700000000.1236, "timezone": ""}, "event": "Alive"}],
				"crash_loop": false,
				"crash_loop": true
			}`,
			want: []*metal.ProvisioningEventContainer{{
				ID:        "m1",
				Created:   utc.In(time.FixedZone("+00:00", 0)),
				Changed:   minus,
				Events:    metal.ProvisioningEvents{{Time: rounded, Event: "Alive"}},
				CrashLoop: true,
			}},
		},
		{
			name: "pointer time and case insensitive names",
			raw:  `{"ID": "m1", "LAST_EVENT_TIME": {"$reql_type$": "TIME", "epoch_time": 1700000000.123, "timezone": ""}}`,
			want: []*metal.ProvisioningEventContainer{{
				ID:            "m1",
				LastEventTime: &utc,
			}},
		},
		{
			name: "underscores are not ignored in names",
			raw:  `{"id": "m1", "crashloop": true, "lastevent_time": {"$reql_type$": "TIME", "epoch_time": 1700000000.123, "timezone": ""}}`,
			want: []*metal.ProvisioningEventContainer{{ID: "m1"}},
		},
		{
			name: "array atom",
			raw:  `[{"id": "m1"}, {"id": "m2"}]`,
			want: []*metal.ProvisioningEventContainer{{ID: "m1"}, {ID: "m2"}},
		},
		{
			name:    "unknown pseudo type",
			raw:     `{"id": "m1", "created": {"$reql_type$": "BINARY", "data": ""}}`,
			wantErr: `unexpected reql type "BINARY" for time value`,
		},
		{
			name:    "invalid timezone",
			raw:     `{"id": "m1", "created": {"$reql_type$": "TIME", "epoch_time": 1, "timezone": "+1"}}`,
			wantErr: `invalid timezone "+1"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeEntities[*metal.ProvisioningEventContainer]([]byte(tt.raw))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("decodeEntities() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func Test_unmarshalDuration(t *testing.T) {
	got, err := decodeEntities[*metal.SwitchStatus]([]byte(`{"id": "sw1", "last_sync": {"duration": 1500000000}}`))
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].LastSync)
	require.Equal(t, 1500*time.Millisecond, got[0].LastSync.Duration)
}
