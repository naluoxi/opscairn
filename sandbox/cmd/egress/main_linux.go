// The sidecar is the only process granted NET_ADMIN. Do not start the
// upstream supervisor or advertise readiness until the transaction commits.
package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"syscall"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/sandbox/internal/egress"
)

func main() {
	const key = "OPENSANDBOX_EGRESS_RULES"
	var wire osb.NetworkPolicy
	if os.Getenv("OPENSANDBOX_EGRESS_MODE") != "dns+nft" || json.Unmarshal([]byte(os.Getenv(key)), &wire) != nil {
		log.Fatal("missing dns+nft policy")
	}
	policy, rules, err := egress.Compile(&wire)
	if err != nil {
		log.Fatal(err)
	}
	cmd := exec.Command("/usr/sbin/nft", "-f", "-")
	cmd.Stdin = bytes.NewBufferString(rules)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		log.Fatal(err)
	}
	data, err := json.Marshal(policy)
	if err != nil || os.Setenv(key, string(data)) != nil {
		log.Fatal("cannot configure egress")
	}
	const dir = "/opt/opensandbox-egress/"
	args := []string{dir + "supervisor", "--pre-start=" + dir + "cleanup.sh", "--name=egress", "--grace-period=20s", "--", dir + "egress"}
	log.Fatal(syscall.Exec(args[0], args, os.Environ()))
}
