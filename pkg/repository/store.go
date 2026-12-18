package repository

import (
	"context"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/metal-stack/api/go/errorutil"
	"github.com/metal-stack/metal-apiserver/pkg/async/lease"
	"github.com/metal-stack/metal-apiserver/pkg/async/queue"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/certs"
	"github.com/metal-stack/metal-apiserver/pkg/db/filters"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/headscale"
	"github.com/metal-stack/metal-apiserver/pkg/repository/api"
	"github.com/metal-stack/metal-apiserver/pkg/request"
	"github.com/metal-stack/metal-apiserver/pkg/token"
	"github.com/metal-stack/metal-lib/auditing"
	"github.com/samber/lo"
	"github.com/valkey-io/valkey-go"

	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	ipamv1connect "github.com/metal-stack/go-ipam/api/v1/apiv1connect"
	tenant "github.com/metal-stack/tenant-api/go/client"
)

type (
	Store struct {
		log                         *slog.Logger
		ds                          generic.Datastore
		tc                          tenant.Client
		ipam                        ipamv1connect.IpamServiceClient
		task                        *task.Client
		queue                       *queue.Queue
		lease                       *lease.Client
		component                   valkey.Client
		auditing                    auditing.Auditing
		headscaleClient             *headscale.Client
		certs                       certs.CertStore
		tokens                      token.TokenStore
		issuer                      string
		providerTenant              string
		testInjectProvisioningError bool
	}

	Config struct {
		Log                   *slog.Logger
		Datastore             generic.Datastore
		TenantApiserverClient tenant.Client
		Ipam                  ipamv1connect.IpamServiceClient
		Task                  *task.Client
		Queue                 *queue.Queue
		Lease                 *lease.Client
		Component             valkey.Client
		Auditing              auditing.Auditing
		HeadscaleClient       *headscale.Client
		TokenConfig           TokenConfig

		// TestInjectProvisioningError can be toggled to true for testing purposes to simulate a failing machine provisioning
		TestInjectProvisioningError bool
	}

	TokenConfig struct {
		TokenStore token.TokenStore
		CertStore  certs.CertStore
		// provider tenant, other tenants which are tenant member with owner rights of this tenant can request admin-role-editor,
		// if they have editor or viewer rights, they can request admin-role-viewer.
		ProviderTenant string
		// Issuer to sign the JWT Token with
		Issuer string
	}

	store[R Repo, E Entity, M Message, C CreateMessage, U UpdateMessage, Q Query] struct {
		typed R
		repository[E, M, C, U, Q]
	}
)

func New(c Config) *Store {
	return &Store{
		log:                         c.Log,
		tc:                          c.TenantApiserverClient,
		ipam:                        c.Ipam,
		ds:                          c.Datastore,
		task:                        c.Task,
		queue:                       c.Queue,
		lease:                       c.Lease,
		component:                   c.Component,
		auditing:                    c.Auditing,
		headscaleClient:             c.HeadscaleClient,
		certs:                       c.TokenConfig.CertStore,
		tokens:                      c.TokenConfig.TokenStore,
		issuer:                      c.TokenConfig.Issuer,
		providerTenant:              c.TokenConfig.ProviderTenant,
		testInjectProvisioningError: c.TestInjectProvisioningError,
	}
}

func (s *Store) Task() *task.Client {
	return s.task
}

