package version

import (
	"context"
	"log/slog"
	"reflect"
	"testing"

	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	"github.com/metal-stack/metal-apiserver/pkg/test"
	"github.com/metal-stack/v"
)

func Test_versionServiceServer_Get(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		ctx               context.Context
		req               *apiv2.VersionServiceGetRequest
		log               *slog.Logger
		revision          string
		version           string
		metalStackVersion string
		want              *apiv2.VersionServiceGetResponse
		wantErr           bool
	}{
		{
			name:              "simple",
			ctx:               t.Context(),
			req:               &apiv2.VersionServiceGetRequest{},
			revision:          "abc",
			version:           "v0.0.1",
			metalStackVersion: "v1.16.1",
			log:               slog.Default(),
			want:              &apiv2.VersionServiceGetResponse{Version: &apiv2.Version{Version: "v0.0.1", Revision: "abc", MetalStackReleaseVersion: "v1.16.1"}},
			wantErr:           false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v.Revision = tt.revision
			v.Version = tt.version
			a := &versionServiceServer{
				log:                      tt.log,
				metalStackReleaseVersion: tt.metalStackVersion,
			}
			if tt.wantErr == false {
				// Execute proto based validation
				test.Validate(t, tt.req)
			}
			got, err := a.Get(tt.ctx, tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("versionServiceServer.Get() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("versionServiceServer.Get() = %v, want %v", got, tt.want)
			}
		})
	}
}
