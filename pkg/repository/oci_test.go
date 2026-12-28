package repository

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

// fakeRegistry is a minimal read-only OCI distribution registry for a single repository.
type fakeRegistry struct {
	t         *testing.T
	repo      string
	blobs     map[digest.Digest][]byte
	manifests map[string]ocispec.Descriptor // tag or digest -> descriptor, content is stored in blobs
}

func newFakeRegistry(t *testing.T, repo string) (*fakeRegistry, string) {
	r := &fakeRegistry{
		t:         t,
		repo:      repo,
		blobs:     map[digest.Digest][]byte{},
		manifests: map[string]ocispec.Descriptor{},
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return r, strings.TrimPrefix(srv.URL, "http://")
}

func (r *fakeRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	prefix := "/v2/" + r.repo + "/"
	if !strings.HasPrefix(req.URL.Path, prefix) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	kind, ref, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, prefix), "/")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	var (
		desc ocispec.Descriptor
		data []byte
	)
	switch kind {
	case "manifests":
		desc, ok = r.manifests[ref]
	case "blobs":
		data, ok = r.blobs[digest.Digest(ref)]
		desc = ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.Digest(ref), Size: int64(len(data))}
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if kind == "manifests" {
		data = r.blobs[desc.Digest]
	}

	w.Header().Set("Content-Type", desc.MediaType)
	w.Header().Set("Docker-Content-Digest", desc.Digest.String())
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if req.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

// push stores data as blob, if store is false only the descriptor is returned, simulating a missing blob.
func (r *fakeRegistry) push(mediaType string, data []byte, store bool) ocispec.Descriptor {
	desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
	if store {
		r.blobs[desc.Digest] = data
	}
	return desc
}

func (r *fakeRegistry) pushJSON(mediaType string, v any) ocispec.Descriptor {
	data, err := json.Marshal(v)
	require.NoError(r.t, err)
	desc := r.push(mediaType, data, true)
	r.manifests[desc.Digest.String()] = desc
	return desc
}

func (r *fakeRegistry) pushManifest(layers ...ocispec.Descriptor) ocispec.Descriptor {
	config := r.push(ocispec.MediaTypeEmptyJSON, ocispec.DescriptorEmptyJSON.Data, true)
	return r.pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: "application/vnd.metal-stack.os-image",
		Config:       config,
		Layers:       layers,
	})
}

func (r *fakeRegistry) pushIndex(manifests ...ocispec.Descriptor) ocispec.Descriptor {
	return r.pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
}

func (r *fakeRegistry) tag(desc ocispec.Descriptor, tag string) {
	r.manifests[tag] = desc
}

func withPlatform(desc ocispec.Descriptor, os, arch string) ocispec.Descriptor {
	desc.Platform = &ocispec.Platform{OS: os, Architecture: arch}
	return desc
}

func Test_checkIfImageUrlExists_OCI(t *testing.T) {
	reg, host := newFakeRegistry(t, "os/debian")

	osLayer := func(content string) ocispec.Descriptor {
		return reg.push(osImageLayerMediaType, []byte(content), true)
	}
	otherLayer := reg.push("application/vnd.oci.image.layer.v1.tar+gzip", []byte("not an os image"), true)
	missingLayer := reg.push(osImageLayerMediaType, []byte("never pushed"), false)

	valid := reg.pushManifest(osLayer("amd64 os image"))
	reg.tag(valid, "valid")
	reg.tag(reg.pushManifest(otherLayer), "no-os-layer")
	reg.tag(reg.pushManifest(osLayer("one"), osLayer("two")), "two-os-layers")
	reg.tag(reg.pushManifest(otherLayer, missingLayer), "missing-os-layer-blob")

	arm := reg.pushManifest(osLayer("arm64 os image"))
	reg.tag(reg.pushIndex(withPlatform(valid, "linux", "amd64"), withPlatform(arm, "linux", "arm64")), "multiarch")
	reg.tag(reg.pushIndex(withPlatform(valid, "linux", "amd64"), withPlatform(reg.pushManifest(otherLayer), "linux", "arm64")), "multiarch-broken")
	reg.tag(reg.pushIndex(withPlatform(valid, "windows", "amd64")), "multiarch-no-linux")

	reg.tag(reg.pushJSON("application/vnd.unknown+json", map[string]string{}), "unknown-media-type")

	const id = "debian-13.0.20250101"
	url := func(ref string) string { return "oci://" + host + "/os/debian" + ref }

	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{
			name: "manifest by tag",
			url:  url(":valid"),
		},
		{
			name: "manifest by digest",
			url:  url("@" + valid.Digest.String()),
		},
		{
			name: "image index with os image layer for every linux platform",
			url:  url(":multiarch"),
		},
		{
			name:    "missing tag",
			url:     url(":14"),
			wantErr: "image:" + id + " is not accessible under:" + url(":14"),
		},
		{
			name:    "no tag or digest",
			url:     url(""),
			wantErr: "tag or digest is required",
		},
		{
			name:    "invalid reference",
			url:     "oci://" + host + "/OS/Debian:13",
			wantErr: "invalid oci reference",
		},
		{
			name:    "manifest without os image layer",
			url:     url(":no-os-layer"),
			wantErr: "image:" + id + " is not a valid os image under:" + url(":no-os-layer") + " error:expected exactly one layer with media type application/vnd.metal-stack.os-image.tar.lz4, found 0",
		},
		{
			name:    "manifest with two os image layers",
			url:     url(":two-os-layers"),
			wantErr: "expected exactly one layer with media type application/vnd.metal-stack.os-image.tar.lz4, found 2",
		},
		{
			name:    "os image layer blob missing in registry",
			url:     url(":missing-os-layer-blob"),
			wantErr: "os image layer " + missingLayer.Digest.String() + " is not accessible",
		},
		{
			name:    "image index with a platform without os image layer",
			url:     url(":multiarch-broken"),
			wantErr: "platform linux/arm64: expected exactly one layer with media type application/vnd.metal-stack.os-image.tar.lz4, found 0",
		},
		{
			name:    "image index without linux platform",
			url:     url(":multiarch-no-linux"),
			wantErr: "image index contains no manifest for platform linux",
		},
		{
			name:    "unsupported media type",
			url:     url(":unknown-media-type"),
			wantErr: `unsupported manifest media type "application/vnd.unknown+json"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkIfImageUrlExists(t.Context(), "image", id, tt.url)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func Test_isLoopback(t *testing.T) {
	require.True(t, isLoopback("localhost:5000"))
	require.True(t, isLoopback("127.0.0.1:5000"))
	require.True(t, isLoopback("[::1]:5000"))
	require.False(t, isLoopback("ghcr.io"))
}
