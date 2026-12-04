package dbworkspace

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
)

func TestConnectionTestExposesOnlyTheServerRelease(t *testing.T) {
	for input, want := range map[string]string{
		"17.9 (Homebrew)": "17.9", "19beta2": "19beta2", "19devel": "19devel",
		"8.4.7-commercial": "8.4.7", "11.8.6-MariaDB": "11.8.6", "11.2.0.4.0": "11.2.0.4.0",
		"5.5.5-10.11.14-MariaDB": "10.11.14", "5.5.5-MariaDB": "5.5.5",
		"23.26.1.0.0": "23.26.1.0.0", "17.9 https://example.invalid/private": "17.9",
		"jdbc:postgresql://example.invalid": "", "": "", "17.9\nprivate": "", strings.Repeat("1", 129): "",
	} {
		if got := publicServerVersion(input); got != want {
			t.Errorf("public server release: got %q, want %q", got, want)
		}
	}
	payload, err := json.Marshal(ConnectionTest{OK: true})
	if err != nil || string(payload) != `{"ok":true}` {
		t.Fatal("optional version changed the successful connectivity response")
	}
}

func TestJDBCConnectionTestSelectsTheServerVersionColumn(t *testing.T) {
	raw := func(value string) jdbcworker.Cell { return jdbcworker.Cell{Kind: jdbcworker.Text, Data: []byte(value)} }
	result := jdbcworker.Result{
		Columns: []jdbcworker.Column{{Name: "PRODUCT"}, {Name: "VERSION"}, {Name: "VERSION_FULL"}},
		Rows:    [][]jdbcworker.Cell{{raw("Oracle AI Database"), raw("23.0.0.0.0"), raw("23.26.1.0.0")}},
	}
	if got := jdbcVersionColumn(result); got != "23.26.1.0.0" {
		t.Fatalf("full Oracle release was lost: %q", got)
	}
	result.Rows[0][2].Truncated = true
	if got := jdbcVersionColumn(result); got != "23.0.0.0.0" {
		t.Fatal("did not fall back to a complete version")
	}
	result.Columns = result.Columns[:2]
	result.Rows[0] = result.Rows[0][:2]
	if got := jdbcVersionColumn(result); got != "23.0.0.0.0" {
		t.Fatal("legacy Oracle column was lost")
	}
	result.Rows[0][1].ReadError = true
	if got := jdbcVersionColumn(result); got != "" {
		t.Fatal("returned an unreadable version")
	}
}
