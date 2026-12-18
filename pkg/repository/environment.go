package repository

import (
	"context"
	"uuid"

	"github.com/metal-stack/api/go/errorutil"
	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type environmentRepository struct {
	s *Store
}

var _ Environment = (*store[*environmentRepository, *metal.Environment, *apiv2.Environment, any, *adminv2.EnvironmentServiceUpdateRequest, any])(nil)

func (r *environmentRepository) matchScope(_ *metal.Environment) bool {
	return true
}

func (r *environmentRepository) get(ctx context.Context, id string) (*metal.Environment, error) {
	var (
		e   *metal.Environment
		err error
	)

	// The environment is a singleton, so an empty id refers to the only environment.
	if id == "" {
		e, err = r.s.ds.Environment().Find(ctx)
	} else {
		e, err = r.s.ds.Environment().Get(ctx, id)
	}
	if err != nil {
		if errorutil.IsNotFound(err) && id == "" {
			// Create the environment with a uuid on the first get.
			env, err := r.s.ds.Environment().Create(ctx, &metal.Environment{
				ID: uuid.New().String(),
			})
			if err != nil {
				return nil, err
			}
			return env, nil
		}
		return nil, err
	}

	return e, nil
}

func (r *environmentRepository) validateCreate(_ context.Context, _ any) error {
	return errorutil.Unimplemented("")
}

func (r *environmentRepository) create(ctx context.Context, c any) (*metal.Environment, error) {
	return nil, errorutil.Unimplemented("")
}

func (r *environmentRepository) validateUpdate(_ context.Context, _ *adminv2.EnvironmentServiceUpdateRequest, _ *metal.Environment) error {
	// nothing here to validate
	return nil
}

func (r *environmentRepository) update(ctx context.Context, e *metal.Environment, rq *adminv2.EnvironmentServiceUpdateRequest) (*metal.Environment, error) {
	if rq.Name != nil {
		e.Name = *rq.Name
	}
	if rq.Description != nil {
		e.Description = *rq.Description
	}
	if rq.ContactDetails != nil {
		e.ContactDetails = *rq.ContactDetails
	}
	if rq.AfterLoginUrl != nil {
		e.AfterLoginURL = *rq.AfterLoginUrl
	}
	err := r.s.ds.Environment().Update(ctx, e)
	if err != nil {
		return nil, errorutil.Convert(err)
	}

	return e, nil
}

func (r *environmentRepository) validateDelete(_ context.Context, _ *metal.Environment) error {
	return errorutil.Unimplemented("")
}

func (r *environmentRepository) delete(ctx context.Context, e *metal.Environment) (*deleteInfo, error) {
	return nil, errorutil.Unimplemented("")
}

func (r *environmentRepository) find(ctx context.Context, _ any) (*metal.Environment, error) {
	e, err := r.s.ds.Environment().Find(ctx)
	if err != nil {
		return nil, errorutil.Convert(err)
	}

	return e, nil
}

func (r *environmentRepository) list(ctx context.Context, _ any) ([]*metal.Environment, error) {
	es, err := r.s.ds.Environment().List(ctx)
	if err != nil {
		return nil, errorutil.Convert(err)
	}

	return es, nil
}

func (r *environmentRepository) convertToProto(_ context.Context, e *metal.Environment) (*apiv2.Environment, error) {
	if e == nil {
		return nil, nil
	}

	return &apiv2.Environment{
		Uuid:           e.ID,
		Name:           e.Name,
		Description:    e.Description,
		ContactDetails: pointer.PointerOrNil(e.ContactDetails),
		AfterLoginUrl:  pointer.PointerOrNil(e.AfterLoginURL),
		Meta: &apiv2.Meta{
			CreatedAt:  timestamppb.New(e.Created),
			UpdatedAt:  timestamppb.New(e.Changed),
			Generation: e.Generation,
		},
	}, nil
}

func (r *environmentRepository) convertToProtoList(ctx context.Context, es []*metal.Environment) ([]*apiv2.Environment, error) {
	return convertEach(ctx, es, r.convertToProto)
}
