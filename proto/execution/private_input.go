package execution

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const PrivateInputCapability = "private-input-v1"
const MaxPrivateFieldBytes = 16 * 1024

// PrivateInput travels only in ManagementRequest.Secret for kind private_input.
// A separate kind makes an old Agent fail closed even on a stale capability check.
type PrivateInput struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Token    string `json:"token,omitempty"`
}

func (p PrivateInput) Valid(kind string) bool {
	valid := func(s string) bool {
		return len(s) > 0 && len(s) <= MaxPrivateFieldBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
	}
	switch kind {
	case "account":
		return valid(p.Username) && valid(p.Password) && p.Token == ""
	case "token":
		return valid(p.Token) && p.Username == "" && p.Password == ""
	}
	return false
}

func DecodePrivateInput(data []byte) (PrivateInput, bool) {
	var p PrivateInput
	if len(data) > 12*MaxPrivateFieldBytes+128 || !utf8.Valid(data) || json.Unmarshal(data, &p) != nil {
		return PrivateInput{}, false
	}
	return p, p.Valid("account") || p.Valid("token")
}
