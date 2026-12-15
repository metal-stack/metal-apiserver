package environment

import (
	"context"
	"log/slog"

	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	"github.com/metal-stack/api/go/metalstack/admin/v2/adminv2connect"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/repository"
)

type Config struct {
	Log              *slog.Logger
	Repo             *repository.Store
	MetalConsolePort uint32
	AfterLoginURL    string
}
type environmentServiceServer struct {
	log              *slog.Logger
	repo             *repository.Store
	metalConsolePort uint32
	afterLoginURL    string
}

func New(c Config) adminv2connect.EnvironmentServiceHandler {
	return &environmentServiceServer{
		log:              c.Log.WithGroup("adminEnvironmentService"),
		repo:             c.Repo,
		metalConsolePort: c.MetalConsolePort,
		afterLoginURL:    c.AfterLoginURL,
	}
}

func (e *environmentServiceServer) Get(ctx context.Context, _ *adminv2.EnvironmentServiceGetRequest) (*adminv2.EnvironmentServiceGetResponse, error) {
	env, err := e.repo.Environment().Get(ctx, "")
	if err != nil {
		return nil, err
	}

	return &adminv2.EnvironmentServiceGetResponse{
		Environment: &apiv2.Environment{
			Uuid:             env.Uuid,
			Name:             env.Name,
			Description:      env.Description,
			ContactDetails:   env.ContactDetails,
			AfterLoginUrl:    &e.afterLoginURL,
			MetalConsolePort: &e.metalConsolePort,
		},
	}, nil
}

func (e *environmentServiceServer) Update(ctx context.Context, rq *adminv2.EnvironmentServiceUpdateRequest) (*adminv2.EnvironmentServiceUpdateResponse, error) {
	env, err := e.Get(ctx, &adminv2.EnvironmentServiceGetRequest{})
	if err != nil {
		return nil, err
	}
	resp, err := e.repo.Environment().Update(ctx, env.Environment.Uuid, rq)
	if err != nil {
		return nil, err
	}
	return &adminv2.EnvironmentServiceUpdateResponse{
		Environment: resp,
	}, nil
}
