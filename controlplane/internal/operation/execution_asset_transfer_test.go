package operation

import "testing"

func TestAssetTransferStrictTarget(t *testing.T) {
	for _, args := range []string{
		`{"path":"/f","library_id":"1","description":"import"}`,
		`{"agent_id":"a","connection_id":"1","path":"/f","library_id":"1","description":"import"}`,
		`{"agent_id":"a","path":"/f","library_id":"1","description":"import","overwrite":true}`,
		`{"agent_id":"a","path":"/f","library_id":"1","description":"import","library_origin_host":"2"}`,
		`{"agent_id":"a","path":"/f","path":"/g","library_id":"1","description":"import"}`,
		`{"agent_id":"a","path":"../f","library_id":"1","description":"import"}`,
		`{"agent_id":"a","path":"/f","description":"import"}`,
	} {
		if _, err := assetTransferRequest("asset_import_file", []byte(args), FullAccess); err == nil {
			t.Fatalf("accepted invalid arguments %s", args)
		}
	}
	windows := []byte(`{"agent_id":"a","path":"/C:/数据/日志 1.txt","library_id":"1","description":"import"}`)
	if r, err := assetTransferRequest("asset_import_file", windows, FullAccess); err != nil || r.Path != "/C:/数据/日志 1.txt" {
		t.Fatalf("Windows drive path: %q, %v", r.Path, err)
	}
	importArgs := []byte(`{"agent_id":"a","path":"/f","library_id":"1","description":"import"}`)
	if _, err := assetTransferRequest("asset_export_file", importArgs, FullAccess); err == nil {
		t.Fatal("export accepted a destination library id")
	}
	if _, err := assetTransferRequest("asset_import_file", importArgs, RequestApproval); ExecutionErrorCode(err) != "execution_intent_required" {
		t.Fatal("missing reason", err)
	}
	if _, err := assetTransferRequest("asset_import_file", importArgs, FullAccess); err != nil {
		t.Fatal(err)
	}
	if _, err := assetTransferRequest("asset_export_file", []byte(`{"connection_id":"2","path":"/f","description":"export","reason":"test"}`), ApproveForMe); err != nil {
		t.Fatal(err)
	}
}

func TestAssetTransferRisk(t *testing.T) {
	var b executionBinding
	b.Resource = ResourceRef{Kind: "host", ID: 1}
	for _, mode := range []Mode{FullAccess, RequestApproval, ApproveForMe} {
		for _, action := range []string{"asset_import_file", "asset_export_file"} {
			risk := executionRisk(mode, action, ExecutionRequest{}, b)
			if risk.Approval != (mode != FullAccess) || risk.Review != (mode == ApproveForMe) {
				t.Fatal(action, mode, risk)
			}
		}
		risk := executionRisk(mode, "asset_import_file", ExecutionRequest{LibraryOriginHost: 2}, b)
		if !risk.Approval || !risk.Mandatory || risk.Review || risk.Code != "cross_asset_copy" {
			t.Fatal(mode, risk)
		}
	}
}
