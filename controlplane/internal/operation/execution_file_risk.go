package operation

import (
	"path"
	"strings"

	"github.com/naluoxi/opscairn/proto/execution"
)

func fileEditRisk(mode Mode, snapshot execution.FileSnapshot, content string) Risk {
	if mode == FullAccess {
		return Risk{}
	}
	physical := path.Join(snapshot.ParentPath, path.Base(snapshot.Path))
	if snapshot.Mode&0111 != 0 || securityConfigurationPath(snapshot.Path) || securityConfigurationPath(physical) || addsAuthenticationBypass(snapshot.Content, content) {
		return Risk{Approval: true, Mandatory: true, Review: true, Level: "high", Code: "security_configuration_change"}
	}
	risk := ordinaryExecutionRisk(mode)
	if mode == ApproveForMe {
		risk.Review = true
	}
	return risk
}

func securityConfigurationPath(filename string) bool {
	filename = strings.ToLower(path.Clean(filename))
	for _, root := range []string{"/etc/sudoers", "/etc/sudoers.d", "/etc/pam.d", "/etc/security", "/etc/passwd", "/etc/group", "/etc/systemd", "/usr/lib/systemd", "/lib/systemd", "/etc/init.d", "/etc/rc.local", "/etc/crontab", "/etc/cron.d", "/etc/cron.daily", "/etc/cron.hourly", "/etc/cron.weekly", "/etc/cron.monthly", "/var/spool/cron", "/etc/sysctl.conf", "/etc/sysctl.d", "/etc/nftables.conf", "/etc/iptables", "/etc/ufw", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/profile", "/etc/profile.d", "/etc/environment", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin", "/bin", "/sbin"} {
		if filename == root || strings.HasPrefix(filename, root+"/") {
			return true
		}
	}
	switch path.Base(filename) {
	case ".profile", ".bashrc", ".bash_profile", ".zshrc", ".zprofile", ".zshenv", "authorized_keys":
		return true
	}
	return false
}

func addsAuthenticationBypass(before, after string) bool {
	directives := func(content string) map[string]bool {
		values := map[string]bool{}
		for _, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(strings.ToLower(line))
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			fields := strings.FieldsFunc(line, func(char rune) bool { return char == '=' || char == ':' || char == ' ' || char == '\t' })
			if len(fields) == 0 {
				continue
			}
			switch strings.ReplaceAll(fields[0], "_", "-") {
			case "skip-grant-tables":
				if len(fields) == 1 || fields[1] != "0" && fields[1] != "off" && fields[1] != "false" {
					values[line] = true
				}
			case "ssl-verify", "verify-ssl", "tls-verify":
				if len(fields) > 1 && (fields[1] == "0" || fields[1] == "off" || fields[1] == "false") {
					values[line] = true
				}
			}
		}
		return values
	}
	old := directives(before)
	for value := range directives(after) {
		if !old[value] {
			return true
		}
	}
	return false
}
