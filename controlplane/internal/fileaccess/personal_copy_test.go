package fileaccess

import (
	"encoding/json"
	"testing"
)

func TestPersonalCopyProposal(t *testing.T) {
	for _, d := range []PersonalCopy{{SpaceToAsset, "/巡检/今天 日志", "/tmp/copy.txt", "", 31}, {AssetToSpace, "/结果.csv", "/C:/temp/result.csv", "agent-1", 0}} {
		raw, _ := json.Marshal(d)
		got, ok := ParsePersonalCopy(raw)
		if !ok || got != d {
			t.Fatal(got, ok)
		}
	}
	for _, d := range []PersonalCopy{{"asset_to_asset", "/a", "/b", "agent", 0}, {SpaceToAsset, "/a", "/b", "agent", 1}, {SpaceToAsset, "/", "/b", "agent", 0}, {AssetToSpace, "/../a", "/b", "agent", 0}, {SpaceToAsset, "/a", "/b\u202e", "agent", 0}, {SpaceToAsset, "/a", "/b", "", 0}} {
		raw, _ := json.Marshal(d)
		if _, ok := ParsePersonalCopy(raw); ok {
			t.Fatalf("invalid proposal %s", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"direction":"asset_to_space","space_path":"/a","asset_path":"/b","agent_id":"a","user_id":"2"}`, `{"scope":"personal","overwrite":true}`} {
		if _, ok := ParsePersonalCopy([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
}
func TestCopyDirectoryBoundary(t *testing.T) {
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{`{"scope":"personal","path":"/"}`, true}, {`{"scope":"asset","path":"/logs","agent_id":"abc"}`, true},
		{`{"scope":"personal","path":"/","agent_id":"abc"}`, false}, {`{"scope":"asset","path":"/"}`, false},
		{`{"scope":"personal","path":"/../other"}`, false}, {`{"scope":"personal","path":"/","user_id":"7"}`, false},
	} {
		if _, ok := ParseCopyDirectory([]byte(tc.raw)); ok != tc.ok {
			t.Fatal(tc.raw)
		}
	}
}
