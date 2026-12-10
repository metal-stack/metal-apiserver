package repository

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"uuid"

	"github.com/hibiken/asynq"
	"github.com/metal-stack/api/go/errorutil"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/api/go/tag"
	ipamapiv1 "github.com/metal-stack/go-ipam/api/v1"
	"github.com/metal-stack/metal-apiserver/pkg/async/task"
	"github.com/metal-stack/metal-apiserver/pkg/db/generic"
	"github.com/metal-stack/metal-apiserver/pkg/db/metal"
	"github.com/metal-stack/metal-apiserver/pkg/db/queries"
	"github.com/metal-stack/metal-apiserver/pkg/tags"
	"github.com/metal-stack/metal-lib/pkg/pointer"
	"github.com/samber/lo"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type (
	ipRepository struct {
		s     *Store
		scope *ProjectScope
	}
)

func (r *ipRepository) get(ctx context.Context, id string) (*metal.IP, error) {
	ip, err := r.s.ds.IP().Get(ctx, id)
	if err != nil {
		return nil, err
	}

	return ip, nil
}

func (r *ipRepository) matchScope(ip *metal.IP) bool {
	if r.scope == nil {
		return true
	}

	return r.scope.projectID == pointer.SafeDeref(ip).ProjectID
}

func (r *ipRepository) create(ctx context.Context, req *apiv2.IPServiceCreateRequest) (*metal.IP, error) {
	var (
		allocationUUID = uuid.NewV7().String()
		addressFamily  *metal.AddressFamily
		iptags         []string
	)

	if req.Labels != nil {
		iptags = tags.ToTags(req.Labels.Labels)
	}

	if req.Machine != nil {
		iptags = append(iptags, fmt.Sprintf("%s=%s", tag.MachineID, *req.Machine))
	}

	// Ensure no duplicates
	iptags = lo.Uniq(iptags)

	nw, err := r.s.ds.Network().Get(ctx, req.Network)
	if err != nil {
		return nil, err
	}

	ipType, err := metal.ToIPType(req.Type)
	if err != nil {
		return nil, err
	}

	if req.AddressFamily != nil {
		af, err := metal.ToAddressFamily(*req.AddressFamily)
		if err != nil {
			return nil, err
		}

		addressFamily = &af
	} else {
		if !slices.Contains(nw.Prefixes.AddressFamilies(), metal.AddressFamilyIPv4) {
			addressFamily = new(metal.AddressFamilyIPv6)
		} else {
			addressFamily = new(metal.AddressFamilyIPv4)
		}
	}

	info, err := r.s.task.NewTask(&task.IPCreatePayload{
		AllocationUUID:  allocationUUID,
		SpecificIP:      req.Ip,
		Namespace:       nw.Namespace,
		AddressFamily:   *addressFamily,
		Name:            pointer.SafeDeref(req.Name),
		Description:     pointer.SafeDeref(req.Description),
		NetworkID:       nw.ID,
		NetworkPrefixes: nw.Prefixes,
		ProjectID:       req.Project,
		IpType:          ipType,
		Tags:            iptags,
	}, asynq.Deadline(time.Now().Add(10*time.Second)), asynq.MaxRetry(5))
	if err != nil {
		return nil, err
	}

	r.s.log.Info("ip create enqueued, polling for completion", "info", info)

	_, err = r.s.Task().WatchForTaskSuccess(ctx, &task.WatchConfig{Timeout: new(15 * time.Second)}, info.Queue, info.ID)
	if err == nil {
		r.s.log.Info("ip creation succeeded", "allocation-uuid", allocationUUID)
		return r.find(ctx, &apiv2.IPQuery{Uuid: new(allocationUUID)})
	}

	if errors.Is(err, task.ErrTaskIsStillRunning) {
		return nil, errorutil.Internal("error waiting for task %q of type %q to complete: %w", info.ID, info.Type, err)
	}

	return nil, err
}

func (r *ipRepository) update(ctx context.Context, e *metal.IP, req *apiv2.IPServiceUpdateRequest) (*metal.IP, error) {
	rq := req

	if rq.Description != nil {
		e.Description = *rq.Description
	}
	if rq.Name != nil {
		e.Name = *rq.Name
	}
	if rq.Type != nil {
		var t metal.IPType
		switch rq.Type.String() {
		case apiv2.IPType_IP_TYPE_EPHEMERAL.String():
			t = metal.Ephemeral
		case apiv2.IPType_IP_TYPE_STATIC.String():
			t = metal.Static
		case apiv2.IPType_IP_TYPE_UNSPECIFIED.String():
			return nil, errorutil.InvalidArgument("ip type cannot be unspecified: %s", rq.Type)
		}
		e.Type = t
	}
	if rq.Labels != nil {
		e.Tags = updateLabelsOnSlice(rq.Labels, e.Tags)
	}

	err := r.s.ds.IP().Update(ctx, e)
	if err != nil {
		return nil, err
	}

	return e, nil
}

