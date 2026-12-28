package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
)

const (
	// ociPrefix marks an image url as reference to an OCI artifact in a registry,
	// see https://github.com/metal-stack/metal-hammer/pull/215
	ociPrefix = "oci://"
	// osImageLayerMediaType is the media type of the layer which contains the lz4 compressed os image tarball,
	// this layer is required by metal-hammer to install the image.
	osImageLayerMediaType = "application/vnd.metal-stack.os-image.tar.lz4"

	dockerManifestListMediaType = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifestMediaType     = "application/vnd.docker.distribution.manifest.v2+json"
)

func isOCI(url string) bool {
	return strings.HasPrefix(url, ociPrefix)
}

// checkIfImageUrlExists checks if the given image url is accessible,
// either as http(s) url or as OCI artifact reference.
func checkIfImageUrlExists(ctx context.Context, entity, id, url string) error {
	if isOCI(url) {
		return checkIfOCIArtifactExists(ctx, entity, id, url)
	}
	return checkIfUrlExists(ctx, entity, id, url)
}

// checkIfOCIArtifactExists checks that the given OCI artifact reference can be installed by metal-hammer:
// the reference must resolve to a manifest, or an image index of linux manifests, where each manifest
// contains exactly one os image layer which is present in the registry.
func checkIfOCIArtifactExists(ctx context.Context, entity, id, url string) error {
	repo, err := remote.NewRepository(strings.TrimPrefix(url, ociPrefix))
	if err != nil {
		return fmt.Errorf("%s:%s has an invalid oci reference:%s error:%w", entity, id, url, err)
	}
	if repo.Reference.Reference == "" {
		return fmt.Errorf("%s:%s has an invalid oci reference:%s error:tag or digest is required", entity, id, url)
	}
	// same behavior as in metal-hammer
	repo.PlainHTTP = isLoopback(repo.Reference.Registry)

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	desc, err := repo.Resolve(ctx, repo.Reference.Reference)
	if err != nil {
		return fmt.Errorf("%s:%s is not accessible under:%s error:%w", entity, id, url, err)
	}

	if err := checkOSImageLayers(ctx, repo, desc); err != nil {
		return fmt.Errorf("%s:%s is not a valid os image under:%s error:%w", entity, id, url, err)
	}

	return nil
}

func checkOSImageLayers(ctx context.Context, repo *remote.Repository, desc ocispec.Descriptor) error {
	switch desc.MediaType {
	case ocispec.MediaTypeImageManifest, dockerManifestMediaType:
		return checkOSImageLayer(ctx, repo, desc)
	case ocispec.MediaTypeImageIndex, dockerManifestListMediaType:
		var index ocispec.Index
		if err := fetchJSON(ctx, repo, desc, &index); err != nil {
			return fmt.Errorf("unable to fetch image index %w", err)
		}
		// metal-hammer selects the manifest for linux and its own architecture
		found := false
		for _, m := range index.Manifests {
			if m.Platform == nil || m.Platform.OS != "linux" {
				continue
			}
			found = true
			if err := checkOSImageLayer(ctx, repo, m); err != nil {
				return fmt.Errorf("platform linux/%s: %w", m.Platform.Architecture, err)
			}
		}
		if !found {
			return fmt.Errorf("image index contains no manifest for platform linux")
		}
		return nil
	default:
		return fmt.Errorf("unsupported manifest media type %q", desc.MediaType)
	}
}

func checkOSImageLayer(ctx context.Context, repo *remote.Repository, desc ocispec.Descriptor) error {
	switch desc.MediaType {
	case ocispec.MediaTypeImageManifest, dockerManifestMediaType:
	default:
		return fmt.Errorf("unsupported manifest media type %q", desc.MediaType)
	}

	var manifest ocispec.Manifest
	if err := fetchJSON(ctx, repo, desc, &manifest); err != nil {
		return fmt.Errorf("unable to fetch manifest %w", err)
	}

	var layers []ocispec.Descriptor
	for _, l := range manifest.Layers {
		if l.MediaType == osImageLayerMediaType {
			layers = append(layers, l)
		}
	}
	if len(layers) != 1 {
		return fmt.Errorf("expected exactly one layer with media type %s, found %d", osImageLayerMediaType, len(layers))
	}

	if _, err := repo.Blobs().Resolve(ctx, layers[0].Digest.String()); err != nil {
		return fmt.Errorf("os image layer %s is not accessible %w", layers[0].Digest, err)
	}

	return nil
}

func fetchJSON(ctx context.Context, repo *remote.Repository, desc ocispec.Descriptor, v any) error {
	raw, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// isLoopback returns true if registry, which may contain a port, is localhost or a loopback address.
func isLoopback(registry string) bool {
	host := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
