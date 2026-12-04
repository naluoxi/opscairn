// Package execution contains transport-independent execution facts. These types
// do not authorize execution and are not an Agent RPC capability declaration.
package execution

const SSHStateNotice = "CWD、变量和函数不保留；下次从指定 CWD 和初始环境开始。"

type Result struct {
	Sequence       uint64 `json:"sequence"`
	Stdout         string `json:"stdout"`
	Stderr         string `json:"stderr"`
	ExitCode       int    `json:"exit_code"`
	CWD            string `json:"cwd,omitempty"`
	StatePreserved bool   `json:"state_preserved"`
	OutcomeKnown   bool   `json:"outcome_known"`
	Truncated      bool   `json:"truncated"`
	Notice         string `json:"notice,omitempty"`
}
