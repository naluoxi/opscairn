package sshgate

import (
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/sshexec"
	"golang.org/x/crypto/ssh"
)

func TestSessionRequest(t *testing.T) {
	encode := func(value string) []byte { return ssh.Marshal(struct{ Value string }{value}) }
	for _, tc := range []struct {
		kind                  string
		payload               []byte
		wantKind, wantCommand string
	}{
		{"shell", nil, "shell", ""},
		{"exec", encode("ls /tmp"), "exec", "ls /tmp"},
		{"exec", encode("rsync --server -e.LsfxC . /tmp/out"), "exec", "rsync --server -e.LsfxC . /tmp/out"},
		{"exec", encode("scp -t /tmp/out"), "exec", "scp -t /tmp/out"},
		{"exec", encode("scp -f /tmp/in"), "exec", "scp -f /tmp/in"},
		{"subsystem", encode("sftp"), "sftp", ""},
		{"subsystem", encode("sftp-server"), "", ""},
		{"subsystem", encode("SFTP"), "", ""},
		{"exec", encode(""), "", ""},
		{"exec", encode("hello\x00world"), "", ""},
		{"exec", encode(strings.Repeat("x", sshexec.MaxCommandBytes+1)), "", ""},
		{"exec", append(encode("ls"), 0), "", ""},
		{"subsystem", []byte("sftp"), "", ""},
		{"shell", encode(""), "", ""},
		{"env", encode("PATH"), "", ""},
	} {
		r, ok := sessionRequest(tc.kind, tc.payload)
		if ok != (tc.wantKind != "") || ok && (r.Kind != tc.wantKind || r.Command != tc.wantCommand) {
			t.Errorf("unexpected result for %s (%d bytes): accepted=%t kind=%s", tc.kind, len(tc.payload), ok, r.Kind)
		}
	}
}
