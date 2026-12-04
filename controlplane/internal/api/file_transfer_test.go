package api

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
)

func TestSpaceAssetCopyEndpoints(t *testing.T) {
	target := fileaccess.Target{Host: 12, Connection: 34}
	request := spaceAssetCopy{SpacePath: "/reports/sample.txt", AssetPath: "/incoming/sample.txt"}
	for _, direction := range []string{fileaccess.SpaceToAsset, fileaccess.AssetToSpace} {
		request.Direction = direction
		copy, err := request.endpoints(target)
		if err != nil {
			t.Fatal(err)
		}
		space, asset := copy.Source, copy.Destination
		if direction == fileaccess.AssetToSpace {
			asset, space = copy.Source, copy.Destination
		}
		if space.Kind != "personal" || space.Path != request.SpacePath || space.Target.Host != 0 || space.Target.Agent != "" || space.Target.Connection != 0 {
			t.Fatalf("%s: unexpected personal endpoint: %+v", direction, space)
		}
		if asset.Kind != "asset" || asset.Path != request.AssetPath || asset.Target.Host != target.Host || asset.Target.Connection != target.Connection {
			t.Fatalf("%s: unexpected asset endpoint: %+v", direction, asset)
		}
	}
	for _, direction := range []string{"", "asset_to_asset", "personal_to_personal"} {
		request.Direction = direction
		if _, err := request.endpoints(target); err != fileaccess.ErrInvalid {
			t.Fatalf("direction %q: got %v", direction, err)
		}
	}
	request.Direction = fileaccess.AssetToSpace
	for _, invalid := range []fileaccess.Target{{Host: 12}, {Connection: 34}, {Host: 12, Agent: "agent-1", Connection: 34}} {
		if _, err := request.endpoints(invalid); err != fileaccess.ErrInvalid {
			t.Fatalf("invalid asset connection accepted: %+v", invalid)
		}
	}
	request.SpacePath = "/../another-space/sample.txt"
	if _, err := request.endpoints(target); err != fileaccess.ErrInvalid {
		t.Fatal("expected non-canonical personal path to be rejected")
	}
}

func TestCopyReaderWithholdsFinalChunkUntilEOF(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		size   int64
		want   string
		valid  bool
	}{
		{"exact", "data", 4, "data", true},
		{"short", "data", 5, "data", false},
		{"extra", "data!", 4, "", false},
		{"empty", "", 0, "", true},
		{"unexpected data for empty file", "data", 0, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			progress := &copyProgress{}
			reader := &copyReader{ctx: context.Background(), source: strings.NewReader(test.source), progress: progress, remaining: test.size}
			if test.size == 0 {
				if err := reader.end(); (err == nil) != test.valid {
					t.Fatalf("unexpected result: %v", err)
				}
				return
			}
			body, err := io.ReadAll(reader)
			if string(body) != test.want || (err == nil) != test.valid {
				t.Fatalf("body %q, error %v", body, err)
			}
		})
	}
}
