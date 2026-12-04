// Package dockermanagement defines the bounded human Docker interface.
// It deliberately carries no arbitrary Engine URL, SDK options, or environment.
package dockermanagement

import "regexp"

const Capability = "docker-human-v1"
const QueryCapability = "docker-query-v1"
const MaxContainers = 200
const MaxLogBytes = 1 << 20
const MaxRequestBytes = 4096

var containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ValidID(id string) bool { return containerID.MatchString(id) }

type Request struct {
	Operation string `json:"operation"`
	ID        string `json:"id,omitempty"`
	Tail      int    `json:"tail,omitempty"`
	Follow    bool   `json:"follow,omitempty"`
}

func (r Request) Valid() bool {
	switch r.Operation {
	case "query":
		return (r.ID == "" || ValidID(r.ID)) && r.Tail == 0 && !r.Follow
	case "status", "list":
		return r.ID == "" && r.Tail == 0 && !r.Follow
	case "inspect", "start", "stop", "restart":
		return ValidID(r.ID) && r.Tail == 0 && !r.Follow
	case "logs":
		return ValidID(r.ID) && r.Tail >= 1 && r.Tail <= 1000
	}
	return false
}

type Container struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Image     string `json:"image"`
	State     string `json:"state"`
	Health    string `json:"health"`
	AgentSelf bool   `json:"agent_self,omitempty"`
}

type Response struct {
	Code       string      `json:"code,omitempty"`
	SampledAt  string      `json:"sampled_at"`
	Version    string      `json:"version,omitempty"`
	Containers []Container `json:"containers,omitempty"`
	Container  *Container  `json:"container,omitempty"`
	Truncated  bool        `json:"truncated,omitempty"`
	Chunk      string      `json:"chunk,omitempty"`
	Done       bool        `json:"done,omitempty"`
}
