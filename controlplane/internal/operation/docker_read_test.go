package operation

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/dockermanagement"
)

func TestDockerFactsNormalizeAndBoundModelPage(t *testing.T) {
	items := make([]DockerContainerFact, 0, 50)
	for i := 0; i < 50; i++ {
		item := dockerFact(dockermanagement.Container{
			ID:     fmt.Sprintf("%064x", i+1),
			Name:   strings.Repeat("<", 240),
			Image:  "private-image-secret",
			State:  strings.Repeat("private-state", 30),
			Health: "private-health",
		})
		if item.State != "unknown" || item.Health != "unknown" || len([]rune(item.Name)) != 128 {
			t.Fatal("unbounded or noncanonical state reached facts")
		}
		items = append(items, item)
	}
	raw, err := json.Marshal(DockerFacts{Code: "ok", Containers: items})
	if err != nil || len(raw) > 48*1024-512 || strings.Contains(string(raw), "private-") {
		t.Fatal("maximum model page exceeds budget or includes unselected fields", len(raw), err)
	}
}
