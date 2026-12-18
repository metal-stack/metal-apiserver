package test

import (
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/lib/pq"
	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	ipamv1 "github.com/metal-stack/go-ipam/api/v1"
	"github.com/metal-stack/go-ipam/api/v1/apiv1connect"
	"github.com/metal-stack/metal-apiserver/pkg/async/lease"
	"github.com/metal-stack/metal-apiserver/pkg/async/queue"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/certs"
	"github.com/metal-stack/metal-apiserver/pkg/db/filters"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic/pg"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/routing"
	"github.com/metal-stack/metal-apiserver/pkg/headscale"
	"github.com/metal-stack/metal-apiserver/pkg/invite"
	"github.com/metal-stack/metal-apiserver/pkg/repository"
	"github.com/metal-stack/metal-apiserver/pkg/repository/api"
	tokencommon "github.com/metal-stack/metal-apiserver/pkg/token"
	"github.com/metal-stack/metal-lib/auditing"
	auditingmemory "github.com/metal-stack/metal-lib/auditing/memory"
	tenant "github.com/metal-stack/tenant-api/go/client"
	tenantv1 "github.com/metal-stack/tenant-api/go/tenant/api/v1"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/valkey-io/valkey-go"
	"google.golang.org/protobuf/types/known/durationpb"
	r "gopkg.in/rethinkdb/rethinkdb-go.v6"
)

const (
	DefaultProviderTenant = "metal-stack"
	TokenIssuer           = "https://test.io"
)

// TODO should we make all methods return/consume the teststore ?
type (
	testStore struct {
		t testing.TB
		*repository.Store
		log         *slog.Logger
		ds          generic.Datastore
		rethink     generic.Datastore
		routingPgDB *sql.DB
		// routingPgTables are the postgres tables of the routed entities.
		routingPgTables []string
		dbName          string
		queryExecutor   *r.Session
		ipam            apiv1connect.IpamServiceClient
		ipamcloser      func()

		projectInviteStore invite.ProjectInviteStore
		tenantInviteStore  invite.TenantInviteStore
		tokenStore         tokencommon.TokenStore
		certStore          certs.CertStore

		// only use this when you are very certain about it!!
		tc                     tenant.Client
		rc                     *redis.Client
		vc                     valkey.Client
		hc                     *headscale.Client
		mr                     *miniredis.Miniredis
		headscaleControllerURL string
		queue                  *queue.Queue

		audit auditing.Auditing
	}

	testOpt any

	testOptPostgres struct {
		with bool
	}
	testOptValkey struct {
		with bool
	}
	testOptRethink struct {
		with bool
	}
	testOptRouting struct {
		config routing.Config
	}
	testOptHeadscale struct {
		with bool
	}
	testOptContainer struct {
		with bool
	}
	testOptProviderTenant struct {
		t string
	}
	testOptRenewCertBeforeExpiration struct {
		renew *time.Duration
	}
	testOptInjectProvisioningError struct {
		inject bool
	}
)

// WithPostgres if set to true a postgres database container is started, defaults to false.
func WithPostgres(with bool) *testOptPostgres {
	return &testOptPostgres{
		with: with,
	}
}

// WithValkey if set to true a valkey database container is started, defaults to false.
func WithValkey(with bool) *testOptValkey {
	return &testOptValkey{
		with: with,
	}
}

// DBRoutingEnv is the environment variable that configures the storage router
// when a test does not pass an explicit WithRoutingConfig option. It uses the
// same compact format as production (see routing.Parse), e.g.
// "default=postgres" runs every entity against postgres. An empty value keeps
// everything on rethinkdb.
const DBRoutingEnv = "DB_ROUTING"

// WithRoutingConfig enables the configuration-driven storage router. A postgres
// container is started for the entities whose mode is "postgres" or "both"; the
// remaining entities stay on rethink. Requires rethink to be enabled.
func WithRoutingConfig(config routing.Config) *testOptRouting {
	return &testOptRouting{config: config}
}

