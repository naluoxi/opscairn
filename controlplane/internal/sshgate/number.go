// Package sshgate resolves the compact login addresses used by the SSH gateway.
package sshgate

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

// Login is a selector, never an identity or a permission. A zero number
// means the corresponding component was omitted and still needs resolving.
type Login struct {
	Username   string
	Host       int64
	Connection int64
}

var ErrLogin = errors.New("invalid SSH gateway login")

func ParseLogin(s string) (Login, error) {
	parts := strings.SplitN(s, "+", 4)
	if len(parts) > 3 || !auth.ValidUsername(parts[0]) {
		return Login{}, ErrLogin
	}
	login := Login{Username: parts[0]}
	fields := []*int64{&login.Host, &login.Connection}
	for i, v := range parts[1:] {
		n, err := strconv.ParseUint(v, 10, 63)
		if err != nil || n == 0 {
			return Login{}, ErrLogin
		}
		*fields[i] = int64(n)
	}
	return login, nil
}

func (l Login) String() string {
	if l.Host == 0 {
		return l.Username
	}
	if l.Connection == 0 {
		return fmt.Sprintf("%s+%03d", l.Username, l.Host)
	}
	return fmt.Sprintf("%s+%03d+%02d", l.Username, l.Host, l.Connection)
}
