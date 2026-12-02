package metal

import "time"

type (
	ProvisioningEventType string
	ProvisioningEvents    []ProvisioningEvent

	ProvisioningEvent struct {
		Time    time.Time             `rethinkdb:"time"`
		Event   ProvisioningEventType `rethinkdb:"event"`
		Message string                `rethinkdb:"message"`
	}

	ProvisioningEventContainer struct {
		Base
		Liveliness           MachineLiveliness  `rethinkdb:"liveliness"`
		Events               ProvisioningEvents `rethinkdb:"events"`
		LastEventTime        *time.Time         `rethinkdb:"last_event_time"`
		LastErrorEvent       *ProvisioningEvent `rethinkdb:"last_error_event"`
		CrashLoop            bool               `rethinkdb:"crash_loop"`
		FailedMachineReclaim bool               `rethinkdb:"failed_machine_reclaim"`
	}
)