// WithRethink if set to true a rethink database container is started, defaults to false.
func WithRethink(with bool) *testOptRethink {
	return &testOptRethink{
		with: with,
	}
}

// WithRethink if set to true a rethink database container is started, defaults to false.
func WithHeadscale(with bool) *testOptHeadscale {
	return &testOptHeadscale{
		with: with,
	}
}

// WithContainers if set to false, no database containers are started, defaults to true.
func WithContainers(with bool) *testOptContainer {
	return &testOptContainer{
		with: with,
	}
}

func WithProviderTenant(t string) *testOptProviderTenant {
	return &testOptProviderTenant{
		t: t,
	}
}

func WithRenewCertBeforeExpiration(renew *time.Duration) *testOptRenewCertBeforeExpiration {
	return &testOptRenewCertBeforeExpiration{
		renew: renew,
	}
}

func WithInjectProvisioningError(inject bool) *testOptInjectProvisioningError {
	return &testOptInjectProvisioningError{
		inject: inject,
	}
}

func StartRepositoryWithCleanup(t testing.TB, testOpts ...testOpt) (*testStore, func()) {
	lvl := slog.LevelDebug
	if os.Getenv("CI") != "" {
		lvl = slog.LevelError
	}

	var (
		withPostgres   = false
		withValkey     = false
		withRethink    = true
		withHeadscale  = false
		withContainers = true

		withInjectProvisioningError = false

		providerTenant            = DefaultProviderTenant
		renewCertBeforeExpiration *time.Duration
		routingConfig             *routing.Config
		log                       = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
	)

	for _, opt := range testOpts {
		switch o := opt.(type) {
		case *testOptPostgres:
			withPostgres = o.with
		case *testOptValkey:
			withValkey = o.with
		case *testOptRethink:
			withRethink = o.with
		case *testOptRouting:
			cfg := o.config
			routingConfig = &cfg
		case *testOptHeadscale:
			withHeadscale = o.with
		case *testOptContainer:
			withContainers = o.with
		case *testOptProviderTenant:
			providerTenant = o.t
		case *testOptRenewCertBeforeExpiration:
			renewCertBeforeExpiration = o.renew
		case *testOptInjectProvisioningError:
			withInjectProvisioningError = o.inject
		default:
			t.Errorf("unsupported test option: %T", o)
		}
	}

	if !withContainers {
		withPostgres = false
		withRethink = false
		withValkey = false
	}

	// When the test does not configure the storage router explicitly, fall
	// back to the DB_ROUTING environment variable. It uses the same compact
	// format as production (routing.Parse), so CI can run the whole suite
	// against a different backend mix (e.g. DB_ROUTING=default=postgres)
	// without touching individual tests. Tests without a database (e.g.
	// WithContainers(false)) are not affected by it.
	if routingConfig == nil && withRethink {
		if cfgStr := os.Getenv(DBRoutingEnv); cfgStr != "" {
			cfg, err := routing.Parse(cfgStr)
			require.NoError(t, err, "invalid %s configuration", DBRoutingEnv)
			routingConfig = &cfg
		}
	}

	var (
		rc                     *redis.Client
		vc                     valkey.Client
		hc                     *headscale.Client
		mr                     *miniredis.Miniredis
		headscaleControllerURL string
		valkeyCloser           func()
		ds                     generic.Datastore
		opts                   r.ConnectOpts
		rethinkCloser          func()
		headscaleCloser        func()
		session                *r.Session
	)

	if withRethink {
		ds, opts, rethinkCloser = StartRethink(t, log)
		var err error
		session, err = r.Connect(opts)
		require.NoError(t, err)
	}
	rethinkDS := ds

	// Wire the configuration-driven storage router on top of the rethink
	// datastore. A postgres container is only started when at least one entity
	// is configured for postgres.
	var (
		routingPgCloser func()
		routingPgDB     *sql.DB
		routingPgTables []string
		routingWatcher  *pg.Watcher
	)
	if routingConfig != nil {
		require.True(t, withRethink, "the routing datastore requires rethink to be enabled")

		pgDB, pgDSN, pgCloser := StartPostgresWithDSN(t, log)
		routingPgCloser = pgCloser
		routingPgDB = pgDB

		watcher, err := pg.NewWatcher(log, pgDB, pgDSN)
		require.NoError(t, err)
		routingWatcher = watcher

		routed, err := routing.NewDatastore(log, *routingConfig, ds, pgDB, routing.WithPostgresWatcher(watcher))
		require.NoError(t, err)
		ds = routed
		routingPgTables = routed.PostgresTableNames()
	}

	if withValkey {
		rc, vc, _, valkeyCloser = StartValkey(t)
	} else {
		rc, vc, mr, valkeyCloser = StartValkey(t, WithMiniRedis(true))
	}

	if withHeadscale {
		hc, headscaleControllerURL, headscaleCloser = StartHeadscale(t)
	}

	projectInviteStore := invite.NewProjectRedisStore(rc)
	tenantInviteStore := invite.NewTenantRedisStore(rc)
	tokenStore := tokencommon.NewRedisStore(rc)
	certStore := certs.NewRedisStore(&certs.Config{RedisClient: rc, RenewCertBeforeExpiration: renewCertBeforeExpiration})

	auditingBackend, err := auditingmemory.NewMemory(auditing.Config{
		Component: api.AuditingComponent,
		Log:       log,
	}, auditingmemory.MemoryConfig{})
	require.NoError(t, err)

	ipam, ipamCloser := StartIpam(t)

	var (
		tc                    tenant.Client
		tenantApiserverCloser func()

		task  = task.NewClient(log, rc)
		queue = queue.New(log, vc)
	)

	if withPostgres {
		tc, tenantApiserverCloser = StartTenantApiserverWithPostgres(t, log)
	} else {
		tc, tenantApiserverCloser = StartTenantApiserverInMemory(t, log)
	}

	config := repository.Config{
		Log:                   log,
		TenantApiserverClient: tc,
		Datastore:             ds,
		Ipam:                  ipam,
		Task:                  task,
		Queue:                 queue,
		Lease:                 lease.New(log, vc, lease.Config{}),
		Component:             vc, // Use same valkey instance as queue for tests
		Auditing:              auditingBackend,
		HeadscaleClient:       hc,
		TokenConfig: repository.TokenConfig{
			TokenStore:     tokenStore,
			CertStore:      certStore,
			ProviderTenant: providerTenant,
			Issuer:         TokenIssuer,
		},
		TestInjectProvisioningError: withInjectProvisioningError,
	}

	repo := repository.New(config)

	asyncCloser := StartAsynqServer(t, log.WithGroup("asynq"), repo, rc)

	closer := func() {
		if withRethink {
			rethinkCloser()
		}
		if routingWatcher != nil {
			_ = routingWatcher.Close()
		}
		if routingPgCloser != nil {
			routingPgCloser()
		}
		ipamCloser()
		tenantApiserverCloser()
		asyncCloser()
		_ = rc.Close()
		if valkeyCloser != nil {
			valkeyCloser()
		}
		if headscaleCloser != nil {
			headscaleCloser()
		}
	}

	return &testStore{
		t:                      t,
		Store:                  repo,
		log:                    log,
		ds:                     ds,
		rethink:                rethinkDS,
		routingPgDB:            routingPgDB,
		routingPgTables:        routingPgTables,
		dbName:                 opts.Database,
		queryExecutor:          session,
		ipam:                   ipam,
		ipamcloser:             ipamCloser,
		projectInviteStore:     projectInviteStore,
		tenantInviteStore:      tenantInviteStore,
		tokenStore:             tokenStore,
		certStore:              certStore,
		tc:                     tc,
		rc:                     rc,
		vc:                     vc,
		audit:                  auditingBackend,
		hc:                     hc,
		mr:                     mr,
		headscaleControllerURL: headscaleControllerURL,
		queue:                  queue,
	}, closer
}

