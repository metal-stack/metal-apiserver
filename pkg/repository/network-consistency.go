package repository

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	adminv2 "github.com/metal-stack/api/go/metalstack/admin/v2"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	ipamv1 "github.com/metal-stack/go-ipam/api/v1"
	"github.com/metal-stack/metal-lib/pkg/pointer"
)

// ipamRootNamespace is the namespace go-ipam uses when no namespace is provided.
// Networks and IPs without a namespace are stored in this namespace in ipam.
const ipamRootNamespace = "root"

type (
	metalPrefix struct {
		uuid      string
		cidr      string
		namespace *string
	}

	ipamPrefix struct {
		cidr      string
		namespace *string
	}

	ipamIP struct {
		ip        string
		cidr      string
		namespace *string
	}
)

// NetworksConsistent compares the networks and ips stored in the metal database with
// the prefixes and ips stored in ipam. It returns all entities which only exist in one
// of both systems.
func (r *networkRepository) NetworksConsistent(ctx context.Context) (*adminv2.NetworkServiceIssuesResponse, error) {
	r.s.log.Info("running network consistency check")
	var (
		response = &adminv2.NetworkServiceIssuesResponse{}
	)

	metalPrefixes, ipamPrefixes, err := r.processNetworks(ctx, response)
	if err != nil {
		return nil, err
	}

	metalIPs, err := r.s.UnscopedIP().List(ctx, &apiv2.IPQuery{})
	if err != nil {
		return nil, err
	}

	ipamIPs, err := r.listIPAMIPs(ctx, ipamPrefixes)
	if err != nil {
		return nil, err
	}

	metalIPsByKey := make(map[string]*apiv2.IP, len(metalIPs))
	for _, ip := range metalIPs {
		key := pointer.SafeDeref(ip.Namespace) + ip.Ip
		metalIPsByKey[key] = ip
	}

	for _, ip := range metalIPs {
		key := pointer.SafeDeref(ip.Namespace) + ip.Ip
		if _, exists := ipamIPs[key]; exists {
			continue
		}
		response.IpsMissingInIpam = append(response.IpsMissingInIpam, ip)
	}

	for key, ip := range ipamIPs {
		if _, exists := metalIPsByKey[key]; exists {
			continue
		}

		networkID := ""
		networkKey := pointer.SafeDeref(ip.namespace) + ip.cidr
		if nw, exists := metalPrefixes[networkKey]; exists {
			networkID = nw.uuid
		}

		response.IpsMissingInMetal = append(response.IpsMissingInMetal, &apiv2.IP{
			Ip:        ip.ip,
			Network:   networkID,
			Namespace: ip.namespace,
			Meta:      &apiv2.Meta{},
		})
	}

	sortNetworksConsistentResponse(response)

	return response, nil
}

func (r *networkRepository) processNetworks(ctx context.Context, response *adminv2.NetworkServiceIssuesResponse) (map[string]metalPrefix, map[string]ipamPrefix, error) {
	metalPrefixes, err := r.listMetalPrefixes(ctx)
	if err != nil {
		return nil, nil, err
	}

	ipamPrefixes, err := r.listIPAMPrefixes(ctx)
	if err != nil {
		return nil, nil, err
	}

	for key, prefix := range metalPrefixes {
		r.s.log.Info("metalprefix", "key", key, "value", prefix)
		if _, exists := ipamPrefixes[key]; exists {
			continue
		}

		response.NetworksMissingInIpam = append(response.NetworksMissingInIpam, &apiv2.Network{
			Id:        prefix.uuid,
			Namespace: prefix.namespace,
			Prefixes:  []string{prefix.cidr},
		})
	}

	for key, prefix := range ipamPrefixes {
		r.s.log.Info("ipamprefix", "key", key, "value", prefix)
		if _, exists := metalPrefixes[key]; exists {
			continue
		}

		response.NetworksMissingInMetal = append(response.NetworksMissingInMetal, &apiv2.Network{
			Id:        prefix.cidr,
			Prefixes:  []string{prefix.cidr},
			Namespace: prefix.namespace,
			Meta:      &apiv2.Meta{},
		})
	}
	return metalPrefixes, ipamPrefixes, nil
}

