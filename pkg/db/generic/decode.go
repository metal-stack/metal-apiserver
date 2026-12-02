package generic

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
)

var decodeOptions = json.JoinOptions(
	json.MatchCaseInsensitiveNames(true),
	jsonv1.MatchCaseSensitiveDelimiter(true),
	jsontext.AllowDuplicateNames(true),
	jsontext.AllowInvalidUTF8(true),
	json.WithUnmarshalers(json.JoinUnmarshalers(
		json.UnmarshalFromFunc(unmarshalReqlTime),
		json.UnmarshalFromFunc(unmarshalDuration),
	)),
)

type reqlTime struct {
	Type      string  `json:"$reql_type$"`
	EpochTime float64 `json:"epoch_time"`
	Timezone  string  `json:"timezone"`
}

func unmarshalReqlTime(dec *jsontext.Decoder, t *time.Time) error {
	if dec.PeekKind() != '{' {
		return errors.ErrUnsupported
	}

	var raw reqlTime
	if err := json.UnmarshalDecode(dec, &raw); err != nil {
		return err
	}
	if raw.Type != "TIME" {
		return fmt.Errorf("unexpected reql type %q for time value", raw.Type)
	}

	parsed, err := reqlTimeToNativeTime(raw.EpochTime, raw.Timezone)
	if err != nil {
		return err
	}

	*t = parsed

	return nil
}

func unmarshalDuration(dec *jsontext.Decoder, d *time.Duration) error {
	var nanos int64
	if err := json.UnmarshalDecode(dec, &nanos); err != nil {
		return err
	}

	*d = time.Duration(nanos)

	return nil
}

// reqlTimeToNativeTime is copied from the rethinkdb driver (gopkg.in/rethinkdb/rethinkdb-go.v6@v6.2.2, pseudotypes.go)
// in order to convert times exactly like the driver does (rounding to milliseconds, fixed zone named after the offset).
// in contrast to the original it validates the length of the timezone instead of panicking on malformed values.
func reqlTimeToNativeTime(timestamp float64, timezone string) (time.Time, error) {
	sec, ms := math.Modf(timestamp)

	t := time.Unix(int64(sec), int64(math.Floor(ms*1000+0.5))*1000*1000)

	if timezone == "" {
		return t, nil
	}

	if len(timezone) != 6 {
		return time.Time{}, fmt.Errorf("invalid timezone %q", timezone)
	}

	hours, err := strconv.Atoi(timezone[1:3])
	if err != nil {
		return time.Time{}, err
	}
	minutes, err := strconv.Atoi(timezone[4:6])
	if err != nil {
		return time.Time{}, err
	}

	offset := (hours*60 + minutes) * 60
	if timezone[0] == '-' {
		offset = -offset
	}

	return t.In(time.FixedZone(timezone, offset)), nil
}

func decodeEntities[E Entity](raw []byte) ([]E, error) {
	raw = bytes.TrimSpace(raw)

	if len(raw) > 0 && raw[0] == '[' {
		var es []E
		if err := json.Unmarshal(raw, &es, decodeOptions); err != nil {
			return nil, err
		}
		return es, nil
	}

	var e E
	if err := json.Unmarshal(raw, &e, decodeOptions); err != nil {
		return nil, err
	}

	return []E{e}, nil
}

func nextEntities[E Entity](cursor *r.Cursor) ([]E, bool, error) {
	raw, ok := cursor.NextResponse()
	if !ok {
		return nil, false, cursor.Err()
	}

	es, err := decodeEntities[E](raw)
	if err != nil {
		return nil, false, err
	}

	return es, true, nil
}