func (s *testStore) Cleanup(t testing.TB) {
	s.DeleteProjects()
	s.DeleteTenants()
	DeleteIPs(t, s)
	DeleteNetworks(t, s)

	tokens, err := s.tokenStore.AdminList(t.Context())
	require.NoError(t, err)

	for _, tok := range tokens {
		require.NoError(t, s.tokenStore.Revoke(t.Context(), tok.User, tok.Uuid))
	}

	tables := s.ds.GetTableNames()

	for _, tableName := range tables {
		_, err := r.DB(databaseNameFromT(t)).Table(tableName).Delete().RunWrite(s.queryExecutor, r.RunOpts{Context: t.Context()})
		require.NoError(t, err)
	}

	if s.routingPgDB != nil {
		// The postgres table names differ from the RethinkDB ones for some
		// entities (events), so the routing datastore's names are used.
		for _, tableName := range s.routingPgTables {
			_, err := s.routingPgDB.ExecContext(t.Context(), "DELETE FROM "+pq.QuoteIdentifier(tableName))
			require.NoError(t, err)
		}
	}

	for i := range 100 {
		err := s.ds.AsnPool().ReleaseUniqueInteger(t.Context(), uint(i+1))
		require.NoError(t, err)
		err = s.ds.VrfPool().ReleaseUniqueInteger(t.Context(), uint(i+1))
		require.NoError(t, err)
	}

	toks, err := s.tokenStore.AdminList(t.Context())
	require.NoError(t, err)

	for _, tok := range toks {
		require.NoError(t, s.tokenStore.Revoke(t.Context(), tok.User, tok.Uuid))
	}
}

