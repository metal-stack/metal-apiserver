package environment

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"
)

func Test_environmentServiceServer_Info(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	log := testStore.GetLogger()
	defer closer()

	ctx := t.Context()

	e := New(Config{
		Log:              log,
		Repo:             testStore.Store,
		MetalConsolePort: 5222,
	})

	tests := []struct {
		name    string
		prepare func(t *testing.T)
		want    *apiv2.EnvironmentServiceInfoResponse
		wantErr error
	}{
		{
			name: "environment is created on first access",
			want: &apiv2.EnvironmentServiceInfoResponse{
				Environment: &apiv2.Environment{
					MetalConsolePort: new(uint32(5222)),
				},
			},
		},
		{
			name: "description is returned, uuid and contact details are not exposed",
			prepare: func(t *testing.T) {
				env, err := testStore.Environment().Get(ctx, "")
				require.NoError(t, err)

				_, err = testStore.Environment().Update(ctx, env.Uuid, &adminv2.EnvironmentServiceUpdateRequest{
					Name:           new("prod"),
					Description:    new("production environment"),
					ContactDetails: new("support@metal-stack.io"),
					AfterLoginUrl:  new("https://metal-stack.io"),
					UpdateMeta: &apiv2.UpdateMeta{
						LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
					},
				})
				require.NoError(t, err)
			},
			want: &apiv2.EnvironmentServiceInfoResponse{
				Environment: &apiv2.Environment{
					Name:             "prod",
					Description:      "production environment",
					AfterLoginUrl:    new("https://metal-stack.io"),
					MetalConsolePort: new(uint32(5222)),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.prepare != nil {
				tt.prepare(t)
			}

			req := &apiv2.EnvironmentServiceInfoRequest{}
			test.Validate(t, req)

			got, err := e.Info(ctx, req)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ConnectErrorComparer()); diff != "" {
				t.Errorf("diff = %s", diff)
			}
			if diff := cmp.Diff(tt.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("environmentServiceServer.Info() diff = %s", diff)
			}
		})
	}
}

func Test_environmentServiceServer_Info_IsSingleton(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	defer closer()

	ctx := t.Context()

	e := New(Config{Log: testStore.GetLogger(), Repo: testStore.Store})

	for range 3 {
		_, err := e.Info(ctx, &apiv2.EnvironmentServiceInfoRequest{})
		require.NoError(t, err)
	}

	envs, err := testStore.Environment().List(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, envs, 1, "expected exactly one environment after repeated info calls, got %d", len(envs))
}
