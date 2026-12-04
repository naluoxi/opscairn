// Package servertrust binds a short-lived administrator review to one observed
// server identity. Tokens cannot be used for credentials or another protocol.
package servertrust

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

var ErrOutcomeUnknown = errors.New("服务器身份更新结果尚未确认，请重新连接核实")

var ErrReview = errors.New("服务器身份核对已失效，请重新核对")

type Review struct {
	Address   string    `json:"address"`
	Port      int       `json:"port"`
	Previous  string    `json:"previous"`
	Observed  string    `json:"observed"`
	Algorithm string    `json:"algorithm,omitempty"`
	Revision  string    `json:"revision"`
	Route     string    `json:"route"`
	Expires   time.Time `json:"expires_at"`
	Token     string    `json:"token,omitempty"`
}

func Seal(vault *credential.Vault, binding string, review Review) (Review, error) {
	if vault == nil {
		return Review{}, credential.ErrUnavailable
	}
	review.Token = ""
	review.Expires = time.Now().Add(5 * time.Minute)
	data, err := json.Marshal(review)
	if err != nil {
		return Review{}, err
	}
	review.Token = base64.RawURLEncoding.EncodeToString(vault.Seal("server-trust-review:"+binding, data))
	return review, nil
}

func Open(vault *credential.Vault, binding, token string) (Review, error) {
	if vault == nil || len(token) > 8192 {
		return Review{}, ErrReview
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return Review{}, ErrReview
	}
	plain, err := vault.Open("server-trust-review:"+binding, data)
	if err != nil {
		return Review{}, ErrReview
	}
	defer clear(plain)
	var review Review
	if json.Unmarshal(plain, &review) != nil || !review.Expires.After(time.Now()) || review.Expires.After(time.Now().Add(5*time.Minute)) {
		return Review{}, ErrReview
	}
	return review, nil
}