func (t *testStore) GetLogger() *slog.Logger {
	return t.log
}

func (t *testStore) GetDatastore() generic.Datastore {
	return t.ds
}

func (t *testStore) GetProjectInviteStore() invite.ProjectInviteStore {
	return t.projectInviteStore
}

func (t *testStore) GetTenantInviteStore() invite.TenantInviteStore {
	return t.tenantInviteStore
}

func (t *testStore) GetTokenStore() tokencommon.TokenStore {
	return t.tokenStore
}

func (t *testStore) GetCertStore() certs.CertStore {
	return t.certStore
}

func (t *testStore) GetMiniRedis() *miniredis.Miniredis {
	return t.mr
}

func (t *testStore) GetTenantApiserverClient() tenant.Client {
	return t.tc
}

func (t *testStore) GetIpamClient() apiv1connect.IpamServiceClient {
	return t.ipam
}

func (t *testStore) GetRedisClient() *redis.Client {
	return t.rc
}

func (t *testStore) GetValkeyClient() valkey.Client {
	return t.vc
}

func (t *testStore) GetHeadscaleClient() *headscale.Client {
	return t.hc
}

func (t *testStore) GetHeadscaleControllerURL() string {
	return t.headscaleControllerURL
}

func (t *testStore) GetAuditBackend() auditing.Auditing {
	return t.audit
}

func (t *testStore) GetQueue() *queue.Queue {
	return t.queue
}

func (t *testStore) GetToken(subject string, cr *apiv2.TokenServiceCreateRequest) *apiv2.Token {
	resp, err := t.UnscopedToken().AdditionalMethods().CreateApiTokenWithoutPermissionCheck(t.t.Context(), subject, cr)
	require.NoError(t.t, err)
	return resp.GetToken()
}

func (t *testStore) GetEventContainer(machineID string) *metal.ProvisioningEventContainer {
	resp, err := t.ds.Event().Find(t.t.Context(), filters.Event(machineID)...)
	require.NoError(t.t, err)
	return resp
}

