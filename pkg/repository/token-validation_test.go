package repository

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/metalstack/api/v2/apiv2connect"
	"github.com/metal-stack/api/go/metalstack/infra/v2/infrav2connect"
	"github.com/metal-stack/metal-apiserver/pkg/certs"
	"github.com/metal-stack/metal-apiserver/pkg/repository/api"
	"github.com/metal-stack/metal-apiserver/pkg/request"
	"github.com/metal-stack/metal-apiserver/pkg/token"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	machineID1 = "de240964-ff9f-4e3d-95b2-8a96e43788f1"
	machineID2 = "fa350875-ee8f-4e3d-95b2-8a96e43788f2"
	project1   = "00000000-0000-0000-0000-000000000000"
	project2   = "11111111-1111-1111-1111-111111111111"
	tenant1    = "mascots"
	tenant2    = "animals"
)

func Test_roleAndPermissionCombinations(t *testing.T) {
	t.Parallel()

	type state struct {
		providerTenant string
		projectRoles   map[string]apiv2.ProjectRole
		tenantRoles    map[string]apiv2.TenantRole
		getterErr      error
	}
	tests := []struct {
		name         string
		sessionToken *apiv2.Token
		req          *apiv2.TokenServiceCreateRequest
		state        state
		wantError    error
		wantToken    *apiv2.Token
	}{
		// ============================================================================
		// 1. BASELINE — empty / no roles / no permissions
		// ============================================================================
		{
			name: "bare token with no roles or permissions",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_UNSPECIFIED,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "bare token",
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.FailedPrecondition(`invalid token type for token creation: "TOKEN_TYPE_UNSPECIFIED"`),
		},
		{
			name: "USER token with empty roles can create empty token",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "from user token",
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "from user token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "API token with no roles can create empty token",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "from api token",
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "from api token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
			},
		},

		// ============================================================================
		// 2. ADMIN ROLE
		//   session nil/EDITOR/VIEWER x request nil/EDITOR/VIEWER
		// ============================================================================
		{
			name: "admin EDITOR session can create admin EDITOR token as provider tenant OWNER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin editor token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "admin editor token",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin VIEWER session can create admin VIEWER token as provider tenant VIEWER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin viewer token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "admin viewer token",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin VIEWER session cannot create admin EDITOR token as provider tenant VIEWER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin editor token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.admin.v2.ComponentService/Delete" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "admin VIEWER session cannot elevate to admin EDITOR token as provider tenant OWNER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin editor token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.admin.v2.ComponentService/Delete" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "admin EDITOR session can create admin VIEWER token as provider tenant OWNER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin viewer token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "admin viewer token",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin EDITOR session cannot create admin VIEWER token without provider tenant membership",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin viewer token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`the following method "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "USER token without admin can obtain admin EDITOR as provider tenant OWNER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "become admin flow for provider tenant users",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "become admin flow for provider tenant users",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "USER token without admin can obtain admin VIEWER as provider tenant VIEWER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "become admin viewer flow for provider tenant users",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "become admin viewer flow for provider tenant users",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "USER token without admin can obtain admin VIEWER as provider tenant EDITOR",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "become admin viewer flow for provider tenant users",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "become admin viewer flow for provider tenant users",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "USER token cannot obtain admin EDITOR as provider tenant VIEWER",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become editor",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantError: errorutil.PermissionDenied(`your provider tenant membership only allows "ADMIN_ROLE_VIEWER", but you requested "ADMIN_ROLE_EDITOR"`),
		},
		{
			name: "USER token cannot obtain admin EDITOR as provider tenant EDITOR",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become editor",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`your provider tenant membership only allows "ADMIN_ROLE_VIEWER", but you requested "ADMIN_ROLE_EDITOR"`),
		},
		{
			name: "USER token cannot obtain admin EDITOR as provider tenant GUEST",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become editor",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_GUEST,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.admin.v2.AuditService/Get" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "USER token cannot obtain admin VIEWER when not in provider tenant",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become admin",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.admin.v2.AuditService/Get" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "USER token cannot obtain admin VIEWER when not in provider tenant even if other owner memberships are present",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
					tenant1:       apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become admin",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.admin.v2.AuditService/Get" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "token cannot obtain admin VIEWER when not in provider tenant even if other owner memberships are present",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
					tenant1:       apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "cannot become admin",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "API token with admin EDITOR cannot create admin token without provider tenant membership",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "admin token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`the following method "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "session token has admin role but does not request admin role",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "no admin requested",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "no admin requested",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "no admin role in session or request",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "no admin",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "phippy",
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "no admin",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				Permissions:  []*apiv2.MethodPermission{},
			},
		},

		// ============================================================================
		// 3. TENANT ROLE VARIATIONS
		//   single / multiple / wildcard / wrong subject / role escalation
		// ============================================================================
		{
			name: "session and request share same tenant role",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "tenant token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "tenant token",
				TokenType:    *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "cannot request tenant subject without tenant membership",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "tenant token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`requested tenant roles are not allowed: [%s]`, tenant1),
		},
		{
			name: "session has tenant but no tenant membership in database",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "tenant token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles:    map[string]apiv2.TenantRole{},
			},
			wantError: errorutil.PermissionDenied(`requested tenant roles are not allowed: [%s]`, tenant1),
		},
		{
			name: "session tenant wildcard allows database tenant subject",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					"*": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "wildcard tenant",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "wildcard tenant",
				TokenType:    *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session tenant wildcard does not allow tenant subjects that are not in the database",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					"*": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "wildcard tenant",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant2: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`requested tenant roles are not allowed: [%s]`, tenant1),
		},
		// - users can not obtain wildcard roles in any form at the moment.
		// - make sure api tokens can not elevate their permissions with wildcards (because they were scoped to specific roles)
		{
			name: "user can request wildcard tenant permissions",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Tenant{
							Tenant: &apiv2.TenantPermissions{
								Login:   request.AnySubject,
								Methods: []string{apiv2connect.AuditServiceListProcedure},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: request.AnySubject,
						Methods: []string{apiv2connect.AuditServiceListProcedure},
					},
				},
			},
		},
		{
			name: "user token can request wildcard tenant roles",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "wildcard tenant",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					"*": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant2: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`requested tenant roles are not allowed: [*]`),
		},
		{
			name: "API token can not request wildcard tenant roles (as it would widen up the permission scope of the issued token)",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "wildcard tenant",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					"*": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant2: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`requested tenant roles are not allowed: [*]`),
		},
		{
			name: "tenant role escalation from VIEWER to EDITOR is not allowed",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "escalated tenant",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.api.v2.ProjectService/Create" is not allowed on any of the requested subjects: [%s]`, tenant1),
		},
		{
			name: "tenant role from OWNER to EDITOR (same subject) succeeds",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "downgraded tenant role",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "downgraded tenant role",
				TokenType:    *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "multiple tenants in session, one in request",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
					tenant2: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "single of multiple",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
					tenant2: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "single of multiple",
				TokenType:    *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "multiple tenants in session, elevation in request not possible",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
					tenant2: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "single of multiple",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant2: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
					tenant2: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantError: errorutil.PermissionDenied(`method "/metalstack.api.v2.ProjectService/Create" is not allowed on subject %q with your current user permissions`, tenant2),
		},
		{
			name: "request for TENANT_ROLE_UNSPECIFIED fails",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "unspecified tenant role",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_UNSPECIFIED,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`requested tenant role: "TENANT_ROLE_UNSPECIFIED" is not allowed`),
		},

		// ============================================================================
		// 4. PROJECT ROLE VARIATIONS
		// ============================================================================
		{
			name: "session and request share same project role",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "project token",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "project token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session lacks project subject — fails",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "project token",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`requested project roles are not allowed: [%s]`, project1),
		},
		{
			name: "database lacks project subject — fails",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "project token",
				TenantRoles: map[string]apiv2.TenantRole{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`requested project roles are not allowed: [%s]`, project1),
		},
		{
			name: "session has project wildcard allows database project subject",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					"*": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "wildcard project",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session has project wildcard does not allow missing database project subject",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					"*": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project2: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`requested project roles are not allowed: [%s]`, project2),
		},
		// FIXME: as above with tenants, add tests for requesting project role wildcards
		{
			name: "project role escalation from VIEWER to EDITOR fails",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "escalated project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.api.v2.IPService/Create" is not allowed on any of the requested subjects: [%s]`, project1),
		},
		{
			name: "project OWNER to EDITOR downgrade succeeds",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "downgraded project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "downgraded project",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		// TODO: add test for requesting project role / permission when being tenant viewer / guest

		// ============================================================================
		// 5. MACHINE ROLE VARIATIONS
		// ============================================================================
		{
			name: "admin token can request a wildcard machine role token",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "pixiecore",
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "pixiecore",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin token with restricted machine roles cannot request wildcard",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "restricted admin token escalates",
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`requested machine roles are not allowed: [*]`),
		},
		{
			name: "admin viewer token cannot request machine editor",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "admin viewer escalates machine role",
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.infra.v2.BootService/InstallationSucceeded" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "admin viewer token can request machine viewer",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin editor token can request machine viewer",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session and request share same machine role",
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine token",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantToken: &apiv2.Token{
				User:        "pixie-core",
				Description: "machine token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session lacks machine — fails",
			sessionToken: &apiv2.Token{
				User:         "pixie-core",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine token",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`requested machine roles are not allowed: [%s]`, machineID1),
		},
		{
			name: "session machine wildcard allows any machine",
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					"*": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard machine",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID2: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantToken: &apiv2.Token{
				User:        "pixie-core",
				Description: "wildcard machine",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					machineID2: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "session has one machine, request asks for different machine — fails",
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "different machine",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID2: apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`requested machine roles are not allowed: [%s]`, machineID2),
		},
		{
			name: "machine VIEWER cannot request machine EDITOR (same subject)",
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine role escalation",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.infra.v2.BootService/InstallationSucceeded" is not allowed on any of the requested subjects: [%s]`, machineID1),
		},
		{
			name: "user cannot request machine role",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine token",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`requested machine roles are not allowed: [%s]`, machineID1),
		},
		{
			name: "single-machine token cannot escalate to a wildcard machine permission",
			sessionToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Machine{
							Machine: &apiv2.MachinePermissions{
								Uuid:    request.AnySubject,
								Methods: []string{infrav2connect.BootServiceRegisterProcedure},
							},
						},
					},
				},
			},
			wantError: errorutil.PermissionDenied(
				`method %q is not allowed on subject %q with your current user permissions`, infrav2connect.BootServiceRegisterProcedure, request.AnySubject,
			),
		},
		{
			name: "single-machine token can request its own machine",
			sessionToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Machine{
							Machine: &apiv2.MachinePermissions{
								Uuid:    machineID1,
								Methods: []string{infrav2connect.BootServiceRegisterProcedure},
							},
						},
					},
				},
			},
			wantToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: machineID1,
						Methods: []string{infrav2connect.BootServiceRegisterProcedure},
					},
				},
			},
		},
		{
			name: "single-machine token cannot request another machine",
			sessionToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Machine{
							Machine: &apiv2.MachinePermissions{
								Uuid:    machineID2,
								Methods: []string{infrav2connect.BootServiceRegisterProcedure},
							},
						},
					},
				},
			},
			wantError: errorutil.PermissionDenied(
				`method %q is not allowed on subject %q with your current user permissions`, infrav2connect.BootServiceRegisterProcedure, machineID2,
			),
		},
		{
			name: "wildcard-machine token can request a wildcard machine permission",
			sessionToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				MachineRoles: map[string]apiv2.MachineRole{
					request.AnySubject: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Machine{
							Machine: &apiv2.MachinePermissions{
								Uuid:    request.AnySubject,
								Methods: []string{infrav2connect.BootServiceRegisterProcedure},
							},
						},
					},
				},
			},
			wantToken: &apiv2.Token{
				User:      "pixie-core",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: request.AnySubject,
						Methods: []string{infrav2connect.BootServiceRegisterProcedure},
					},
				},
			},
		},
		{
			// Guard against over-restriction: a project wildcard request must stay
			// allowed. Its subject is resolved against the caller's live project
			// membership at request time (unlike a machine wildcard), so a fix that
			// simply rejects every "*" subject would wrongly break this.
			name: "project wildcard permission is still allowed for a project member",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			state: state{
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: request.AnySubject,
								Methods: []string{apiv2connect.IPServiceGetProcedure},
							},
						},
					},
				},
			},
			wantToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: request.AnySubject,
						Methods: []string{apiv2connect.IPServiceGetProcedure},
					},
				},
			},
		},

		// ============================================================================
		// 6. INFRA ROLE VARIATIONS
		// ============================================================================
		{
			name: "admin EDITOR session can create infra EDITOR token",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "infra editor token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "infra editor token",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},
		{
			name: "admin VIEWER session requesting infra EDITOR fails",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "infra editor token",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.infra.v2.BMCService/BMCCommandDone" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "non-admin session with infra role directly fails",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "infra alone",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.infra.v2.BMCService/BMCCommandDone" is not allowed on any of the requested subjects: [*]`),
		},
		{
			name: "infra VIEWER can create infra VIEWER token",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "infra viewer",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_VIEWER.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "infra viewer",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				InfraRole:    apiv2.InfraRole_INFRA_ROLE_VIEWER.Enum(),
				Permissions:  []*apiv2.MethodPermission{},
			},
		},

		// ============================================================================
		// 7. EXPLICIT PERMISSION VARIATIONS
		//   The second validation pass uses fullUserToken which only gets
		//   ProjectRoles/TenantRoles from PAT + MachineRoles/InfraRole from session.
		//   Explicit Permissions are NOT carried into fullUserToken.
		//   So the PAT must provide role coverage for any requested permission.
		// ============================================================================
		{
			name: "session has permission, request same permission",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "permission token",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "permission token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
		},
		{
			name: "session lacks permission method",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "unknown method",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`the following method "/metalstack.api.v2.IPService/Get" is not allowed on any of the requested subjects: [%s]`, project1),
		},
		{
			name: "database lacks permission method",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "unknown method",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`invalid permissions requested: requesting method for project "00000000-0000-0000-0000-000000000000" but available projects are: []`),
		},
		{
			name: "user requests permission in wrong api permission scope",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "unknown method",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Self{
							Self: &apiv2.SelfPermissions{
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`invalid permissions requested: requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "self"`),
		},
		{
			name: "user cannot request permissions for a project without membership",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "permission token",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project2,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			wantError: errorutil.PermissionDenied(`invalid permissions requested: requesting method for project "11111111-1111-1111-1111-111111111111" but available projects are: [00000000-0000-0000-0000-000000000000]`),
		},
		{
			name: "session permission with wildcard subject grants any subject",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard permission",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project2,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`invalid permissions requested: requesting method for project "11111111-1111-1111-1111-111111111111" but available projects are: [00000000-0000-0000-0000-000000000000]`),
		},
		{
			name: "session permission with wildcard subject grants permissions to own project",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard permission",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "wildcard permission",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
		},
		{
			name: "grant to invalid subject should not be possible",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard permission",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: "hello my name is phippy?",
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project2: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errors.New(`validation error: permissions[0].project.project: must be '*' or a uuid`),
		},
		{
			name: "session permission with wildcard subject grants any subject",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wildcard permission",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "wildcard permission",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
		},
		{
			name: "(drifted token / offboarding scenario) session permission for subject A, request for subject B — fails",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "wrong subject",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project2,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project2: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantError: errorutil.PermissionDenied(`method "/metalstack.api.v2.IPService/Get" is not allowed on subject %q with your current user permissions`, project2),
		},
		{
			name: "user has wildcard permissions, multiple permissions in request, all allowed",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{
							"/metalstack.api.v2.IPService/Get",
							"/metalstack.api.v2.IPService/List",
						},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "multiple permissions",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/List"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "multiple permissions",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get", "/metalstack.api.v2.IPService/List"},
					},
				},
			},
		},
		{
			name: "user subject permissions, multiple permissions in request, all allowed",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{
							"/metalstack.api.v2.IPService/Get",
							"/metalstack.api.v2.IPService/List",
						},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "multiple permissions",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/List"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "multiple permissions",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get", "/metalstack.api.v2.IPService/List"},
					},
				},
			},
		},

		// ============================================================================
		// 8. MIXED ROLE COMBINATIONS
		// ============================================================================
		{
			name: "admin + project role combination",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				AdminRole:   apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "admin with project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				AdminRole:   apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			state: state{
				providerTenant: "phippy",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				tenantRoles: map[string]apiv2.TenantRole{
					"phippy": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "admin with project",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				AdminRole:   apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "tenant + project roles together",
			sessionToken: &apiv2.Token{
				User:        "phippy",
				Permissions: []*apiv2.MethodPermission{},
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "tenant and project",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "tenant and project",
				TokenType:   *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "machine + tenant role combination",
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine and tenant",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantToken: &apiv2.Token{
				User:        "pixie-core",
				Description: "machine and tenant",
				TokenType:   *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "permission + project role combination",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "permission and project",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Project{
							Project: &apiv2.ProjectPermissions{
								Project: project1,
								Methods: []string{"/metalstack.api.v2.IPService/Get"},
							},
						},
					},
				},

				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "permission and project",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: project1,
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
		},
		{
			name: "all role types empty request succeeds",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description:  "all empty",
				Permissions:  []*apiv2.PermissionsByVisibility{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				MachineRoles: map[string]apiv2.MachineRole{},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantToken: &apiv2.Token{
				User:         "phippy",
				Description:  "all empty",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
				MachineRoles: map[string]apiv2.MachineRole{},
			},
		},

		// ============================================================================
		// 9. EDGE CASES
		// ============================================================================
		{
			name: "expiration exceeds max",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "too long",
				Expires:     durationpb.New(366 * 24 * time.Hour),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errors.New(`validation error: expires: must be greater than or equal to 600s and less than 31536001s`),
		},
		{
			name: "expiration falls below min",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "too long",
				Expires:     durationpb.New(1 * time.Minute),
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errors.New(`validation error: expires: must be greater than or equal to 600s and less than 31536001s`),
		},
		{
			name: "PAT getter fails",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "getter fails",
			},
			state: state{
				providerTenant: "metal-stack",
				getterErr:      errors.New("getter failed"),
			},
			wantError: errorutil.Internal(`getter failed`),
		},
		{
			name: "unknown method in request permissions",
			sessionToken: &apiv2.Token{
				User:      "phippy",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "*",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "unknown method",
				Permissions: []*apiv2.PermissionsByVisibility{
					{
						Visibility: &apiv2.PermissionsByVisibility_Self{
							Self: &apiv2.SelfPermissions{
								Methods: []string{"/metalstack.api.v2.UnknownService/Get"},
							},
						},
					},
				},
			},
			state: state{
				providerTenant: "metal-stack",
			},
			wantError: errorutil.PermissionDenied(`invalid permissions requested: requested method "/metalstack.api.v2.UnknownService/Get" is not contained in the api`),
		},
		{
			name: "USER token creates token with project from PAT",
			sessionToken: &apiv2.Token{
				User:         "phippy",
				TokenType:    apiv2.TokenType_TOKEN_TYPE_USER,
				Permissions:  []*apiv2.MethodPermission{},
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "project token",
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
			},
			state: state{
				providerTenant: "metal-stack",
				projectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			wantToken: &apiv2.Token{
				User:        "phippy",
				Description: "project token",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
				TenantRoles: map[string]apiv2.TenantRole{},
				Permissions: []*apiv2.MethodPermission{},
			},
		},
		{
			name: "token create with only machine role and tenant role succeeds",
			// FIXME review
			sessionToken: &apiv2.Token{
				User:        "pixie-core",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.TokenServiceCreateRequest{
				Description: "machine and tenant viewer",
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			wantToken: &apiv2.Token{
				User:        "pixie-core",
				Description: "machine and tenant viewer",
				TokenType:   *apiv2.TokenType_TOKEN_TYPE_API.Enum(),
				MachineRoles: map[string]apiv2.MachineRole{
					machineID1: apiv2.MachineRole_MACHINE_ROLE_VIEWER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
				Permissions: []*apiv2.MethodPermission{},
			},
		},

		// TODO: As we have a adminv2.TokenServiceCreateRequest we can extent tests which create tokens for different users.
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(token.ContextWithToken(t.Context(), tt.sessionToken))
			defer cancel()

			s := miniredis.RunT(t)
			c := redis.NewClient(&redis.Options{Addr: s.Addr()})

			tokenStore := token.NewRedisStore(c)
			certStore := certs.NewRedisStore(&certs.Config{
				RedisClient: c,
			})

			projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
				if tt.state.getterErr != nil {
					return nil, tt.state.getterErr
				}
				return &api.ProjectsAndTenants{
					ProjectRoles: tt.state.projectRoles,
					TenantRoles:  tt.state.tenantRoles,
				}, nil
			}
			log := slog.Default()

			tokenRepo := tokenRepository{
				s: &Store{
					log:            log,
					certs:          certStore,
					tokens:         tokenStore,
					issuer:         "http://test",
					providerTenant: tt.state.providerTenant,
				},
				scope: &UserScope{
					user: tt.sessionToken.User,
				},
				patg:       projectsAndTenantsGetter,
				authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
			}

			err := protovalidate.Validate(tt.req)
			if tt.wantError == nil {
				require.NoError(t, err)
			}
			if err != nil {
				if diff := cmp.Diff(tt.wantError.Error(), err.Error()); diff != "" {
					t.Errorf("diff = %s", diff)
				}

				return
			}

			req := &adminv2.TokenServiceCreateRequest{
				TokenCreateRequest: tt.req,
			}

			err = tokenRepo.validateCreate(ctx, req)
			switch {
			case tt.wantError != nil && err != nil:
				if dff := cmp.Diff(tt.wantError.Error(), err.Error()); dff != "" {
					t.Fatal(dff)
				}

				return
			case tt.wantError != nil && err == nil:
				t.Fatalf("want error %q, got nil", tt.wantError.Error())
			case err != nil:
				t.Fatalf("want response, got error %q", err.Error())
			}

			response, err := tokenRepo.create(ctx, req)

			switch {
			case tt.wantError != nil && err != nil:
				if diff := cmp.Diff(tt.wantError.Error(), err.Error()); diff != "" {
					t.Errorf("diff = %s", diff)
				}
			case tt.wantError != nil && err == nil:
				t.Fatalf("want error %q, got response %q", tt.wantError, response)
			case err != nil:
				t.Fatalf("want response, got error %q", err)

			default:
				if response.Secret == "" {
					t.Error("response secret for token may not be empty")
				}
				require.NotNil(t, tt.wantToken, "token returned, nil expected")

				got := response.Token
				assert.Equal(t, tt.wantToken.Description, got.Description, "description")
				assert.Equal(t, tt.wantToken.User, got.User, "user id")
				assert.Equal(t, tt.wantToken.TokenType, got.TokenType, "token type")
				assert.Equal(t, tt.wantToken.AdminRole, got.AdminRole, "admin role")
				if diff := cmp.Diff(tt.wantToken.Permissions, got.Permissions, protocmp.Transform()); diff != "" {
					t.Errorf("permissions diff = %s", diff)
				}
				assert.Equal(t, tt.wantToken.ProjectRoles, got.ProjectRoles, "project roles")
				assert.Equal(t, tt.wantToken.TenantRoles, got.TenantRoles, "tenant roles")
				assert.Equal(t, tt.wantToken.MachineRoles, got.MachineRoles, "machine roles")
				if tt.wantToken.InfraRole != nil {
					assert.Equal(t, tt.wantToken.InfraRole, got.InfraRole, "infra role")
				}
			}
		})
	}
}

func Test_validatePermissions(t *testing.T) {
	t.Parallel()

	type state struct {
		providerTenant string
		projectRoles   map[string]apiv2.ProjectRole
		tenantRoles    map[string]apiv2.TenantRole
	}

	tests := []struct {
		name    string
		state   state
		perms   []*apiv2.PermissionsByVisibility
		wantErr string
	}{
		{
			name: "admin visibility succeeds for admin user",
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Admin{
						Admin: &apiv2.AdminPermissions{
							Methods: []string{"/metalstack.admin.v2.TenantService/List"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "admin visibility fails for non-admin user",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Admin{
						Admin: &apiv2.AdminPermissions{
							Methods: []string{"/metalstack.admin.v2.TenantService/List"},
						},
					},
				},
			},
			wantErr: "admin api permission are only allowed for admins",
		},
		{
			name: "admin visibility with wrong method fails",
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Admin{
						Admin: &apiv2.AdminPermissions{
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "admin"`,
		},
		{
			name: "infra visibility succeeds with correct method",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Infra{
						Infra: &apiv2.InfraPermissions{
							Methods: []string{"/metalstack.infra.v2.BootService/Boot"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "infra visibility with wrong method fails",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Infra{
						Infra: &apiv2.InfraPermissions{
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "infra"`,
		},
		{
			name: "machine visibility succeeds with correct method",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Machine{
						Machine: &apiv2.MachinePermissions{
							Uuid:    machineID1,
							Methods: []string{"/metalstack.infra.v2.BootService/Register"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "machine visibility with wrong method fails",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Machine{
						Machine: &apiv2.MachinePermissions{
							Uuid:    machineID1,
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "machine"`,
		},
		{
			name: "public visibility succeeds with correct method",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Public{
						Public: &apiv2.PublicPermissions{
							Methods: []string{"/metalstack.api.v2.MethodService/List"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "public visibility with wrong method fails",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Public{
						Public: &apiv2.PublicPermissions{
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "public"`,
		},
		{
			name: "self visibility succeeds with correct method",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Self{
						Self: &apiv2.SelfPermissions{
							Methods: []string{"/metalstack.api.v2.TokenService/Create"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "self visibility with wrong method fails",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Self{
						Self: &apiv2.SelfPermissions{
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "self"`,
		},
		{
			name: "tenant visibility succeeds for non-admin user with tenant membership",
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Tenant{
						Tenant: &apiv2.TenantPermissions{
							Login:   tenant1,
							Methods: []string{"/metalstack.api.v2.TenantService/Get"},
						},
					},
				},
			},
			wantErr: "",
		},
		{
			name: "tenant visibility fails for non-admin user without tenant membership",
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant2: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Tenant{
						Tenant: &apiv2.TenantPermissions{
							Login:   tenant1,
							Methods: []string{"/metalstack.api.v2.TenantService/Get"},
						},
					},
				},
			},
			wantErr: `requesting method for tenant "mascots" but available tenants are: [animals]`,
		},
		{
			name: "tenant visibility with wrong method scope fails",
			state: state{
				providerTenant: "metal-stack",
				tenantRoles: map[string]apiv2.TenantRole{
					tenant1: apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Tenant{
						Tenant: &apiv2.TenantPermissions{
							Login:   tenant1,
							Methods: []string{"/metalstack.api.v2.IPService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.IPService/Get" is of visibility "project", not of visibility "tenant"`,
		},
		{
			name: "method not found in any visibility fails",
			state: state{
				providerTenant: "metal-stack",
			},
			perms: []*apiv2.PermissionsByVisibility{
				{
					Visibility: &apiv2.PermissionsByVisibility_Self{
						Self: &apiv2.SelfPermissions{
							Methods: []string{"/metalstack.api.v2.UnknownService/Get"},
						},
					},
				},
			},
			wantErr: `requested method "/metalstack.api.v2.UnknownService/Get" is not contained in the api`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()

			projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
				return &api.ProjectsAndTenants{
					ProjectRoles: tt.state.projectRoles,
					TenantRoles:  tt.state.tenantRoles,
				}, nil
			}

			log := slog.Default()

			tokenRepo := tokenRepository{
				s: &Store{
					log:            log,
					providerTenant: tt.state.providerTenant,
				},
				patg:       projectsAndTenantsGetter,
				authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
			}

			pat, err := projectsAndTenantsGetter(ctx, "")
			require.NoError(t, err)

			err = tokenRepo.validatePermissions(ctx, tt.perms, pat)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func Test_validateCreate_edgeCases(t *testing.T) {
	t.Parallel()

	t.Run("unscoped token repository", func(t *testing.T) {
		tokenRepo := tokenRepository{
			scope: nil,
		}

		err := tokenRepo.validateCreate(t.Context(), &adminv2.TokenServiceCreateRequest{})
		require.EqualError(t, err, errorutil.FailedPrecondition("tokens cannot be created unscoped").Error())
	})

	t.Run("no token in context", func(t *testing.T) {
		log := slog.Default()
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}

		tokenRepo := tokenRepository{
			s: &Store{
				log: log,
			},
			scope: &UserScope{
				user: "phippy",
			},
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		err := tokenRepo.validateCreate(t.Context(), &adminv2.TokenServiceCreateRequest{
			TokenCreateRequest: &apiv2.TokenServiceCreateRequest{
				Description: "no token",
			},
		})
		require.EqualError(t, err, errorutil.Unauthenticated("no token found in request").Error())
	})

	t.Run("session token has invalid type", func(t *testing.T) {
		log := slog.Default()
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}

		tokenRepo := tokenRepository{
			s: &Store{
				log: log,
			},
			scope: &UserScope{
				user: "phippy",
			},
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		sessionToken := &apiv2.Token{
			User:      "phippy",
			TokenType: apiv2.TokenType_TOKEN_TYPE_UNSPECIFIED,
		}
		ctx := token.ContextWithToken(t.Context(), sessionToken)

		err := tokenRepo.validateCreate(ctx, &adminv2.TokenServiceCreateRequest{
			TokenCreateRequest: &apiv2.TokenServiceCreateRequest{
				Description: "invalid type",
			},
		})
		require.EqualError(t, err, errorutil.FailedPrecondition(`invalid token type for token creation: "TOKEN_TYPE_UNSPECIFIED"`).Error())
	})

	t.Run("non-admin cannot specify token user", func(t *testing.T) {
		log := slog.Default()
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}

		tokenRepo := tokenRepository{
			s: &Store{
				log: log,
			},
			scope: &UserScope{
				user: "phippy",
			},
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		sessionToken := &apiv2.Token{
			User:      "phippy",
			TokenType: apiv2.TokenType_TOKEN_TYPE_API,
		}
		ctx := token.ContextWithToken(t.Context(), sessionToken)

		anotherUser := "another-user"
		err := tokenRepo.validateCreate(ctx, &adminv2.TokenServiceCreateRequest{
			TokenCreateRequest: &apiv2.TokenServiceCreateRequest{
				Description: "for another user",
			},
			User: &anotherUser,
		})
		require.EqualError(t, err, errorutil.PermissionDenied("no permissions to create tokens for other users").Error())
	})

	t.Run("infra editor cannot specify token user without machine roles", func(t *testing.T) {
		log := slog.Default()
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}

		tokenRepo := tokenRepository{
			s: &Store{
				log: log,
			},
			scope: &UserScope{
				user: "pixie-core",
			},
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		sessionToken := &apiv2.Token{
			User:      "pixie-core",
			TokenType: apiv2.TokenType_TOKEN_TYPE_API,
			InfraRole: apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
		}
		ctx := token.ContextWithToken(t.Context(), sessionToken)

		anotherUser := "metal-hammer"
		err := tokenRepo.validateCreate(ctx, &adminv2.TokenServiceCreateRequest{
			TokenCreateRequest: &apiv2.TokenServiceCreateRequest{
				Description: "for another user",
			},
			User: &anotherUser,
		})
		require.EqualError(t, err, errorutil.PermissionDenied("no permissions to create tokens for other users").Error())
	})

	t.Run("admin can specify token user for another user", func(t *testing.T) {
		s := miniredis.RunT(t)
		c := redis.NewClient(&redis.Options{Addr: s.Addr()})
		tokenStore := token.NewRedisStore(c)
		certStore := certs.NewRedisStore(&certs.Config{
			RedisClient: c,
		})

		log := slog.Default()
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{
				TenantRoles: map[string]apiv2.TenantRole{
					"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
			}, nil
		}

		tokenRepo := tokenRepository{
			s: &Store{
				log:            log,
				certs:          certStore,
				tokens:         tokenStore,
				issuer:         "http://test",
				providerTenant: "metal-stack",
			},
			scope: &UserScope{
				user: "phippy",
			},
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		sessionToken := &apiv2.Token{
			User:         "admin-user",
			TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
			AdminRole:    apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			Permissions:  []*apiv2.MethodPermission{},
			ProjectRoles: map[string]apiv2.ProjectRole{},
			TenantRoles:  map[string]apiv2.TenantRole{},
		}
		ctx := token.ContextWithToken(t.Context(), sessionToken)

		anotherUser := "another-user"
		req := &adminv2.TokenServiceCreateRequest{
			TokenCreateRequest: &apiv2.TokenServiceCreateRequest{
				Description:  "for another user",
				ProjectRoles: map[string]apiv2.ProjectRole{},
				TenantRoles:  map[string]apiv2.TenantRole{},
			},
			User: &anotherUser,
		}

		err := tokenRepo.validateCreate(ctx, req)
		require.NoError(t, err)

		resp, err := tokenRepo.create(ctx, req)
		require.NoError(t, err)
		require.Equal(t, anotherUser, resp.Token.User)
		require.NotEmpty(t, resp.Secret)
	})
}

func Test_validateTokenRequest_subjectEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("project role UNSPECIFIED fails", func(t *testing.T) {
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}
		log := slog.Default()

		tokenRepo := tokenRepository{
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		currentToken := &apiv2.Token{
			User:      "test",
			TokenType: apiv2.TokenType_TOKEN_TYPE_API,
			ProjectRoles: map[string]apiv2.ProjectRole{
				project1: apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
			},
		}
		requestedToken := &apiv2.Token{
			ProjectRoles: map[string]apiv2.ProjectRole{
				project1: apiv2.ProjectRole_PROJECT_ROLE_UNSPECIFIED,
			},
		}

		err := tokenRepo.validateTokenRequest(t.Context(), currentToken, requestedToken)
		require.EqualError(t, err, `requested project role: "PROJECT_ROLE_UNSPECIFIED" is not allowed`)
	})

	t.Run("empty permissions on current token causes method not allowed without subjects", func(t *testing.T) {
		projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
			return &api.ProjectsAndTenants{}, nil
		}
		log := slog.Default()

		tokenRepo := tokenRepository{
			patg:       projectsAndTenantsGetter,
			authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
		}

		currentToken := &apiv2.Token{
			User:         "test",
			TokenType:    apiv2.TokenType_TOKEN_TYPE_API,
			TenantRoles:  map[string]apiv2.TenantRole{},
			ProjectRoles: map[string]apiv2.ProjectRole{},
		}
		requestedToken := &apiv2.Token{
			Permissions: []*apiv2.MethodPermission{
				{
					Subject: "",
					Methods: []string{"/metalstack.api.v2.IPService/Get"},
				},
			},
		}

		err := tokenRepo.validateTokenRequest(t.Context(), currentToken, requestedToken)
		require.Error(t, err)
		require.Contains(t, err.Error(), `the following method "/metalstack.api.v2.IPService/Get" is not allowed on any of the requested subjects`)
	})
}
func Test_validateTokenRequest(t *testing.T) {
	t.Parallel()
	inOneHour := timestamppb.New(time.Now().Add(time.Hour))
	tests := []struct {
		name           string
		pat            *api.ProjectsAndTenants
		token          *apiv2.Token
		req            *apiv2.Token
		providerTenant string
		wantErr        error
	}{
		{
			name: "simple token with empty permissions and roles",
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "",
						Methods: []string{""},
					},
				},
			},
			req: &apiv2.Token{
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				User:        "abc",
				Description: "i don't need any permissions",
				Expires:     inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        nil,
		},
		// Inherited Permissions
		{
			name: "simple token with no permissions but project role",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"ae8d2493-41ec-4efd-bbb4-81085b20b6fe": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					"ae8d2493-41ec-4efd-bbb4-81085b20b6fe": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			req: &apiv2.Token{
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				User:        "test",
				Description: "i want to get a cluster for this project",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "ae8d2493-41ec-4efd-bbb4-81085b20b6fe",
						Methods: []string{
							"/metalstack.api.v2.IPService/Get",
						},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        nil,
		},
		// // Permissions from Token
		{
			name: "simple token with one project and permission",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
			req: &apiv2.Token{
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				User:        "test",
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        nil,
		},
		{
			name: "simple token with unknown method",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.UnknownService/Get"},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New(`unknown method "/metalstack.api.v2.UnknownService/Get"`),
		},
		{
			name: "simple token with one project and permission, wrong project given",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
					"cde": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "sfs",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "cde",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("method \"/metalstack.api.v2.IPService/Get\" is not allowed on subject \"cde\" with your current user permissions"),
		},
		{
			name: "simple token with one project and permission, wrong message given",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "sfs",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
			req: &apiv2.Token{
				Description: "i want to list clusters",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/List"},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("the following method \"/metalstack.api.v2.IPService/List\" is not allowed on any of the requested subjects: [abc]"),
		},
		{
			name: "simple token with one project and permission, wrong messages given",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "sfs",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{
							"/metalstack.api.v2.IPService/Create",
							"/metalstack.api.v2.IPService/Get",
							"/metalstack.api.v2.IPService/Delete",
						},
					},
				},
			},
			req: &apiv2.Token{
				Description: "i want to get and list clusters",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{
							"/metalstack.api.v2.IPService/Get",
							"/metalstack.api.v2.IPService/List",
						},
					},
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("the following method \"/metalstack.api.v2.IPService/List\" is not allowed on any of the requested subjects: [abc]"),
		},
		// Roles from Token
		{
			name: "token has no role",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"john@github": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("requested tenant roles are not allowed: [john@github]"),
		},
		{
			name: "token has to low role",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("the following method \"/metalstack.api.v2.ProjectService/Create\" is not allowed"),
		},
		{
			name: "token request has unspecified role",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"abc": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "abc",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_UNSPECIFIED,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("requested tenant role: \"TENANT_ROLE_UNSPECIFIED\" is not allowed"),
		},
		// AdminSubjects
		{
			name:           "requested admin role but is not allowed",
			providerTenant: "metal-stack",
			pat: &api.ProjectsAndTenants{
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get admin access",
				AdminRole:   new(apiv2.AdminRole_ADMIN_ROLE_VIEWER),
				Expires:     inOneHour,
			},
			wantErr: errors.New("the following method \"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo\" is not allowed on any of the requested subjects: [*]"),
		},
		{
			name:           "requested admin role but is only viewer of admin orga",
			providerTenant: "company-a@github",
			pat: &api.ProjectsAndTenants{
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_VIEWER,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get admin access",
				AdminRole:   new(apiv2.AdminRole_ADMIN_ROLE_EDITOR),
				Expires:     inOneHour,
			},
			wantErr: errors.New("the following method \"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo\" is not allowed on any of the requested subjects: [*]"),
		},
		{
			name:           "token requested admin role but is editor in admin orga",
			providerTenant: "company-a@github",
			pat: &api.ProjectsAndTenants{
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "company-a@github",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get admin access",
				AdminRole:   new(apiv2.AdminRole_ADMIN_ROLE_EDITOR),
				Expires:     inOneHour,
			},
			wantErr: errors.New("the following method \"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo\" is not allowed on any of the requested subjects: [*]"),
		},
		{
			name:           "token requested admin role and has admin role editor",
			providerTenant: "company-a@github",
			pat: &api.ProjectsAndTenants{
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
			},
			token: &apiv2.Token{
				User:      "company-a@github",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				TenantRoles: map[string]apiv2.TenantRole{
					"company-a@github": apiv2.TenantRole_TENANT_ROLE_EDITOR,
				},
				AdminRole: new(apiv2.AdminRole_ADMIN_ROLE_EDITOR),
			},
			req: &apiv2.Token{
				User:        "company-a@github",
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				Description: "i want to get admin access",
				AdminRole:   new(apiv2.AdminRole_ADMIN_ROLE_EDITOR),
				Expires:     inOneHour,
			},
			wantErr: nil,
		},
		// Infra Roles
		{
			name:           "admin editor requested infra editor",
			providerTenant: "company-admin@github",
			token: &apiv2.Token{
				User:      "company-admin@github",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				AdminRole: apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			},
			req: &apiv2.Token{
				User:        "company-admin@github",
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				Description: "metal-bmc token",
				InfraRole:   apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
				Expires:     inOneHour,
			},
			wantErr: nil,
		},
		{
			name:           "admin viewer requested infra editor",
			providerTenant: "company-admin@github",
			token: &apiv2.Token{
				User:      "company-admin@github",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				AdminRole: apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			},
			req: &apiv2.Token{
				Description: "metal-bmc token",
				InfraRole:   apiv2.InfraRole_INFRA_ROLE_EDITOR.Enum(),
				Expires:     inOneHour,
			},
			wantErr: errors.New("the following method \"/metalstack.infra.v2.BMCService/BMCCommandDone\" is not allowed on any of the requested subjects: [*]"),
		},
		// Mixed role and permissions
		{
			name: "token has no role",
			pat: &api.ProjectsAndTenants{
				ProjectRoles: map[string]apiv2.ProjectRole{
					"ae8d2493-41ec-4efd-bbb4-81085b20b6fe": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			token: &apiv2.Token{
				User:      "test",
				TokenType: apiv2.TokenType_TOKEN_TYPE_API,
				ProjectRoles: map[string]apiv2.ProjectRole{
					"ae8d2493-41ec-4efd-bbb4-81085b20b6fe": apiv2.ProjectRole_PROJECT_ROLE_OWNER,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get a cluster",
				Permissions: []*apiv2.MethodPermission{
					{
						Subject: "ae8d2493-41ec-4efd-bbb4-81085b20b6fe",
						Methods: []string{"/metalstack.api.v2.IPService/Get"},
					},
					{
						Subject: "internet",
						Methods: []string{"/metalstack.admin.v2.NetworkService/Create"},
					},
				},
				TenantRoles: map[string]apiv2.TenantRole{
					"john@github": apiv2.TenantRole_TENANT_ROLE_OWNER,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("requested tenant roles are not allowed: [john@github]"),
		},

		// Machine Roles
		{
			name: "token has no machine role",
			token: &apiv2.Token{
				User:        "test",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
			},
			req: &apiv2.Token{
				Description: "i want to get access to a machine",
				MachineRoles: map[string]apiv2.MachineRole{
					"de240964-ff9f-4e3d-95b2-8a96e43788f1": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("requested machine roles are not allowed: [de240964-ff9f-4e3d-95b2-8a96e43788f1]"),
		},
		{
			name: "token has machine role, matching request succeeds",
			pat:  &api.ProjectsAndTenants{},
			token: &apiv2.Token{
				User:        "test",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					"de240964-ff9f-4e3d-95b2-8a96e43788f1": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.Token{
				User:        "test",
				Uuid:        "3ebe2404-e62c-4886-8530-e81b62a6453c",
				Description: "i want to get access to a machine",
				MachineRoles: map[string]apiv2.MachineRole{
					"de240964-ff9f-4e3d-95b2-8a96e43788f1": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        nil,
		},
		{
			name: "token has different machine role, forbidden machine in request",
			pat:  &api.ProjectsAndTenants{},
			token: &apiv2.Token{
				User:        "test",
				TokenType:   apiv2.TokenType_TOKEN_TYPE_API,
				Permissions: []*apiv2.MethodPermission{},
				MachineRoles: map[string]apiv2.MachineRole{
					"de240964-ff9f-4e3d-95b2-8a96e43788f1": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
			},
			req: &apiv2.Token{
				Description: "i want to get access to a different machine",
				MachineRoles: map[string]apiv2.MachineRole{
					"de240964-ff9f-4e3d-95b2-8a96e43788f2": apiv2.MachineRole_MACHINE_ROLE_EDITOR,
				},
				Expires: inOneHour,
			},
			providerTenant: "metal-stack",
			wantErr:        errors.New("requested machine roles are not allowed: [de240964-ff9f-4e3d-95b2-8a96e43788f2]"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.token.User == "" {
				t.Errorf("no user in token specified")
			}

			if tt.wantErr == nil {
				// Execute proto based validation
				err := protovalidate.Validate(tt.req)
				require.NoError(t, err)
			}

			projectsAndTenantsGetter := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
				return tt.pat, nil
			}
			log := slog.Default()

			tokenRepo := tokenRepository{
				s: &Store{
					log: log,
				},
				patg:       projectsAndTenantsGetter,
				authorizer: request.NewAuthorizer(log, projectsAndTenantsGetter),
			}

			gotErr := tokenRepo.validateTokenRequest(t.Context(), tt.token, tt.req)

			t.Log(gotErr)
			if tt.wantErr != nil {
				require.EqualError(t, gotErr, tt.wantErr.Error())
			} else if gotErr != nil {
				require.NoError(t, gotErr)
			}
		})
	}
}

func Test_isAdminRoleRequestAllowed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		providerTenant string
		tenantRoles    map[string]apiv2.TenantRole
		requestedRole  *apiv2.AdminRole
		wantErr        error
	}{
		{
			name:           "no admin role requested is always allowed",
			providerTenant: "metal-stack",
			requestedRole:  nil,
			wantErr:        nil,
		},
		{
			name:           "admin role requested without provider tenant membership is rejected",
			providerTenant: "metal-stack",
			requestedRole:  apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			wantErr:        errors.New(`requested adminrole "ADMIN_ROLE_EDITOR" is not allowed because you are not member of provider tenant`),
		},
		{
			name:           "admin role requested with membership in a different tenant is rejected",
			providerTenant: "metal-stack",
			tenantRoles: map[string]apiv2.TenantRole{
				tenant1: apiv2.TenantRole_TENANT_ROLE_OWNER,
			},
			requestedRole: apiv2.AdminRole_ADMIN_ROLE_VIEWER.Enum(),
			wantErr:       errors.New(`requested adminrole "ADMIN_ROLE_VIEWER" is not allowed because you are not member of provider tenant`),
		},
		{
			name:           "admin editor role requested as provider tenant owner is allowed",
			providerTenant: "metal-stack",
			tenantRoles: map[string]apiv2.TenantRole{
				"metal-stack": apiv2.TenantRole_TENANT_ROLE_OWNER,
			},
			requestedRole: apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			wantErr:       nil,
		},
		{
			name:           "admin editor role requested as provider tenant viewer is rejected",
			providerTenant: "metal-stack",
			tenantRoles: map[string]apiv2.TenantRole{
				"metal-stack": apiv2.TenantRole_TENANT_ROLE_VIEWER,
			},
			requestedRole: apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
			wantErr:       errors.New(`your provider tenant membership only allows "ADMIN_ROLE_VIEWER", but you requested "ADMIN_ROLE_EDITOR"`),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokenRepo := tokenRepository{
				s: &Store{
					log:            slog.Default(),
					providerTenant: tt.providerTenant,
				},
			}

			pat := &api.ProjectsAndTenants{
				TenantRoles: tt.tenantRoles,
			}

			err := tokenRepo.isAdminRoleRequestAllowed(pat, tt.requestedRole)
			if tt.wantErr != nil {
				require.EqualError(t, err, tt.wantErr.Error())
				return
			}
			require.NoError(t, err)
		})
	}
}
