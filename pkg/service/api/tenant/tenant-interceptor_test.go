package tenant

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	"github.com/metal-stack/api/go/metalstack/admin/v2/adminv2connect"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/metalstack/api/v2/apiv2connect"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/api/go/metalstack/infra/v2/infrav2connect"

	"github.com/metal-stack/api/go/client"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/metal-stack/metal-apiserver/pkg/token"

	"github.com/metal-stack/metal-lib/auditing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type interceptorTestFn func(string, []connect.Interceptor, func(context.Context)) *connect.Handler

func Test_tenantInterceptor_AuditingCtx(t *testing.T) {
	t.Parallel()

	testStore, closer := test.StartRepositoryWithCleanup(t)
	log := testStore.GetLogger()
	defer closer()

	tests := []struct {
		name             string
		method           string
		reqFn            func(ctx context.Context, c client.Client) error
		handler          interceptorTestFn
		token            *apiv2.Token
		existingProjects []*apiv2.ProjectServiceCreateRequest
		existingTenants  []*apiv2.TenantServiceCreateRequest
		wantUser         *auditing.User
		wantErr          string
	}{
		{
			name: "anonymous request against public endpoint",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().Method().List(ctx, &apiv2.MethodServiceListRequest{})
				return err
			},
			method:  apiv2connect.MethodServiceListProcedure,
			handler: handler[apiv2.MethodServiceListRequest, apiv2.MethodServiceListResponse](),
			wantUser: &auditing.User{
				EMail:   "",
				Name:    "",
				Tenant:  "",
				Subject: "",
			},
		},
		{
			name: "request against public endpoint",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().Method().List(ctx, &apiv2.MethodServiceListRequest{})
				return err
			},
			token: &apiv2.Token{
				User:      "john@github",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				AdminRole: nil,
			},
			method:  apiv2connect.MethodServiceListProcedure,
			handler: handler[apiv2.MethodServiceListRequest, apiv2.MethodServiceListResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "john@github",
					Email: new("mail@john"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "mail@john",
				Name:    "",
				Tenant:  "",
				Project: "",
				Subject: "john@github",
			},
		},
		{
			name: "request without token against non-public endpoint",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().IP().Create(ctx, &apiv2.IPServiceCreateRequest{})
				return err
			},
			method:  apiv2connect.IPServiceCreateProcedure,
			handler: handler[apiv2.IPServiceCreateRequest, apiv2.IPServiceCreateResponse](),
			wantErr: "unauthenticated: token must be present when requesting non-public scope method",
		},
		{
			name: "request against self scope method",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().Project().List(ctx, &apiv2.ProjectServiceListRequest{})
				return err
			},
			token: &apiv2.Token{
				Uuid: "a-uuid",
				User: "user@github",
			},
			method:  apiv2connect.ProjectServiceListProcedure,
			handler: handler[apiv2.ProjectServiceListRequest, apiv2.ProjectServiceListResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "user@github",
					Email: new("mail@user"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "mail@user",
				Name:    "",
				Tenant:  "user@github",
				Subject: "user@github",
			},
		},
		{
			name: "project request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().IP().Get(ctx, &apiv2.IPServiceGetRequest{
					Project: "a-project",
				})
				return err
			},
			token: &apiv2.Token{
				User: "user@github",
			},
			method:  apiv2connect.IPServiceGetProcedure,
			handler: handler[apiv2.IPServiceGetRequest, apiv2.IPServiceGetResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "t1",
					Email: new("mail@t1"),
				},
			},
			existingProjects: []*apiv2.ProjectServiceCreateRequest{
				{
					Name:  "a-project",
					Login: "t1",
				},
			},
			wantUser: &auditing.User{
				EMail:   "mail@t1",
				Name:    "",
				Tenant:  "t1",
				Project: "a-project",
				Subject: "user@github",
			},
		},
		{
			name: "tenant request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Apiv2().Tenant().Get(ctx, &apiv2.TenantServiceGetRequest{
					Login: "a-tenant",
				})
				return err
			},
			token: &apiv2.Token{
				User: "user@github",
			},
			method:  apiv2connect.TenantServiceGetProcedure,
			handler: handler[apiv2.TenantServiceGetRequest, apiv2.TenantServiceGetResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "a-tenant",
					Email: new("mail@tenant-a"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "mail@tenant-a",
				Name:    "",
				Tenant:  "a-tenant",
				Subject: "user@github",
			},
		},
		{
			name: "admin list tenant request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Adminv2().Tenant().List(ctx, &adminv2.TenantServiceListRequest{})
				return err
			},
			token: &apiv2.Token{
				User: "user@github",
			},
			method:  adminv2connect.TenantServiceListProcedure,
			handler: handler[adminv2.TenantServiceListRequest, adminv2.TenantServiceListResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "user@github",
					Email: new("mail@github"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "mail@github",
				Name:    "",
				Tenant:  "",
				Subject: "user@github",
			},
		},

		{
			name: "machine register request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Infrav2().Boot().Register(ctx, &infrav2.BootServiceRegisterRequest{
					Uuid: "7c042d8c-2ee1-4c71-b4e9-82953fb9bd94",
				})
				return err
			},
			token: &apiv2.Token{
				User: "7c042d8c-2ee1-4c71-b4e9-82953fb9bd94@metal-stack.dev",
			},
			method:  infrav2connect.BootServiceRegisterProcedure,
			handler: handler[infrav2.BootServiceRegisterRequest, infrav2.BootServiceRegisterResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "user@github",
					Email: new("mail@github"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "",
				Name:    "7c042d8c-2ee1-4c71-b4e9-82953fb9bd94@metal-stack.dev",
				Tenant:  "",
				Subject: "7c042d8c-2ee1-4c71-b4e9-82953fb9bd94",
			},
		},
		{
			name: "pixie sends a machine boot request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Infrav2().Boot().Boot(ctx, &infrav2.BootServiceBootRequest{})
				return err
			},
			token: &apiv2.Token{
				User: "pixiecore@metal-stack.dev",
			},
			method:  infrav2connect.BootServiceBootProcedure,
			handler: handler[infrav2.BootServiceBootRequest, infrav2.BootServiceBootResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "user@github",
					Email: new("mail@github"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "",
				Name:    "pixiecore@metal-stack.dev",
				Tenant:  "",
				Subject: "pixiecore@metal-stack.dev",
			},
		},
		{
			name: "pixie sends a machine dhcp request",
			reqFn: func(ctx context.Context, c client.Client) error {
				_, err := c.Infrav2().Boot().Dhcp(ctx, &infrav2.BootServiceDhcpRequest{
					Uuid:      "7c042d8c-2ee1-4c71-b4e9-82953fb9bd94",
					Partition: "partition-1",
				})
				return err
			},
			token: &apiv2.Token{
				User: "pixiecore@metal-stack.dev",
			},
			method:  infrav2connect.BootServiceDhcpProcedure,
			handler: handler[infrav2.BootServiceDhcpRequest, infrav2.BootServiceDhcpResponse](),
			existingTenants: []*apiv2.TenantServiceCreateRequest{
				{
					Name:  "user@github",
					Email: new("mail@github"),
				},
			},
			wantUser: &auditing.User{
				EMail:   "",
				Name:    "pixiecore@metal-stack.dev",
				Tenant:  "",
				Subject: "pixiecore@metal-stack.dev",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				tenantInterceptor = NewInterceptor(slog.Default(), testStore.GetTenantApiserverClient())
				called            = false

				interceptors = []connect.Interceptor{
					&tokenInjector{token: tt.token},
					tenantInterceptor,
				}
			)

			test.CreateTenants(t, testStore, tt.existingTenants)
			test.CreateProjects(t, testStore, tt.existingProjects)

			defer func() {
				testStore.DeleteProjects()
				testStore.DeleteTenants()
			}()

			mux := http.NewServeMux()
			mux.Handle(tt.method, tt.handler(tt.method, interceptors, func(ctx context.Context) {
				called = true

				user := auditing.GetUserFromContext(ctx)
				assert.Equal(t, tt.wantUser, user)
			}))

			server := httptest.NewServer(mux)
			defer server.Close()

			c, err := client.New(&client.DialConfig{
				BaseURL: server.URL,
				Log:     log,
			})
			require.NoError(t, err)

			require.NotNil(t, tt.reqFn)
			err = tt.reqFn(t.Context(), c)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.True(t, called, "request was not forwarded to next")
		})
	}
}

func handler[Req, Resp any]() interceptorTestFn {
	return func(procedure string, interceptors []connect.Interceptor, test func(context.Context)) *connect.Handler {
		return connect.NewUnaryHandler(
			procedure,
			func(ctx context.Context, r *connect.Request[Req]) (*connect.Response[Resp], error) {
				test(ctx)
				var zero Resp
				return connect.NewResponse(&zero), nil
			},
			connect.WithInterceptors(interceptors...),
		)
	}
}

type tokenInjector struct {
	token *apiv2.Token
}

// WrapStreamingClient implements connect.Interceptor.
func (t *tokenInjector) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		return next(ctx, spec)
	}
}

// WrapStreamingHandler implements connect.Interceptor.
func (t *tokenInjector) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return next(ctx, conn)
	}
}

// WrapUnary implements connect.Interceptor.
func (t *tokenInjector) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, ar connect.AnyRequest) (connect.AnyResponse, error) {
		if t.token != nil {
			ctx = token.ContextWithToken(ctx, t.token)
		}
		return next(ctx, ar)
	}
}