func CreateImages(t testing.TB, testStore *testStore, images []*adminv2.ImageServiceCreateRequest) map[string]*apiv2.Image {
	imageMap := map[string]*apiv2.Image{}
	for _, img := range images {
		i, err := testStore.Image().Create(t.Context(), img)
		require.NoError(t, err)
		imageMap[i.Id] = i
	}
	return imageMap
}

func CreateFilesystemLayouts(t testing.TB, testStore *testStore, fsls []*adminv2.FilesystemServiceCreateRequest) map[string]*apiv2.FilesystemLayout {
	fslMap := map[string]*apiv2.FilesystemLayout{}
	for _, fsl := range fsls {
		fsl, err := testStore.FilesystemLayout().Create(t.Context(), fsl)
		require.NoError(t, err)
		fslMap[fsl.Id] = fsl
	}
	return fslMap
}

func CreateIPs(t testing.TB, testStore *testStore, ips []*apiv2.IPServiceCreateRequest) map[string]*apiv2.IP {
	ipMap := map[string]*apiv2.IP{}
	for _, ip := range ips {
		i, err := testStore.UnscopedIP().Create(t.Context(), ip)
		require.NoError(t, err)
		ipMap[i.Ip] = i
	}
	return ipMap
}

func CreateMachinesWithAllocation(t testing.TB, testStore *testStore, machines []*apiv2.MachineServiceCreateRequest) map[string]*apiv2.Machine {
	machineMap := map[string]*apiv2.Machine{}
	for _, machine := range machines {
		m, err := testStore.UnscopedMachine().Create(t.Context(), machine)
		require.NoError(t, err)
		machineMap[m.Uuid] = m
	}
	return machineMap
}

func CreateMachines(t testing.TB, testStore *testStore, machines []*metal.Machine) map[string]*metal.Machine {
	machineMap := map[string]*metal.Machine{}
	for _, machine := range machines {
		m, err := testStore.ds.Machine().Create(t.Context(), machine)
		require.NoError(t, err)
		event := &metal.ProvisioningEventContainer{
			ID:         machine.ID,
			Events:     metal.ProvisioningEvents{},
			Liveliness: metal.MachineLivelinessAlive,
		}
		_, err = testStore.ds.Event().Create(t.Context(), event)
		require.NoError(t, err)
		machineMap[m.ID] = m
	}
	return machineMap
}

func DhcpMachines(t testing.TB, testStore *testStore, bootRequests []*infrav2.BootServiceDhcpRequest) {
	for _, req := range bootRequests {
		_, err := testStore.UnscopedMachine().AdditionalMethods().Dhcp(t.Context(), req)
		require.NoError(t, err)
	}
}

func RegisterMachines(t testing.TB, testStore *testStore, registerRequests []*infrav2.BootServiceRegisterRequest) {
	for _, req := range registerRequests {
		_, err := testStore.UnscopedMachine().AdditionalMethods().Register(t.Context(), req)
		require.NoError(t, err)
	}
}

func CreateNetworks(t testing.TB, testStore *testStore, nws []*adminv2.NetworkServiceCreateRequest) map[string]*apiv2.Network {
	networkMap := map[string]*apiv2.Network{}

	for _, nw := range nws {
		resp, err := testStore.UnscopedNetwork().Create(t.Context(), nw)
		require.NoError(t, err)
		networkMap[resp.Id] = resp
	}

	return networkMap
}

func DeleteNetworks(t testing.TB, testStore *testStore) {
	nsResp, err := testStore.ipam.ListNamespaces(t.Context(), &ipamv1.ListNamespacesRequest{})
	require.NoError(t, err)

	for _, ns := range nsResp.Namespace {
		resp, err := testStore.ipam.ListPrefixes(t.Context(), &ipamv1.ListPrefixesRequest{
			Namespace: new(ns),
		})
		require.NoError(t, err)

		for _, prefix := range resp.Prefixes {
			_, err := testStore.ipam.DeletePrefix(t.Context(), &ipamv1.DeletePrefixRequest{
				Cidr:      prefix.Cidr,
				Namespace: new(ns),
			})
			require.NoError(t, err)
		}
	}

	_, err = r.DB(testStore.dbName).Table("network").Delete().RunWrite(testStore.queryExecutor)
	require.NoError(t, err)

	deletePostgresEntities(t, testStore, "Network")
}

