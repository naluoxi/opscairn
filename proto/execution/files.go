package execution

const MaxFileBytes = 16 * 1024
const MaxFilePathBytes = 4096

// FileRequest carries a complete edit and the trusted snapshot it consumes.
// The controller supplies Expected from its sealed read operation, not from an
// unverified model-provided fingerprint.
type FileRequest struct {
	Path     string        `json:"path"`
	Expected *FileSnapshot `json:"expected,omitempty"`
	Content  string        `json:"content"`
}

// FileSnapshot contains internal consumption facts. Only path, existence and
// content belong in the model's read result; identities are not display copy.
type FileSnapshot struct {
	Path           string `json:"path"`
	ParentPath     string `json:"parent_path"`
	ParentIdentity string `json:"parent_identity"`
	Identity       string `json:"identity,omitempty"`
	Hash           string `json:"hash"`
	Exists         bool   `json:"exists"`
	Mode           uint32 `json:"mode"`
	UID            uint32 `json:"uid"`
	GID            uint32 `json:"gid"`
	Size           int64  `json:"size"`
	Content        string `json:"content"`
}
