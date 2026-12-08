package uuid

import (
	"time"
	"uuid"
)

// V7Time extracts the creation time from a UUIDv7, which is stored as unix milliseconds
// in the most significant 48 bits.
func V7Time(id string) (time.Time, bool) {
	u, err := uuid.Parse(id)
	if err != nil {
		return time.Time{}, false
	}

	if u[6]>>4 != 7 {
		return time.Time{}, false
	}

	ms := int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])

	return time.UnixMilli(ms), true
}