// deletePostgresEntities clears the postgres-backed entities of the given types.
// It is a no-op when the store does not use the routing postgres backend.
func deletePostgresEntities(t testing.TB, testStore *testStore, entityTypes ...string) {
	if testStore.routingPgDB == nil {
		return
	}
	for _, entityType := range entityTypes {
		execIgnoreUndefinedTable(t, testStore.routingPgDB, "DELETE FROM "+pq.QuoteIdentifier(strings.ToLower(entityType)))
	}
}

// execIgnoreUndefinedTable runs a statement, ignoring "undefined_table" (42P01)
// errors. It is used for cleanup of postgres tables that only exist for entities
// configured to use the postgres backend.
func execIgnoreUndefinedTable(t testing.TB, db *sql.DB, query string, args ...any) {
	_, err := db.ExecContext(t.Context(), query, args...)

	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "42P01" {
		return
	}

	require.NoError(t, err)
}

func DeleteIPs(t testing.TB, testStore *testStore) {
	ips, err := testStore.ds.IP().List(t.Context())
	require.NoError(t, err)

	for _, ip := range ips {
		_, err = testStore.ipam.ReleaseIP(t.Context(), &ipamv1.ReleaseIPRequest{
			PrefixCidr: ip.ParentPrefixCidr,
			Ip:         ip.IPAddress,
			Namespace:  ip.Namespace,
		})

		// some tests only create ips directly in the database, it is fine when they do not exist in the ipam
		if errorutil.IsNotFound(err) {
			continue
		}

		require.NoError(t, err)
	}

	_, err = r.DB(testStore.dbName).Table("ip").Delete().RunWrite(testStore.queryExecutor)
	require.NoError(t, err)

	deletePostgresEntities(t, testStore, "IP")
}

func DeleteMachines(t testing.TB, testStore *testStore) {
	_, err := r.DB(testStore.dbName).Table("machine").Delete().RunWrite(testStore.queryExecutor)
	require.NoError(t, err)

	deletePostgresEntities(t, testStore, "Machine")
}

func (t *testStore) DeleteTenants() {
	ts, err := t.tc.Apiv1().Tenant().List(t.t.Context(), &tenantv1.TenantServiceListRequest{})
	require.NoError(t.t, err)

	for _, tenant := range ts.Tenants {
		_, err = t.tc.Apiv1().Tenant().Delete(t.t.Context(), &tenantv1.TenantServiceDeleteRequest{Id: tenant.Meta.Id})
		require.NoError(t.t, err)
	}
}

func (t *testStore) DeleteTenantInvites() {
	ts, err := t.tc.Apiv1().Tenant().List(t.t.Context(), &tenantv1.TenantServiceListRequest{})
	require.NoError(t.t, err)

	for _, tenant := range ts.Tenants {
		invites, err := t.tenantInviteStore.ListInvites(t.t.Context(), tenant.Meta.Id)
		require.NoError(t.t, err)

		for _, invite := range invites {
			err = t.tenantInviteStore.DeleteInvite(t.t.Context(), invite)
			require.NoError(t.t, err)
		}
	}
}

func (t *testStore) DeleteProjects() {
	ps, err := t.tc.Apiv1().Project().List(t.t.Context(), &tenantv1.ProjectServiceListRequest{})
	require.NoError(t.t, err)

	for _, p := range ps.Projects {
		_, err = t.tc.Apiv1().Project().Delete(t.t.Context(), &tenantv1.ProjectServiceDeleteRequest{Id: p.Meta.Id})
		require.NoError(t.t, err)
	}
}

