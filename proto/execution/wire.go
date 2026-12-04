package execution

const Capability = "shell-execution-v1"
const BackgroundCapability = "shell-execution-v2"
const PowerShellCapability = "powershell-execution-v1"
const PowerShell = "powershell"
const MaxWireBytes = 8 * 1024 * 1024
const DefaultWaitMS = 5 * 60 * 1000

// Request is carried only inside the authenticated, one-use execution stream.
// It contains no Actor or approved boolean: policy/approval is enforced by the
// control plane before admission. Instance fences Agent process replacement.
type Request struct {
	Action      string             `json:"action"`
	Instance    string             `json:"instance"`
	Session     string             `json:"session"`
	Sequence    uint64             `json:"sequence,omitempty"`
	CWD         string             `json:"cwd,omitempty"`
	Command     string             `json:"command,omitempty"`
	ExecutionID string             `json:"execution_id,omitempty"`
	WaitMS      int                `json:"wait_ms,omitempty"`
	Management  *ManagementRequest `json:"management,omitempty"`
}

type Response struct {
	Instance    string              `json:"instance"`
	Session     string              `json:"session"`
	Result      Result              `json:"result"`
	Error       string              `json:"error,omitempty"`
	Running     bool                `json:"running,omitempty"`
	ExecutionID string              `json:"execution_id,omitempty"`
	Cancelled   bool                `json:"cancelled,omitempty"`
	Management  *ManagementResponse `json:"management,omitempty"`
}
