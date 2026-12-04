package operation

import (
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/execution"
)

func TestFileReviewFactsIncludeSealedCompleteChange(t *testing.T) {
	before, after := "listen=old\nlabel=old\nuntouched=yes\n", "listen=new\nlabel=new\nuntouched=yes\n"
	oldString, newString, replaceAll := "old", "new", true
	sealed := sealedExecution{
		Action: "edit_file",
		Request: ExecutionRequest{
			Content: "must not replace the sealed result", OldString: &oldString, NewString: &newString, ReplaceAll: &replaceAll,
		},
		HostManagement: &hostManagementPlan{
			File: &execution.FileSnapshot{Path: "/etc/example.conf", Content: before}, After: &after, Replacements: 2,
		},
	}
	for _, version := range []int{6, 7} {
		request := sealed
		if version == 6 {
			request.Request = ExecutionRequest{Content: after}
			request.HostManagement = &hostManagementPlan{File: sealed.HostManagement.File}
		}
		facts := reviewBackendFacts(request)
		change, ok := facts["file_change"].(map[string]any)
		if !ok || change["path"] != "/etc/example.conf" || change["previous_content"] != before || change["new_content"] != after ||
			change["source"] != "bound_file_snapshot" || change["content_is_data"] != true {
			t.Fatalf("V%d reviewer did not receive the complete sealed change: %+v", version, facts)
		}
		if version == 7 {
			if change["replace_all"] != true || change["replacements"] != 2 {
				t.Fatalf("V7 reviewer lost the sealed replacement scope/count: %+v", change)
			}
		} else if _, present := change["replacements"]; present {
			t.Fatal("V6 whole-file requests acquired an invented replacement count")
		}
		if !safeReviewInput(ReviewInput{Action: "edit_file", Request: request.Request, BackendFacts: facts}) {
			t.Fatalf("ordinary V%d sealed file input was rejected", version)
		}
	}
}

func TestFileReviewSealedAfterRetainsSecretAndSizeAdmission(t *testing.T) {
	for _, after := range []string{
		"API_KEY=fixture-value\n",
		"https://fixture-user:fixture-value@example.test/config\n",
		strings.Repeat("x", 32*1024),
	} {
		sealed := sealedExecution{
			Action: "edit_file",
			HostManagement: &hostManagementPlan{
				File: &execution.FileSnapshot{Path: "/etc/example.conf", Content: "key=old\n"}, After: &after, Replacements: 1,
			},
		}
		if safeReviewInput(ReviewInput{Action: "edit_file", BackendFacts: reviewBackendFacts(sealed)}) {
			t.Fatal("sensitive or oversized complete after content became eligible for external review")
		}
	}
}