func (t *testStore) DeleteProjectInvites() {
	ts, err := t.tc.Apiv1().Project().List(t.t.Context(), &tenantv1.ProjectServiceListRequest{})
	require.NoError(t.t, err)

	for _, project := range ts.Projects {
		invites, err := t.projectInviteStore.ListInvites(t.t.Context(), project.Meta.Id)
		require.NoError(t.t, err)

		for _, invite := range invites {
			err = t.projectInviteStore.DeleteInvite(t.t.Context(), invite)
			require.NoError(t.t, err)
		}
	}
}

func AllocateNetworks(t testing.TB, testStore *testStore, nws []*apiv2.NetworkServiceCreateRequest) map[string]*apiv2.Network {
	networkMap := map[string]*apiv2.Network{}

	for _, nw := range nws {
		req := &adminv2.NetworkServiceCreateRequest{
			Project:       &nw.Project,
			Name:          nw.Name,
			Description:   nw.Description,
			Partition:     nw.Partition,
			ParentNetwork: nw.ParentNetwork,
			Labels:        nw.Labels,
			Length:        nw.Length,
			AddressFamily: nw.AddressFamily,
			Type:          apiv2.NetworkType_NETWORK_TYPE_CHILD, // Non Admins can only create Child Networks
		}

		resp, err := testStore.UnscopedNetwork().Create(t.Context(), req)
		require.NoError(t, err)

		networkMap[*resp.Name] = resp
	}

	return networkMap
}

func CreatePartitions(t testing.TB, testStore *testStore, partitions []*adminv2.PartitionServiceCreateRequest) map[string]*apiv2.Partition {
	partitionMap := map[string]*apiv2.Partition{}
	for _, partition := range partitions {
		p, err := testStore.Partition().Create(t.Context(), partition)
		require.NoError(t, err)
		partitionMap[p.Id] = p
	}
	return partitionMap
}

func CreateProjects(t testing.TB, testStore *testStore, projects []*apiv2.ProjectServiceCreateRequest) map[string]string {
	projectMap := map[string]string{}
	for _, p := range projects {
		resp, err := testStore.UnscopedProject().AdditionalMethods().CreateWithID(t.Context(), p, p.GetName())
		require.NoError(t, err)
		projectMap[p.Login] = resp.Meta.Id
	}
	return projectMap
}

func CreateProjectMemberships(t testing.TB, testStore *testStore, project string, memberships []*apiv2.ProjectMemberServiceCreateRequest) {
	for _, membership := range memberships {
		_, err := testStore.ProjectMember(project).Create(t.Context(), membership)
		require.NoError(t, err)
	}
}

func CreateProjectInvites(t testing.TB, testStore *testStore, invites []*apiv2.ProjectInvite) {
	for _, invite := range invites {
		err := testStore.projectInviteStore.SetInvite(t.Context(), invite)
		require.NoError(t, err)
	}
}

func CreateTenants(t testing.TB, testStore *testStore, tenants []*apiv2.TenantServiceCreateRequest) []string {
	var tenantList []string
	for _, tenant := range tenants {
		tok, err := testStore.UnscopedToken().AdditionalMethods().CreateApiTokenWithoutPermissionCheck(t.Context(), tenant.GetName(), &apiv2.TokenServiceCreateRequest{
			Expires:   durationpb.New(time.Minute),
			AdminRole: apiv2.AdminRole_ADMIN_ROLE_EDITOR.Enum(),
		})
		require.NoError(t, err)

		reqCtx := tokencommon.ContextWithToken(t.Context(), tok.Token)

		_, err = testStore.Tenant().AdditionalMethods().CreateWithID(reqCtx, tenant, tenant.Name)
		require.NoError(t, err)
		tenantList = append(tenantList, tenant.Name)
	}
	return tenantList
}

func CreateTenantMemberships(t testing.TB, testStore *testStore, tenant string, memberships []*apiv2.TenantMemberServiceCreateRequest) {
	for _, membership := range memberships {
		_, err := testStore.TenantMember(tenant).Create(t.Context(), membership)
		require.NoError(t, err)
	}
}

