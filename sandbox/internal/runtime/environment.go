package runtime

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// These values are visible to every workload on the node. Never inherit the
// Connector process environment or let a preset reconfigure execd or its loader.
func validEnvironment(env map[string]string) bool {
	if len(env) > 64 {
		return false
	}
	total := 0
	for key, value := range env {
		total += len(key) + len(value)
		if total > 16<<10 || !envName.MatchString(key) || len(value) > 4096 ||
			!utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
		upper := strings.ToUpper(key)
		switch upper {
		case "HOME", "TMPDIR", "PATH", "PWD", "SHELL", "ENV", "BASH_ENV", "BASHOPTS", "SHELLOPTS", "IFS", "GODEBUG", "GOTRACEBACK":
			return false
		}
		for _, prefix := range []string{"EXECD_", "OPENSANDBOX_", "OPSCAIRN_", "LD_", "JUPYTER_"} {
			if strings.HasPrefix(upper, prefix) {
				return false
			}
		}
	}
	return true
}

func applyEnvironment(dst, presets map[string]string, docker bool) {
	for key, value := range presets {
		if !docker {
			// Kubernetes expands $(NAME) in Pod env entries. Escape dollars
			// so that preset values remain literal, as in Docker.
			value = strings.ReplaceAll(value, "$", "$$")
		}
		dst[key] = value
	}
}
