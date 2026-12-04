package api

import (
	"errors"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
)

func TestMoveOutcomeClassification(t *testing.T) {
	for _, err := range []error{fileaccess.ErrUnconfirmed, fileaccess.ErrResultAudit} {
		_, _, code := fileErrorDetail(err)
		if code != "outcome_unknown" {
			t.Fatalf("lost unknown marker for %v", err)
		}
	}
	_, message, code := fileErrorDetail(fileaccess.ErrCrossDevice)
	if message != fileaccess.ErrCrossDevice.Error() || code == "outcome_unknown" {
		t.Fatal("cross-device failure misclassified")
	}
	if errors.Is(fileaccess.ErrCrossDevice, fileaccess.ErrUnconfirmed) {
		t.Fatal("cross-device is a known refusal")
	}
}
