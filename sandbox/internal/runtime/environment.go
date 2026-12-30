package runtime

import (
	"strings"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func validEnvironment(env map[string]string) bool { return workspace.ValidEnvironment(env) }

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
