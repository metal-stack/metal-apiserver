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
}
type environmentServiceServer struct {
	log              *slog.Logger
	repo             *repository.Store
	metalConsolePort uint32
}

func New(c Config) apiv2connect.EnvironmentServiceHandler {
	return &environmentServiceServer{
		log:              c.Log.WithGroup("environmentService"),
		repo:             c.Repo,
		metalConsolePort: c.MetalConsolePort,
	}
}

func (e *environmentServiceServer) Info(ctx context.Context, _ *apiv2.EnvironmentServiceInfoRequest) (*apiv2.EnvironmentServiceInfoResponse, error) {
	env, err := e.repo.Environment().Get(ctx, "")
	if err != nil {
		return nil, err
	}

	env.MetalConsolePort = &e.metalConsolePort
	// normal users do not need to see everything
	env.ContactDetails = nil
	env.Uuid = ""
	env.Meta = nil

	return &apiv2.EnvironmentServiceInfoResponse{
		Environment: env,
	}, nil
}