func (r *ipRepository) delete(ctx context.Context, e *metal.IP) (*deleteInfo, error) {
	info, err := r.s.task.NewTask(&task.IPDeletePayload{
		AllocationUUID: e.AllocationUUID,
		IP:             e.IPAddress,
		Project:        e.ProjectID,
	})
	if err != nil {
		return nil, err
	}

	r.s.log.Info("ip delete enqueued", "info", info)

	if _, err = r.s.Task().WatchForTaskSuccess(ctx, &task.WatchConfig{
		Timeout: new(3 * time.Second),
	}, info.Queue, info.ID); err != nil {
		return nil, err
	}

	return &deleteInfo{
		taskID: &info.ID,
	}, nil
}

func (r *ipRepository) find(ctx context.Context, rq *apiv2.IPQuery) (*metal.IP, error) {
	ip, err := r.s.ds.IP().Find(ctx, r.scopedIPFilters(queries.IpFilter(rq))...)
	if err != nil {
		return nil, err
	}

	return ip, nil
}

func (r *ipRepository) list(ctx context.Context, rq *apiv2.IPQuery) ([]*metal.IP, error) {
	ip, err := r.s.ds.IP().List(ctx, r.scopedIPFilters(queries.IpFilter(rq))...)
	if err != nil {
		return nil, err
	}

	return ip, nil
}

func (r *ipRepository) convertToProto(ctx context.Context, metalIP *metal.IP) (*apiv2.IP, error) {
	t := apiv2.IPType_IP_TYPE_UNSPECIFIED

	switch metalIP.Type {
	case metal.Ephemeral:
		t = apiv2.IPType_IP_TYPE_EPHEMERAL
	case metal.Static:
		t = apiv2.IPType_IP_TYPE_STATIC
	}

	var labels *apiv2.Labels

	if len(metalIP.Tags) > 0 {
		labels = &apiv2.Labels{
			Labels: tags.ToLabels(metalIP.Tags),
		}
	}

	ipaddress, err := metalIP.GetIPAddress()
	if err != nil {
		return nil, err
	}

	return &apiv2.IP{
		Ip:          ipaddress,
		Uuid:        metalIP.AllocationUUID,
		Name:        metalIP.Name,
		Description: metalIP.Description,
		Network:     metalIP.NetworkID,
		Project:     metalIP.ProjectID,
		Namespace:   metalIP.Namespace,
		Type:        t,
		Meta: &apiv2.Meta{
			Labels:     labels,
			CreatedAt:  timestamppb.New(metalIP.Created),
			UpdatedAt:  timestamppb.New(metalIP.Changed),
			Generation: metalIP.Generation,
		},
	}, nil
}

func (r *ipRepository) convertToProtoList(ctx context.Context, es []*metal.IP) ([]*apiv2.IP, error) {
	return convertEach(ctx, es, r.convertToProto)
}

func (r *Store) IpCreateHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.IPCreatePayload](t.Payload())
	if err != nil {
		return err
	}

	existing, err := r.ds.IP().Find(ctx, queries.IpFilter(&apiv2.IPQuery{Uuid: &payload.AllocationUUID}))
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}
	if existing != nil {
		r.log.Info("ip already created", "ip", existing.IPAddress, "allocation-uuid", payload.AllocationUUID)
		return nil
	}

	var (
		ipAddress    string
		ipParentCidr string
	)

	if payload.SpecificIP == nil {
		// FIXME: random allocation is not idempotent. If a previous attempt acquired an IP in the ipam
		// but failed before storing it in the database, a retry acquires another IP and the first one
		// remains dangling in the ipam.
		ipAddress, ipParentCidr, err = r.allocateRandomIP(ctx, payload.Namespace, payload.NetworkPrefixes, payload.AddressFamily)
		if err != nil {
			return err
		}
	} else {
		ipAddress, ipParentCidr, err = r.allocateSpecificIP(ctx, *payload.SpecificIP, payload.Namespace, payload.NetworkPrefixes)
		if err != nil {
			return err
		}
	}

	ip := &metal.IP{
		AllocationUUID:   payload.AllocationUUID,
		IPAddress:        metal.CreateNamespacedIPAddress(payload.Namespace, ipAddress),
		Namespace:        payload.Namespace,
		ParentPrefixCidr: ipParentCidr,
		Name:             payload.Name,
		Description:      payload.Description,
		NetworkID:        payload.NetworkID,
		ProjectID:        payload.ProjectID,
		Type:             payload.IpType,
		Tags:             payload.Tags,
	}

	resp, err := r.ds.IP().Create(ctx, ip)
	if err != nil {
		return err
	}

	r.log.Info("created ip", "ip", resp.IPAddress, "network", resp.NetworkID, "type", resp.Type, "namespace", pointer.SafeDeref(resp.Namespace))

	return nil
}

