package uuid_test

import (
	"testing"
	"time"
	"uuid"

	metaluuid "github.com/metal-stack/metal-apiserver/pkg/uuid"
	"github.com/stretchr/testify/require"
)

func Test_V7Time(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	id := uuid.NewV7().String()
	after := time.Now()

	created, ok := metaluuid.V7Time(id)
	require.True(t, ok)
	require.False(t, created.Before(before), "%s is before %s", created, before)
	require.False(t, created.After(after), "%s is after %s", created, after)

	_, ok = metaluuid.V7Time(uuid.NewV4().String())
	require.False(t, ok)

	_, ok = metaluuid.V7Time("not-a-uuid")
	require.False(t, ok)
}