func (r *networkRepository) listMetalPrefixes(ctx context.Context) (map[string]metalPrefix, error) {
	result := make(map[string]metalPrefix)

	networks, err := r.s.UnscopedNetwork().List(ctx, &apiv2.NetworkQuery{})
	if err != nil {
		return nil, err
	}
	for _, nw := range networks {
		for _, cidr := range nw.Prefixes {
			ns := pointer.SafeDeref(nw.Namespace)
			key := ns + cidr
			value := metalPrefix{uuid: nw.Id, cidr: cidr, namespace: &ns}
			result[key] = value
			r.s.log.Info("list metal prefixes", "key", key, "value", value)
		}
	}
	return result, nil
}

func (r *networkRepository) listIPAMPrefixes(ctx context.Context) (map[string]ipamPrefix, error) {
	result := make(map[string]ipamPrefix)

	// Always list the root namespace. In ipam the root namespace is called differently
	// than the empty namespace used in the metal database, so normalize it to the
	// empty namespace which means "not namespaced" from the metal database perspective.
	prefixes, err := r.s.ipam.ListPrefixes(ctx, &ipamv1.ListPrefixesRequest{})
	if err != nil {
		return nil, err
	}
	for _, prefix := range prefixes.Prefixes {
		key := prefix.Cidr
		result[key] = ipamPrefix{cidr: prefix.Cidr}
	}

	namespaces, err := r.s.ipam.ListNamespaces(ctx, &ipamv1.ListNamespacesRequest{})
	if err != nil {
		return nil, err
	}
	for _, namespace := range namespaces.Namespace {
		if namespace == ipamRootNamespace {
			// root namespace is already listed above.
			continue
		}

		prefixes, err := r.s.ipam.ListPrefixes(ctx, &ipamv1.ListPrefixesRequest{
			Namespace: &namespace,
		})
		if err != nil {
			return nil, err
		}
		for _, prefix := range prefixes.Prefixes {
			key := namespace + prefix.Cidr
			result[key] = ipamPrefix{
				cidr:      prefix.Cidr,
				namespace: &namespace,
			}
		}
	}

	return result, nil
}

func (r *networkRepository) listIPAMIPs(ctx context.Context, prefixes map[string]ipamPrefix) (map[string]ipamIP, error) {
	result := make(map[string]ipamIP)

	for _, prefix := range prefixes {
		ips, err := r.s.ipam.ListIPs(ctx, &ipamv1.ListIPsRequest{
			PrefixCidr: prefix.cidr,
			Namespace:  prefix.namespace,
		})
		if err != nil {
			return nil, err
		}
		ns := pointer.SafeDeref(prefix.namespace)

		for _, ip := range ips.Ip {
			key := ns + ip
			result[key] = ipamIP{
				ip:        ip,
				cidr:      prefix.cidr,
				namespace: prefix.namespace,
			}
		}
	}

	return result, nil
}

func sortNetworksConsistentResponse(response *adminv2.NetworkServiceIssuesResponse) {
	slices.SortFunc(response.NetworksMissingInIpam, func(a, b *apiv2.Network) int {
		return strings.Compare(a.Id, b.Id)
	})
	slices.SortFunc(response.NetworksMissingInMetal, func(a, b *apiv2.Network) int {
		if c := strings.Compare(pointer.SafeDeref(a.Namespace), pointer.SafeDeref(b.Namespace)); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	slices.SortFunc(response.IpsMissingInIpam, func(a, b *apiv2.IP) int {
		if c := strings.Compare(pointer.SafeDeref(a.Namespace), pointer.SafeDeref(b.Namespace)); c != 0 {
			return c
		}
		if c := strings.Compare(a.Network, b.Network); c != 0 {
			return c
		}
		aIP, _ := netip.ParseAddr(a.Ip)
		bIP, _ := netip.ParseAddr(b.Ip)
		return aIP.Compare(bIP)
	})
	slices.SortFunc(response.IpsMissingInMetal, func(a, b *apiv2.IP) int {
		if c := strings.Compare(pointer.SafeDeref(a.Namespace), pointer.SafeDeref(b.Namespace)); c != 0 {
			return c
		}
		if c := strings.Compare(a.Network, b.Network); c != 0 {
			return c
		}
		aIP, _ := netip.ParseAddr(a.Ip)
		bIP, _ := netip.ParseAddr(b.Ip)
		return aIP.Compare(bIP)
	})
}