func (r *Store) allocateSpecificIP(ctx context.Context, specificIP string, namespace *string, prefixes metal.Prefixes) (ipAddress, parentPrefixCidr string, err error) {
	parsedIP, err := netip.ParseAddr(specificIP)
	if err != nil {
		return "", "", errorutil.InvalidArgument("unable to parse specific ip: %w", err)
	}

	af := metal.AddressFamilyIPv4
	if parsedIP.Is6() {
		af = metal.AddressFamilyIPv6
	}

	familyPrefixes := prefixes.OfFamily(af)

	for _, prefix := range familyPrefixes {
		pfx, err := netip.ParsePrefix(prefix.String())
		if err != nil {
			return "", "", errorutil.Internal("unable to parse prefix: %w", err)
		}

		if !pfx.Contains(parsedIP) {
			continue
		}

		resp, err := r.ipam.AcquireIP(ctx, &ipamapiv1.AcquireIPRequest{PrefixCidr: prefix.String(), Ip: &specificIP, Namespace: namespace})
		if err != nil {
			if errorutil.IsConflict(err) {
				return parsedIP.String(), prefix.String(), nil
			}
			return "", "", err
		}

		return resp.Ip.Ip, prefix.String(), nil
	}

	return "", "", errorutil.InvalidArgument("specific ip %s not contained in any of the defined prefixes", specificIP)
}

func (r *Store) allocateRandomIP(ctx context.Context, namespace *string, prefixes metal.Prefixes, af metal.AddressFamily) (ipAddress, parentPrefixCidr string, err error) {
	familyPrefixes := prefixes.OfFamily(af)

	for _, prefix := range familyPrefixes {
		resp, err := r.ipam.AcquireIP(ctx, &ipamapiv1.AcquireIPRequest{PrefixCidr: prefix.String(), Namespace: namespace})
		if err != nil {
			if errorutil.IsNotFound(err) {
				continue
			}
			return "", "", err
		}

		return resp.Ip.Ip, prefix.String(), nil
	}

	return "", "", errorutil.InvalidArgument("cannot allocate random free ip in ipam, no ips left any network prefix: %v", familyPrefixes.String())
}

func (r *Store) IpDeleteHandleFn(ctx context.Context, t *asynq.Task) error {
	payload, err := task.DecodePayload[*task.IPDeletePayload](t.Payload())
	if err != nil {
		return err
	}

	ip, err := r.ds.IP().Find(ctx, queries.IpFilter(&apiv2.IPQuery{Uuid: &payload.AllocationUUID}))
	if err != nil && !errorutil.IsNotFound(err) {
		return err
	}
	if ip == nil {
		return nil
	}

	nw, err := r.ds.Network().Get(ctx, ip.NetworkID)
	if err != nil {
		return fmt.Errorf("unable to retrieve parent network: %w", err)
	}

	_, err = r.ipam.ReleaseIP(ctx, &ipamapiv1.ReleaseIPRequest{PrefixCidr: ip.ParentPrefixCidr, Ip: ip.IPAddress, Namespace: nw.Namespace})
	if err != nil && !errorutil.IsNotFound(err) {
		r.log.Error("ipam release", "error", err)
		return err
	}

	err = r.ds.IP().Delete(ctx, ip)
	if err != nil && !errorutil.IsNotFound(err) {
		r.log.Error("ds delete", "error", err)
		return err
	}

	r.log.Info("deleted ip", "ip", ip.IPAddress, "network", ip.NetworkID, "type", ip.Type, "namespace", pointer.SafeDeref(ip.Namespace))

	return nil
}

func (r *ipRepository) scopedIPFilters(filter generic.EntityQuery) []generic.EntityQuery {
	var qs []generic.EntityQuery
	if r.scope != nil {
		qs = append(qs, queries.IpProjectScoped(r.scope.projectID))
	}
	if filter != nil {
		qs = append(qs, filter)
	}
	return qs
}
