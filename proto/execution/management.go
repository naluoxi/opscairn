package execution

const ManagementCapability = "host-management-v1"
const ManagementTimeoutMS = 30 * 1000

// Management requests use the authenticated execution stream without consuming
// the persistent shell's sequence. Command contains public execution logic;
// generated private output is never part of the request or an ordinary receipt.
type ManagementRequest struct {
	ID      string       `json:"id"`
	Kind    string       `json:"kind,omitempty"`
	File    *FileRequest `json:"file,omitempty"`
	Command string       `json:"command,omitempty"`
	CWD     string       `json:"cwd,omitempty"`
	// Secret is transient authenticated transport input, never an AI argument.
	Secret []byte `json:"secret,omitempty"`
}

type ManagementResponse struct {
	ID           string        `json:"id"`
	Status       string        `json:"status"`
	ErrorCode    string        `json:"error_code,omitempty"`
	OutcomeKnown bool          `json:"outcome_known"`
	ExitCode     int           `json:"exit_code"`
	Cancelled    bool          `json:"cancelled,omitempty"`
	File         *FileSnapshot `json:"file,omitempty"`
	// PrivateArtifact is transient transport data. It is never a receipt or an
	// ordinary execution result; both endpoints must clear it after consumption.
	PrivateArtifact []byte `json:"private_artifact,omitempty"`
}
