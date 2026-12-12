package environment

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	consolePort   = uint32(5222)
	afterLoginURL = "https://metal-stack.io"
)

func Test_environmentServiceServer_Get(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	log := testStore.GetLogger()
	defer closer()

	ctx := t.Context()

	e := New(Config{
		Log:              log,
		Repo:             testStore.Store,
		MetalConsolePort: consolePort,
		AfterLoginURL:    afterLoginURL,
	})

	tests := []struct {
		name    string
		prepare func(t *testing.T)
		want    func(uuid string) *adminv2.EnvironmentServiceGetResponse
		wantErr error
	}{
		{
			name: "environment is created on first access",
			want: func(uuid string) *adminv2.EnvironmentServiceGetResponse {
				return &adminv2.EnvironmentServiceGetResponse{
					Environment: &apiv2.Environment{
						Uuid:             uuid,
						AfterLoginUrl:    new(afterLoginURL),
						MetalConsolePort: new(consolePort),
					},
				}
			},
		},
		{
			name: "description and contact details are returned",
			prepare: func(t *testing.T) {
				env, err := testStore.Environment().Get(ctx, "")
				if err != nil {
					t.Fatal(err)
				}
				_, err = testStore.Environment().Update(ctx, env.Uuid, &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:           env.Uuid,
					Description:    new("production environment"),
					ContactDetails: new("support@metal-stack.io"),
					UpdateMeta: &apiv2.UpdateMeta{
						LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
					},
				})
				if err != nil {
					t.Fatal(err)
				}
			},
			want: func(uuid string) *adminv2.EnvironmentServiceGetResponse {
				return &adminv2.EnvironmentServiceGetResponse{
					Environment: &apiv2.Environment{
						Uuid:             uuid,
						Description:      "production environment",
						ContactDetails:   new("support@metal-stack.io"),
						AfterLoginUrl:    new(afterLoginURL),
						MetalConsolePort: new(consolePort),
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.prepare != nil {
				tt.prepare(t)
			}

			req := &adminv2.EnvironmentServiceGetRequest{}
			test.Validate(t, req)

			got, err := e.Get(ctx, req)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ConnectErrorComparer()); diff != "" {
				t.Errorf("diff = %s", diff)
			}
			// the uuid is generated when the environment is created lazily on first access,
			// it must match the one stored in the repository
			env, err := testStore.Environment().Get(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if env.Uuid == "" {
				t.Fatal("expected environment uuid to be set")
			}

			if diff := cmp.Diff(tt.want(env.Uuid), got, protocmp.Transform()); diff != "" {
				t.Errorf("environmentServiceServer.Get() diff = %s", diff)
			}
		})
	}
}

func Test_environmentServiceServer_Update(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	log := testStore.GetLogger()
	defer closer()

	ctx := t.Context()

	e := New(Config{
		Log:              log,
		Repo:             testStore.Store,
		MetalConsolePort: consolePort,
		AfterLoginURL:    afterLoginURL,
	})

	// the environment is created lazily on first access
	env, err := testStore.Environment().Get(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	id := env.Uuid

	tests := []struct {
		name    string
		request func() *adminv2.EnvironmentServiceUpdateRequest
		want    *adminv2.EnvironmentServiceUpdateResponse
		wantErr error
	}{
		{
			name: "update meta must be set",
			request: func() *adminv2.EnvironmentServiceUpdateRequest {
				return &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:        id,
					Description: new("a description"),
				}
			},
			wantErr: errorutil.InvalidArgument("update meta must be set"),
		},
		{
			name: "client side optimistic lock handling fails with wrong timestamp",
			request: func() *adminv2.EnvironmentServiceUpdateRequest {
				return &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:        id,
					Description: new("a description"),
					UpdateMeta: &apiv2.UpdateMeta{
						UpdatedAt: timestamppb.New(time.Date(2002, 2, 12, 12, 0, 0, 0, time.UTC)),
					},
				}
			},
			wantErr: errorutil.Aborted("cannot update environment (%s): the entity was already modified, please retry", id),
		},
		{
			name: "update description with client side optimistic locking",
			request: func() *adminv2.EnvironmentServiceUpdateRequest {
				current, err := testStore.Environment().Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:        id,
					Description: new("production environment"),
					UpdateMeta: &apiv2.UpdateMeta{
						UpdatedAt: current.Meta.UpdatedAt,
					},
				}
			},
			want: &adminv2.EnvironmentServiceUpdateResponse{
				Environment: &apiv2.Environment{
					Uuid:        id,
					Description: "production environment",
					Meta:        &apiv2.Meta{Generation: 1},
				},
			},
		},
		{
			name: "update contact details with server side optimistic locking, description stays untouched",
			request: func() *adminv2.EnvironmentServiceUpdateRequest {
				return &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:           id,
					ContactDetails: new("support@metal-stack.io"),
					UpdateMeta: &apiv2.UpdateMeta{
						LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
					},
				}
			},
			want: &adminv2.EnvironmentServiceUpdateResponse{
				Environment: &apiv2.Environment{
					Uuid:           id,
					Description:    "production environment",
					ContactDetails: new("support@metal-stack.io"),
					Meta:           &apiv2.Meta{Generation: 2},
				},
			},
		},
		{
			name: "update both fields",
			request: func() *adminv2.EnvironmentServiceUpdateRequest {
				return &adminv2.EnvironmentServiceUpdateRequest{
					Uuid:           id,
					Name:           new("staging"),
					Description:    new("staging environment"),
					ContactDetails: new("ops@metal-stack.io"),
					UpdateMeta: &apiv2.UpdateMeta{
						LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
					},
				}
			},
			want: &adminv2.EnvironmentServiceUpdateResponse{
				Environment: &apiv2.Environment{
					Uuid:           id,
					Name:           "staging",
					Description:    "staging environment",
					ContactDetails: new("ops@metal-stack.io"),
					Meta:           &apiv2.Meta{Generation: 3},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.request()
			if tt.wantErr == nil {
				// Execute proto based validation
				test.Validate(t, req)
			}

			got, err := e.Update(ctx, req)
			if diff := cmp.Diff(tt.wantErr, err, errorutil.ConnectErrorComparer()); diff != "" {
				t.Errorf("diff = %s", diff)
			}
			if diff := cmp.Diff(
				tt.want, got,
				protocmp.Transform(),
				protocmp.IgnoreFields(
					&apiv2.Meta{}, "created_at", "updated_at",
				),
			); diff != "" {
				t.Errorf("environmentServiceServer.Update() diff = %s", diff)
			}
		})
	}

	// the update must be reflected by a subsequent get
	got, err := e.Get(ctx, &adminv2.EnvironmentServiceGetRequest{})
	if err != nil {
		t.Fatal(err)
	}
	want := &adminv2.EnvironmentServiceGetResponse{
		Environment: &apiv2.Environment{
			Uuid:             id,
			Name:             "staging",
			Description:      "staging environment",
			ContactDetails:   new("ops@metal-stack.io"),
			AfterLoginUrl:    new(afterLoginURL),
			MetalConsolePort: new(consolePort),
		},
	}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("environmentServiceServer.Get() after update diff = %s", diff)
	}
}

func Test_environmentServiceServer_Update_UnknownUUID(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	defer closer()

	ctx := t.Context()

	e := New(Config{Log: testStore.GetLogger(), Repo: testStore.Store})

	_, err := testStore.Environment().Get(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.Update(ctx, &adminv2.EnvironmentServiceUpdateRequest{
		Uuid:        "00000000-0000-0000-0000-000000000099",
		Description: new("a description"),
		UpdateMeta: &apiv2.UpdateMeta{
			LockingStrategy: apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER,
		},
	})
	if !errorutil.IsNotFound(err) {
		t.Errorf("expected not found error when updating an unknown environment, got: %v", err)
	}

	envs, err := testStore.Environment().List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(envs) != 1 {
		t.Errorf("expected exactly one environment, got %d", len(envs))
	}
}