func CreateTenantInvites(t testing.TB, testStore *testStore, invites []*apiv2.TenantInvite) {
	for _, invite := range invites {
		err := testStore.tenantInviteStore.SetInvite(t.Context(), invite)
		require.NoError(t, err)
	}
}

func CreateSizes(t testing.TB, testStore *testStore, sizes []*adminv2.SizeServiceCreateRequest) map[string]*apiv2.Size {
	sizeMap := map[string]*apiv2.Size{}
	for _, size := range sizes {
		s, err := testStore.Size().Create(t.Context(), size)
		require.NoError(t, err)
		sizeMap[s.Id] = s
	}
	return sizeMap
}

func CreateSizeImageConstraints(t testing.TB, testStore *testStore, sizeImageConstraints []*adminv2.SizeImageConstraintServiceCreateRequest) map[string]*apiv2.SizeImageConstraint {
	sizeImageConstraintMap := map[string]*apiv2.SizeImageConstraint{}
	for _, sic := range sizeImageConstraints {
		s, err := testStore.SizeImageConstraint().Create(t.Context(), sic)
		require.NoError(t, err)
		sizeImageConstraintMap[s.Size] = s
	}
	return sizeImageConstraintMap
}

func CreateSizeReservations(t testing.TB, testStore *testStore, sizeReservations []*adminv2.SizeReservationServiceCreateRequest) map[string]*apiv2.SizeReservation {
	sizeReservationMap := map[string]*apiv2.SizeReservation{}
	for _, sr := range sizeReservations {
		s, err := testStore.UnscopedSizeReservation().Create(t.Context(), sr)
		require.NoError(t, err)
		sizeReservationMap[s.Name] = s
	}
	return sizeReservationMap
}

func CreateSwitches(t testing.TB, testStore *testStore, switches []*api.SwitchServiceCreateRequest) map[string]*apiv2.Switch {
	switchMap := map[string]*apiv2.Switch{}
	for _, sw := range switches {
		s, err := testStore.Switch().Create(t.Context(), sw)
		require.NoError(t, err)
		switchMap[s.Id] = s
	}
	return switchMap
}

func CreateSwitchStatuses(t testing.TB, testStore *testStore, statuses []*api.SwitchStatus) map[string]*metal.SwitchStatus {
	statusMap := map[string]*metal.SwitchStatus{}
	for _, status := range statuses {
		metalStatus := &metal.SwitchStatus{
			ID: status.ID,
		}

		var (
			timestamp time.Time
			duration  time.Duration
		)

		if sync := status.LastSync; sync != nil {
			if sync.Time != nil {
				timestamp = sync.Time.AsTime()
			}
			if sync.Duration != nil {
				duration = sync.Duration.AsDuration()
			}
			metalStatus.LastSync = &metal.SwitchSync{
				Time:     timestamp,
				Duration: duration,
				Error:    sync.Error,
			}
		}

		if sync := status.LastSyncError; sync != nil {
			if sync.Time != nil {
				timestamp = sync.Time.AsTime()
			}
			if sync.Duration != nil {
				duration = sync.Duration.AsDuration()
			}
			metalStatus.LastSyncError = &metal.SwitchSync{
				Time:     timestamp,
				Duration: duration,
				Error:    sync.Error,
			}
		}

		s, err := testStore.ds.SwitchStatus().Create(t.Context(), metalStatus)
		require.NoError(t, err)
		statusMap[s.ID] = s
	}
	return statusMap
}

func (t *testStore) GetSwitchStatus(id string) (*metal.SwitchStatus, error) {
	status, err := t.ds.SwitchStatus().Get(t.t.Context(), id)
	if err != nil && !errorutil.IsNotFound(err) {
		return nil, err
	}
	if status == nil {
		status = &metal.SwitchStatus{
			ID: id,
		}
	}
	return status, nil
}
