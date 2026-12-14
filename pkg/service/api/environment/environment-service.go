package environment

import (
	"context"
	"log/slog"

	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/metalstack/api/v2/apiv2connect"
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

func New(c Config) apiv2connect.EnvironmentServiceHandler {
	return &environmentServiceServer{
		log:              c.Log.WithGroup("environmentService"),
		repo:             c.Repo,
		metalConsolePort: c.MetalConsolePort,
		afterLoginURL:    c.AfterLoginURL,
	}
}

func (e *environmentServiceServer) Info(ctx context.Context, _ *apiv2.EnvironmentServiceInfoRequest) (*apiv2.EnvironmentServiceInfoResponse, error) {
	env, err := e.repo.Environment().Get(ctx, "")
	if err != nil {
		return nil, err
	}

	return &apiv2.EnvironmentServiceInfoResponse{
		Environment: &apiv2.Environment{
			Name:             env.Name,
			Description:      env.Description,
			AfterLoginUrl:    &e.afterLoginURL,
			MetalConsolePort: &e.metalConsolePort,
		},
	}, nil
}