func (s *Store) IP(project string) IP {
	return s.ip(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedIP() IP {
	return s.ip(nil)
}

func (s *Store) ip(scope *ProjectScope) IP {
	repo := &ipRepository{
		s:     s,
		scope: scope,
	}

	return &store[*ipRepository, *metal.IP, *apiv2.IP, *apiv2.IPServiceCreateRequest, *apiv2.IPServiceUpdateRequest, *apiv2.IPQuery]{
		repository: repo,
		typed:      repo,
	}
}
func (s *Store) Machine(project string) Machine {
	return s.machine(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedMachine() Machine {
	return s.machine(nil)
}

func (s *Store) machine(scope *ProjectScope) Machine {
	repository := &machineRepository{
		s:     s,
		scope: scope,
	}

	return &store[*machineRepository, *metal.Machine, *apiv2.Machine, *apiv2.MachineServiceCreateRequest, *apiv2.MachineServiceUpdateRequest, *apiv2.MachineQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Image() Image {
	repository := &imageRepository{
		s: s,
	}

	return &store[*imageRepository, *metal.Image, *apiv2.Image, *adminv2.ImageServiceCreateRequest, *adminv2.ImageServiceUpdateRequest, *apiv2.ImageQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Component() Component {
	repository := &componentRepository{
		s: s,
	}

	return &store[*componentRepository, *componentEntity, *apiv2.Component, *api.ComponentServiceCreateRequest, *api.ComponentServiceUpdateRequest, *apiv2.ComponentQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Network(project string) Network {
	return s.network(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedNetwork() Network {
	return s.network(nil)
}

func (s *Store) network(scope *ProjectScope) Network {
	repository := &networkRepository{
		s:     s,
		scope: scope,
	}

	return &store[*networkRepository, *metal.Network, *apiv2.Network, *adminv2.NetworkServiceCreateRequest, *adminv2.NetworkServiceUpdateRequest, *apiv2.NetworkQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Project(project string) Project {
	return s.project(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedProject() Project {
	return s.project(nil)
}

func (s *Store) project(scope *ProjectScope) Project {
	repository := &projectRepository{
		s:     s,
		scope: scope,
	}

	return &store[*projectRepository, *projectEntity, *apiv2.Project, *apiv2.ProjectServiceCreateRequest, *apiv2.ProjectServiceUpdateRequest, *apiv2.ProjectQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) ProjectMember(project string) ProjectMember {
	return s.projectMember(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedProjectMember() ProjectMember {
	return s.projectMember(nil)
}

func (s *Store) projectMember(scope *ProjectScope) ProjectMember {
	repository := &projectMemberRepository{
		s:     s,
		scope: scope,
	}

	return &store[*projectMemberRepository, *projectMemberEntity, *apiv2.ProjectMember, *apiv2.ProjectMemberServiceCreateRequest, *apiv2.ProjectMemberServiceUpdateRequest, *apiv2.ProjectMemberQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Tenant() Tenant {
	repository := &tenantRepository{
		s: s,
	}

	return &store[*tenantRepository, *tenantEntity, *apiv2.Tenant, *apiv2.TenantServiceCreateRequest, *apiv2.TenantServiceUpdateRequest, *apiv2.TenantQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) TenantMember(tenant string) TenantMember {
	return s.tenantMember(&TenantScope{
		tenantID: tenant,
	})
}

func (s *Store) UnscopedTenantMember() TenantMember {
	return s.tenantMember(nil)
}

func (s *Store) tenantMember(scope *TenantScope) TenantMember {
	repository := &tenantMemberRepository{
		s:     s,
		scope: scope,
	}

	return &store[*tenantMemberRepository, *tenantMemberEntity, *apiv2.TenantMember, *apiv2.TenantMemberServiceCreateRequest, *apiv2.TenantMemberServiceUpdateRequest, *apiv2.TenantMemberQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) FilesystemLayout() FilesystemLayout {
	repository := &filesystemLayoutRepository{
		s: s,
	}

	return &store[*filesystemLayoutRepository, *metal.FilesystemLayout, *apiv2.FilesystemLayout, *adminv2.FilesystemServiceCreateRequest, *adminv2.FilesystemServiceUpdateRequest, *apiv2.FilesystemServiceListRequest]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Size() Size {
	repository := &sizeRepository{
		s: s,
	}

	return &store[*sizeRepository, *metal.Size, *apiv2.Size, *adminv2.SizeServiceCreateRequest, *adminv2.SizeServiceUpdateRequest, *apiv2.SizeQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) SizeImageConstraint() SizeImageConstraint {
	repository := &sizeImageConstraintRepository{
		s: s,
	}

	return &store[*sizeImageConstraintRepository, *metal.SizeImageConstraint, *apiv2.SizeImageConstraint, *adminv2.SizeImageConstraintServiceCreateRequest, *adminv2.SizeImageConstraintServiceUpdateRequest, *apiv2.SizeImageConstraintQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) SizeReservation(project string) SizeReservation {
	return s.sizeReservation(&ProjectScope{
		projectID: project,
	})
}

func (s *Store) UnscopedSizeReservation() SizeReservation {
	return s.sizeReservation(nil)
}

func (s *Store) sizeReservation(scope *ProjectScope) SizeReservation {
	repository := &sizeReservationRepository{
		s:     s,
		scope: scope,
	}

	return &store[*sizeReservationRepository, *metal.SizeReservation, *apiv2.SizeReservation, *adminv2.SizeReservationServiceCreateRequest, *adminv2.SizeReservationServiceUpdateRequest, *apiv2.SizeReservationQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Partition() Partition {
	repository := &partitionRepository{
		s: s,
	}

	return &store[*partitionRepository, *metal.Partition, *apiv2.Partition, *adminv2.PartitionServiceCreateRequest, *adminv2.PartitionServiceUpdateRequest, *apiv2.PartitionQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Environment() Environment {
	repository := &environmentRepository{
		s: s,
	}

	return &store[*environmentRepository, *metal.Environment, *apiv2.Environment, any, *adminv2.EnvironmentServiceUpdateRequest, any]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Switch() Switch {
	repository := &switchRepository{
		s: s,
	}

	return &store[*switchRepository, *metal.Switch, *apiv2.Switch, *api.SwitchServiceCreateRequest, *adminv2.SwitchServiceUpdateRequest, *apiv2.SwitchQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Audit(tenant string) Audit {
	return s.audit(&TenantScope{
		tenantID: tenant,
	})
}

func (s *Store) UnscopedAudit() Audit {
	return s.audit(nil)
}

func (s *Store) audit(scope *TenantScope) Audit {
	repository := &auditRepository{
		c:     s.auditing,
		scope: scope,
	}

	return &store[*auditRepository, *auditEntity, *apiv2.AuditTrace, any, *auditEntity, *apiv2.AuditQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) Token(user string) Token {
	return s.token(&UserScope{
		user: user,
	})
}

func (s *Store) UnscopedToken() Token {
	return s.token(nil)
}

func (s *Store) token(scope *UserScope) Token {
	patg := func(ctx context.Context, userId string) (*api.ProjectsAndTenants, error) {
		return s.UnscopedProject().AdditionalMethods().GetProjectsAndTenants(ctx, userId)
	}

	repository := &tokenRepository{
		s:          s,
		scope:      scope,
		patg:       patg,
		authorizer: request.NewAuthorizer(s.log, patg),
	}

	return &store[*tokenRepository, *api.TokenWithSecret, *api.TokenWithSecret, *adminv2.TokenServiceCreateRequest, *apiv2.TokenServiceUpdateRequest, *apiv2.TokenQuery]{
		repository: repository,
		typed:      repository,
	}
}

func (s *Store) VPN(project string) *vpn {
	return &vpn{
		s: s,
		scope: &ProjectScope{
			projectID: project,
		},
		c: s.headscaleClient,
	}
}

func (s *Store) UnscopedVPN() *vpn {
	return &vpn{
		s:     s,
		scope: nil,
		c:     s.headscaleClient,
	}
}

func (s *store[R, E, M, C, U, Q]) Create(ctx context.Context, c C) (M, error) {
	var zero M

	err := s.validateCreate(ctx, c)
	if err != nil {
		return zero, errorutil.WrapConnectErr(connect.CodeInvalidArgument, err)
	}

	e, err := s.create(ctx, c)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	converted, err := s.convertToProto(ctx, e)
	if err != nil {
		return zero, protoConversionError(err)
	}

	return converted, nil
}

func (s *store[R, E, M, C, U, Q]) Delete(ctx context.Context, id string) (M, error) {
	var zero M

	e, err := s.get(ctx, id)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	ok := s.matchScope(e)
	if !ok {
		return zero, errorutil.NotFound("%T with id %q not found", e, id)
	}

	err = s.validateDelete(ctx, e)
	if err != nil {
		return zero, errorutil.WrapConnectErr(connect.CodeInvalidArgument, err)
	}

	deleteInfo, err := s.delete(ctx, e)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	converted, err := s.convertToProto(ctx, e)
	if err != nil {
		return zero, protoConversionError(err)
	}

	if deleteInfo != nil {
		converted.GetMeta().DeletionTaskId = deleteInfo.taskID
	}

	return converted, nil
}

func (s *store[R, E, M, C, U, Q]) Find(ctx context.Context, query Q) (M, error) {
	var zero M

	e, err := s.find(ctx, query)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	ok := s.matchScope(e)
	if !ok {
		return zero, errorutil.NotFound("%T not found with query %v", e, query)
	}

	converted, err := s.convertToProto(ctx, e)
	if err != nil {
		return zero, protoConversionError(err)
	}

	return converted, nil
}

func (s *store[R, E, M, C, U, Q]) Get(ctx context.Context, id string) (M, error) {
	var zero M

	e, err := s.get(ctx, id)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	ok := s.matchScope(e)
	if !ok {
		return zero, errorutil.NotFound("%T with id %q not found", e, id)
	}

	converted, err := s.convertToProto(ctx, e)
	if err != nil {
		return zero, protoConversionError(err)
	}

	return converted, nil
}

func (s *store[R, E, M, C, U, Q]) List(ctx context.Context, query Q) ([]M, error) {
	es, err := s.list(ctx, query)
	if err != nil {
		return nil, errorutil.Convert(err)
	}

	var inScope []E

	for _, e := range es {
		ok := s.matchScope(e)
		if !ok {
			continue
		}

		inScope = append(inScope, e)
	}

	if len(inScope) == 0 {
		return nil, nil
	}

	res, err := s.convertToProtoList(ctx, inScope)
	if err != nil {
		return nil, protoConversionError(err)
	}

	return res, nil
}

func (s *store[R, E, M, C, U, Q]) Update(ctx context.Context, id string, u U) (M, error) {
	var zero M

	e, err := s.get(ctx, id)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	ok := s.matchScope(e)
	if !ok {
		return zero, errorutil.NotFound("%T with id %q not found", e, id)
	}

	err = s.validateUpdate(ctx, u, e)
	if err != nil {
		return zero, errorutil.WrapConnectErr(connect.CodeInvalidArgument, err)
	}

	if err = setUpdateMeta(u, e); err != nil {
		return zero, err
	}

	e, err = s.update(ctx, e, u)
	if err != nil {
		return zero, errorutil.Convert(err)
	}

	converted, err := s.convertToProto(ctx, e)
	if err != nil {
		return zero, protoConversionError(err)
	}

	return converted, nil
}

func (s *store[R, E, M, C, U, Q]) AdditionalMethods() R {
	return s.typed
}

func setUpdateMeta(u UpdateMessage, e Entity) error {
	meta := u.GetUpdateMeta()

	if meta == nil {
		// we actually validate this already with protovalidate, but this is for completeness
		return errorutil.InvalidArgument("update meta must be set")
	}

	// ensure optimistic locking, update meta will never be nil ensured by protovalidate
	switch meta.LockingStrategy {
	case apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_UNSPECIFIED, apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_CLIENT:
		e.SetChanged(meta.UpdatedAt.AsTime())
	case apiv2.OptimisticLockingStrategy_OPTIMISTIC_LOCKING_STRATEGY_SERVER:
		// nothing to do, e.Changed will be taken from the fetched database entity
	}

	return nil
}

func getManyByIDs[E generic.Entity](ctx context.Context, s generic.Storage[E], ids []string) (map[string]E, error) {
	// TODO: maybe put this info to troubleshooting guide and not here:
	// Note that rethinkdb limits arrays in a query to 100,000 elements by default (array_limit),
	// so a call with more distinct ids fails. We would need to implement chunking to support higher entity counts.
	ids = lo.Uniq(lo.Compact(ids))
	if len(ids) == 0 {
		return map[string]E{}, nil
	}

	es, err := s.List(ctx, filters.ByIDs(ids...)...)
	if err != nil {
		return nil, err
	}

	return lo.KeyBy(es, func(e E) string { return e.GetID() }), nil
}

func convertEach[E Entity, M Message](ctx context.Context, es []E, convert func(context.Context, E) (M, error)) ([]M, error) {
	res := make([]M, 0, len(es))

	for _, e := range es {
		converted, err := convert(ctx, e)
		if err != nil {
			return nil, err
		}

		res = append(res, converted)
	}

	return res, nil
}

func protoConversionError(err error) error {
	return errorutil.WrapConnectErr(connect.CodeInternal, fmt.Errorf("error during proto conversion: %w", err))
}
