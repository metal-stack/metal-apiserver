package bmc

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/api/go/metalstack/infra/v2/infrav2connect"
	"github.com/metal-stack/metal-apiserver/pkg/repository"
)

type Config struct {
	Log  *slog.Logger
	Repo *repository.Store
}

type bmcServiceServer struct {
	log  *slog.Logger
	repo *repository.Store
}

func New(c Config) infrav2connect.BMCServiceHandler {
	return &bmcServiceServer{
		log:  c.Log.WithGroup("bmcService"),
		repo: c.Repo,
	}
}

func (b *bmcServiceServer) UpdateBMCInfo(ctx context.Context, req *infrav2.UpdateBMCInfoRequest) (*infrav2.UpdateBMCInfoResponse, error) {
	return b.repo.UnscopedMachine().AdditionalMethods().UpdateBMCInfo(ctx, req)
}

func (b *bmcServiceServer) WaitForBMCCommand(ctx context.Context, req *infrav2.WaitForBMCCommandRequest, srv *connect.ServerStream[infrav2.WaitForBMCCommandResponse]) error {
	return b.repo.UnscopedMachine().AdditionalMethods().WaitForBMCCommand(ctx, req, srv)
}

func (b *bmcServiceServer) BMCCommandDone(ctx context.Context, req *infrav2.BMCCommandDoneRequest) (*infrav2.BMCCommandDoneResponse, error) {
	return b.repo.UnscopedMachine().AdditionalMethods().BMCCommandDone(ctx, req)
}

// GetMachineBMC returns the bmc details including credentials of a machine.
// It is used by metal-bmc to connect to the serial console of a machine on behalf of metal-console.
func (b *bmcServiceServer) GetMachineBMC(ctx context.Context, req *infrav2.GetMachineBMCRequest) (*infrav2.GetMachineBMCResponse, error) {
	resp, err := b.repo.UnscopedMachine().AdditionalMethods().GetBMC(ctx, &adminv2.MachineServiceGetBMCRequest{Uuid: req.Uuid})
	if err != nil {
		return nil, err
	}

	return &infrav2.GetMachineBMCResponse{
		BmcDetails: resp.BmcDetails,
	}, nil
}
