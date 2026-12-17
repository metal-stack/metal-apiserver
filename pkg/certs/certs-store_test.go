package certs_test

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/metal-stack/metal-apiserver/pkg/certs"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func Test_redisStore(t *testing.T) {
	t.Parallel()
	var (
		ctx   = t.Context()
		s     = miniredis.RunT(t)
		c     = redis.NewClient(&redis.Options{Addr: s.Addr()})
		store = certs.NewRedisStore(&certs.Config{
			RenewCertBeforeExpiration: new(4 * certs.MaxTokenExpiration),
			RedisClient:               c,
		})
	)

	keys, err := store.PublicKeys(ctx)
	require.NoError(t, err)
	require.Empty(t, keys)

	privateKey, err := store.LatestPrivate(ctx)
	require.NoError(t, err)
	require.NotNil(t, privateKey)

	keys, err = store.PublicKeys(ctx)
	require.NoError(t, err)
	require.Len(t, keys, 1)

	firstKey := &privateKey.PublicKey

	rotatedPrivateKey, err := store.LatestPrivate(ctx)
	require.NoError(t, err)
	require.NotNil(t, rotatedPrivateKey)
	require.False(t, privateKey.Equal(rotatedPrivateKey))

	keys, err = store.PublicKeys(ctx)
	require.NoError(t, err)
	require.Len(t, keys, 2)
	require.False(t, firstKey.Equal(&rotatedPrivateKey.PublicKey))
}
