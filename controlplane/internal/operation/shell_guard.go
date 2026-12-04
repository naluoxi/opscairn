package operation

import (
	"fmt"
	"strings"

	"github.com/naluoxi/opscairn/proto/execution"
)

func shellGuardResult(result execution.Result, command, guarded string, compound ...bool) map[string]any {
	payload := map[string]any{"result": result}
	if guarded == "" || !result.OutcomeKnown {
		return payload
	}
	const marker = "\x1eopscairn-denied:"
	code := ""
	var diagnostic strings.Builder
	for _, line := range strings.SplitAfter(result.Stderr, "\n") {
		index := strings.Index(line, marker)
		if index >= 0 && strings.HasSuffix(line, "\n") {
			candidate := strings.TrimSuffix(strings.TrimSuffix(line[index+len(marker):], "\n"), "\r")
			switch candidate {
			case "protected_path", "shell_path_unresolved", "shell_path_unverified", "shell_path_changed", "shell_delete_scope", "shell_service_changed", "shell_package_changed":
				code = candidate
				diagnostic.WriteString(line[:index])
				continue
			}
		}
		diagnostic.WriteString(line)
	}
	if code == "" {
		if len(compound) > 0 && compound[0] && result.Truncated {
			payload["guard_unverified"], payload["code"] = true, "shell_guard_unverified"
		}
		return payload
	}
	result.Stderr = diagnostic.String()
	payload["result"] = result
	payload["denied"], payload["code"] = true, code
	if plan, ok := planShellCommand(command); ok && plan.Write {
		// A late filesystem change can stop a later operand after an earlier
		// operand has completed. Do not report the whole invocation as unused.
		payload["partial_effects_possible"] = true
	}
	return payload
}

func shellGuardFailed(payload map[string]any) bool {
	return payload["denied"] == true || payload["guard_unverified"] == true
}

// Ordinary file commands run with a sealed, deterministic guard in the same
// remote invocation. The guard pins physical parent directories; reads pin file
// descriptors before passing any bytes to a utility. It does not create an OS
// sandbox for arbitrary programs or hostile processes with the same privileges.
func compileShellPlan(plan shellCommandPlan, cwd string) string {
	return compileShellPlanDiagnostic(plan, cwd, false)
}

func compileShellPlanDiagnostic(plan shellCommandPlan, cwd string, compound bool) string {
	return compileShellPlanBound(plan, cwd, compound, ShellReviewFacts{}, false)
}

func compileShellPlanWithFacts(plan shellCommandPlan, cwd string, facts ShellReviewFacts) string {
	return compileShellPlanDiagnosticWithFacts(plan, cwd, false, facts)
}

func compileShellPlanDiagnosticWithFacts(plan shellCommandPlan, cwd string, compound bool, facts ShellReviewFacts) string {
	return compileShellPlanBound(plan, cwd, compound, facts, true)
}

func compileShellPlanBound(plan shellCommandPlan, cwd string, compound bool, facts ShellReviewFacts, requireReadFacts bool) string {
	var script strings.Builder
	script.WriteString(shellPathGuard)
	if compound {
		script.WriteString("\n_oc_deny() { printf '\\036opscairn-denied:%s\\n' \"$1\" >&3; exit 125; }\n")
	}
	script.WriteString(shellSensitiveGuard)
	script.WriteString(shellIdentityGuard)
	script.WriteString("\n_oc_scan=" + quoteShell(shellSensitiveGuard+shellIdentityGuard+`
_oc_expected=$1
shift
for _oc_entry do
    if _oc_sensitive "$_oc_entry"; then
        printf 'blocked\n'
        exit 0
    fi
    if [ ! -L "$_oc_entry" ]; then
        _oc_identity=$(_oc_file_identity "$_oc_entry") || exit 1
        if [ "${_oc_identity%%:*}" != "$_oc_expected" ]; then
            printf 'blocked\n'
            exit 0
        fi
    fi
done
`) + "\n")
	fmt.Fprintf(&script, "\n_oc_base=%s\n", quoteShell(cwd))
	script.WriteString("cd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n_oc_base=$(/bin/pwd -P) || _oc_deny shell_path_unresolved\n")
	if plan.Delete {
		script.WriteString("_oc_home=$HOME\nif [ -d \"$HOME\" ]; then\n_oc_home=$(cd -P \"$HOME\" && /bin/pwd -P) || _oc_deny shell_path_unresolved\nfi\n")
	}
	if plan.Name == "systemctl" {
		script.WriteString("SYSTEMD_PAGER=cat; PAGER=cat; SYSTEMD_PAGERSECURE=1\nexport SYSTEMD_PAGER PAGER SYSTEMD_PAGERSECURE\n")
		script.WriteString("exec /usr/bin/systemctl --no-pager --no-ask-password")
		for _, option := range plan.Options {
			fmt.Fprintf(&script, " %s", quoteShell(option))
		}
		action := plan.Action
		if action == "" {
			action = "status"
		}
		fmt.Fprintf(&script, " %s", quoteShell(action))
		for _, unit := range plan.Paths {
			fmt.Fprintf(&script, " %s", quoteShell(unit))
		}
	} else if plan.Name == "cat" || plan.Name == "grep" || plan.Name == "sed" {
		if requireReadFacts {
			script.WriteString(shellReadIdentityGuard)
		}
		for index, filename := range plan.Paths {
			fd := index + 4
			fmt.Fprintf(&script, "\n_oc_resolve %s 1 || exit $?\n_oc_read_check || exit $?\n", quoteShell(filename))
			fmt.Fprintf(&script, "exec %d<\"./$_oc_leaf\" || exit $?\n", fd)
			fmt.Fprintf(&script, "[ ! -L \"./$_oc_leaf\" ] && [ -f /dev/fd/%d ] || _oc_deny shell_path_changed\n", fd)
			fmt.Fprintf(&script, "_oc_original=$(_oc_file_identity \"./$_oc_leaf\") && _oc_opened=$(_oc_stdin_identity <&%d) || _oc_deny shell_path_changed\n", fd)
			script.WriteString("[ \"$_oc_original\" = \"$_oc_opened\" ] || _oc_deny shell_path_changed\n")
			script.WriteString("_oc_read_check || exit $?\n")
			if requireReadFacts {
				if fingerprint, ok := shellReadFact(filename, facts); ok {
					script.WriteString("_oc_read_snapshot=$(_oc_read_fingerprint \"$_oc_opened\") || _oc_deny shell_path_changed\n")
					script.WriteString("[ \"${_oc_read_snapshot%% *}\" = " + quoteShell(fingerprint) + " ] || _oc_deny shell_path_changed\n")
				} else {
					script.WriteString("_oc_deny shell_path_unverified\n")
				}
			}
		}
		if plan.Name == "cat" {
			script.WriteString("cat")
			writeShellArguments(&script, plan.Options)
			script.WriteString(" --")
			for index := range plan.Paths {
				fmt.Fprintf(&script, " /dev/fd/%d", index+4)
			}
		} else if plan.Name == "sed" {
			script.WriteString("sed -n -e " + quoteShell(plan.Pattern))
			for index := range plan.Paths {
				fmt.Fprintf(&script, " /dev/fd/%d", index+4)
			}
		} else {
			script.WriteString("_oc_status=1\n")
			for index, filename := range plan.Paths {
				script.WriteString("grep")
				writeShellArguments(&script, plan.Options)
				if len(plan.Paths) > 1 && !containsShellOption(plan.Options, "-h") {
					script.WriteString(" -H")
				}
				fmt.Fprintf(&script, " %s -e %s <&%d\n_oc_result=$?\n", quoteShell("--label="+filename), quoteShell(plan.Pattern), index+4)
				script.WriteString("if [ \"$_oc_result\" -gt 1 ]; then exit \"$_oc_result\"; fi\nif [ \"$_oc_result\" -eq 0 ]; then _oc_status=0; fi\n")
			}
			script.WriteString("exit \"$_oc_status\"")
		}
	} else {
		if fact, owned := ownedShellTarget(plan, facts); owned {
			script.WriteString(shellHumanTargetGuard)
			fmt.Fprintf(&script, "_oc_resolve %s 0 || exit $?\n_oc_human_target_check\n", quoteShell(fact.Path))
			script.WriteString("_oc_snapshot=$(_oc_target_fingerprint) || _oc_deny shell_path_changed\n")
			script.WriteString("[ \"${_oc_snapshot%% *}\" = " + quoteShell(fact.Fingerprint) + " ] || _oc_deny shell_path_changed\n")
		}
		// Check every operand before making the first change, then repeat the
		// check while operating from its physical parent directory.
		for _, filename := range plan.Paths {
			if plan.Name == "mkdir" && containsShellOption(plan.Options, "-p") {
				fmt.Fprintf(&script, "\n(_oc_mkdir_path %s 0) || exit $?\n", quoteShell(filename))
				continue
			}
			follow := 1
			if plan.Delete {
				follow = 0
			}
			fmt.Fprintf(&script, "\n(_oc_resolve %s %d && _oc_write_check %t) || exit $?\n", quoteShell(filename), follow, plan.Delete)
		}
		for _, filename := range plan.Paths {
			if plan.Name == "mkdir" && containsShellOption(plan.Options, "-p") {
				fmt.Fprintf(&script, "\n(_oc_mkdir_path %s 1) || exit $?\n", quoteShell(filename))
				continue
			}
			follow := 1
			if plan.Delete {
				follow = 0
			}
			fmt.Fprintf(&script, "\n(\n_oc_resolve %s %d || exit $?\n", quoteShell(filename), follow)
			if fact, owned := ownedShellTarget(plan, facts); owned {
				script.WriteString("_oc_snapshot=$(_oc_target_fingerprint) || _oc_deny shell_path_changed\n")
				script.WriteString("[ \"${_oc_snapshot%% *}\" = " + quoteShell(fact.Fingerprint) + " ] || _oc_deny shell_path_changed\n")
			}
			fmt.Fprintf(&script, "_oc_write_check %t || exit $?\n", plan.Delete)
			if plan.Name == "touch" {
				// BSD touch -h does not create absent files. Noclobber creates
				// an empty file atomically without following a newly added link.
				if !containsShellOption(plan.Options, "-c") {
					script.WriteString("if [ ! -e \"./$_oc_leaf\" ] && [ ! -L \"./$_oc_leaf\" ]; then\n(set -C; : >\"./$_oc_leaf\") || _oc_deny shell_path_changed\nfi\n")
				}
				script.WriteString("touch")
			} else {
				script.WriteString(plan.Name)
			}
			writeShellArguments(&script, plan.Options)
			if plan.Name == "touch" {
				// A final-component link introduced after validation must not
				// redirect touch to a different inode.
				script.WriteString(" -h")
			}
			script.WriteString(" -- \"./$_oc_leaf\"\n) || exit $?\n")
		}
	}
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script.String())
}

func quoteShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeShellArguments(script *strings.Builder, args []string) {
	for _, arg := range args {
		fmt.Fprintf(script, " %s", quoteShell(arg))
	}
}

func containsShellOption(options []string, wanted string) bool {
	for _, option := range options {
		if option == wanted {
			return true
		}
	}
	return false
}

const shellPathGuard = `PATH=/usr/bin:/bin
export PATH
CDPATH=
export CDPATH
unset ENV BASH_ENV

_oc_deny() {
    printf '\036opscairn-denied:%s\n' "$1" >&2
    exit 125
}

_oc_protected_write() {
    [ "$1" != / ] || return 0
    _oc_sensitive "$1" && return 0
    case "$(_oc_fold "$1")/" in
        /|/etc/*|/private/etc/*|/boot/*|/dev/*|/proc/*|/sys/*|/system/*|/library/*|/usr/*|/bin/*|/sbin/*|/var/lib/opscairn/*|/var/lib/opscairn-agent/*)
            return 0 ;;
    esac
    return 1
}

_oc_resolve() {
    _oc_path=$1
    _oc_follow=$2
    _oc_links=0
    while :; do
        case "$_oc_path" in
            /*) ;;
            *) _oc_path="$_oc_base/$_oc_path" ;;
        esac
        while [ "$_oc_path" != / ] && [ "${_oc_path%/}" != "$_oc_path" ]; do
            _oc_path=${_oc_path%/}
        done
        _oc_leaf=${_oc_path##*/}
        _oc_parent=${_oc_path%/*}
        [ -n "$_oc_parent" ] || _oc_parent=/
        cd -P "$_oc_parent" || _oc_deny shell_path_unresolved
        _oc_here=$(/bin/pwd -P) || _oc_deny shell_path_unresolved
        case "$_oc_leaf" in
            ''|.|..)
                cd -P "./${_oc_leaf:-.}" || _oc_deny shell_path_unresolved
                _oc_here=$(/bin/pwd -P) || _oc_deny shell_path_unresolved
                _oc_leaf=. ;;
        esac
        case "$_oc_here" in
            /) _oc_target="/$_oc_leaf" ;;
            *) _oc_target="$_oc_here/$_oc_leaf" ;;
        esac
        [ "$_oc_leaf" != . ] || _oc_target=$_oc_here
        if [ "$_oc_follow" = 1 ] && [ -L "./$_oc_leaf" ]; then
            _oc_links=$((_oc_links + 1))
            [ "$_oc_links" -le 40 ] || _oc_deny shell_path_unresolved
            _oc_link=$(readlink "./$_oc_leaf") || _oc_deny shell_path_unresolved
            case "$_oc_link" in
                /*) _oc_path=$_oc_link ;;
                *) _oc_path="$_oc_here/$_oc_link" ;;
            esac
            continue
        fi
        return 0
    done
}

_oc_read_check() {
    _oc_sensitive "$_oc_target" && _oc_deny protected_path
    [ -f "./$_oc_leaf" ] && [ ! -L "./$_oc_leaf" ] || _oc_deny shell_path_unresolved
    _oc_links_found=$(find "./$_oc_leaf" -prune -type f -links +1 -print) || _oc_deny shell_path_unresolved
    [ -z "$_oc_links_found" ] || _oc_deny shell_path_unresolved
}

_oc_write_check() {
    _oc_protected_write "$_oc_target" && _oc_deny protected_path
    if [ "$1" = true ]; then
        _oc_scope=$(_oc_fold "$_oc_target")
        case "$_oc_scope" in
            /|/tmp|/private/tmp|/var|/private/var|/var/tmp|/private/var/tmp|/home|/users|/root|/opt)
                _oc_deny shell_delete_scope ;;
        esac
        case "$(_oc_fold "$_oc_base")/" in
            "$_oc_scope/"*) _oc_deny shell_delete_scope ;;
        esac
        case "$(_oc_fold "$HOME")/" in
            "$_oc_scope/"*) _oc_deny shell_delete_scope ;;
        esac
        case "$(_oc_fold "$_oc_home")/" in
            "$_oc_scope/"*) _oc_deny shell_delete_scope ;;
        esac
        if [ -d "./$_oc_leaf" ] && [ ! -L "./$_oc_leaf" ]; then
            _oc_identity=$(_oc_file_identity "./$_oc_leaf") || _oc_deny shell_path_unresolved
            _oc_entries=$(find "./$_oc_leaf" -xdev -exec /bin/sh -p -c "$_oc_scan" opscairn "${_oc_identity%%:*}" '{}' +) || _oc_deny shell_path_unresolved
            [ -z "$_oc_entries" ] || _oc_deny protected_path
        fi
        return 0
    fi
    [ ! -L "./$_oc_leaf" ] || _oc_deny shell_path_changed
    if [ -e "./$_oc_leaf" ]; then
        [ -f "./$_oc_leaf" ] || [ -d "./$_oc_leaf" ] || _oc_deny shell_path_unresolved
        if [ -f "./$_oc_leaf" ]; then
            _oc_links_found=$(find "./$_oc_leaf" -prune -links +1 -print) || _oc_deny shell_path_unresolved
            [ -z "$_oc_links_found" ] || _oc_deny shell_path_unresolved
        fi
    fi
}

_oc_mkdir_path() {
    _oc_remaining=$1
    _oc_create=$2
    case "$_oc_remaining" in
        /*) cd / || _oc_deny shell_path_unresolved ;;
        *) cd -P "$_oc_base" || _oc_deny shell_path_unresolved ;;
    esac
    while [ -n "$_oc_remaining" ]; do
        _oc_part=${_oc_remaining%%/*}
        case "$_oc_remaining" in
            */*) _oc_remaining=${_oc_remaining#*/} ;;
            *) _oc_remaining= ;;
        esac
        [ -n "$_oc_part" ] || continue
        _oc_here=$(/bin/pwd -P) || _oc_deny shell_path_unresolved
        _oc_target="${_oc_here%/}/$_oc_part"
        _oc_protected_write "$_oc_target" && _oc_deny protected_path
        if [ -d "./$_oc_part" ]; then
            cd -P "./$_oc_part" || _oc_deny shell_path_unresolved
            _oc_here=$(/bin/pwd -P) || _oc_deny shell_path_unresolved
            _oc_protected_write "$_oc_here" && _oc_deny protected_path
        elif [ "$_oc_create" = 1 ]; then
            mkdir -- "./$_oc_part" || return $?
            cd -P "./$_oc_part" || _oc_deny shell_path_unresolved
            _oc_here=$(/bin/pwd -P) || _oc_deny shell_path_unresolved
            _oc_protected_write "$_oc_here" && _oc_deny protected_path
        else
            case "/$_oc_part/$_oc_remaining/" in
                */../*) _oc_deny shell_path_unresolved ;;
            esac
            _oc_virtual=$_oc_here
            _oc_tail="$_oc_part/$_oc_remaining"
            while [ -n "$_oc_tail" ]; do
                _oc_component=${_oc_tail%%/*}
                case "$_oc_tail" in
                    */*) _oc_tail=${_oc_tail#*/} ;;
                    *) _oc_tail= ;;
                esac
                [ -n "$_oc_component" ] || continue
                _oc_virtual="${_oc_virtual%/}/$_oc_component"
                _oc_protected_write "$_oc_virtual" && _oc_deny protected_path
            done
            return 0
        fi
    done
    return 0
}
`

const shellSensitiveGuard = `
_oc_fold() {
    printf '%s' "$1" | LC_ALL=C tr '[:upper:]' '[:lower:]'
}

_oc_sensitive() {
    _oc_sensitive_path=$(_oc_fold "$1")
    case "$_oc_sensitive_path/" in
        */.ssh/*|*/.aws/*|*/.codex/*|*/.agents/*|*/.git/*|*/.gnupg/*|*/.kube/*)
            return 0 ;;
        /proc/*|/sys/*|/dev/*|/etc/shadow/*|/etc/gshadow/*|/etc/ssh/*|/etc/ssl/private/*|/private/etc/shadow/*|/private/etc/ssh/*|/private/etc/ssl/private/*)
            return 0 ;;
    esac
    case "${_oc_sensitive_path##*/}" in
        .env|.env.*|config.yaml|agent-state.json|.netrc|.pgpass|.my.cnf|.bash_history|.zsh_history|id_rsa|id_ed25519|id_ecdsa|credentials|credentials.json|secrets|secrets.*|*.key|*.p12|*.pfx)
            return 0 ;;
    esac
    return 1
}
`

const shellIdentityGuard = `
_oc_file_identity() {
    case "$(uname -s)" in
        Darwin) stat -L -f '%d:%i' "$1" ;;
        Linux) stat -L -c '%d:%i' "$1" ;;
        *) return 1 ;;
    esac
}

_oc_stdin_identity() {
    case "$(uname -s)" in
        Darwin) stat -f '%d:%i' ;;
        Linux) stat -L -c '%d:%i' /dev/stdin ;;
        *) return 1 ;;
    esac
}
`

// compileHumanShellPlan is intentionally separate from the ordinary guard. It
// allows only an explicitly sealed existing target after a real human decision;
// it does not broaden the automatic capability or waive platform protection.
func compileHumanShellPlan(plan shellCommandPlan, cwd string, facts ShellReviewFacts) (string, bool) {
	if !humanShellTargetPlan(plan) || platformShellPosition(plan.Paths[0], cwd) {
		return "", false
	}
	var fingerprint string
	for _, fact := range facts.Targets {
		if fact.Path == plan.Paths[0] && shellFingerprint(fact.Fingerprint) {
			fingerprint = fact.Fingerprint
			break
		}
	}
	if fingerprint == "" {
		return "", false
	}
	var script strings.Builder
	script.WriteString(shellPathGuard + shellSensitiveGuard + shellIdentityGuard + shellHumanTargetGuard)
	script.WriteString("\n_oc_base=" + quoteShell(cwd) + "\ncd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n")
	follow := 1
	if plan.Delete {
		follow = 0
	}
	fmt.Fprintf(&script, "_oc_resolve %s %d || exit $?\n_oc_human_target_check\n", quoteShell(plan.Paths[0]), follow)
	script.WriteString("_oc_snapshot=$(_oc_target_fingerprint) || _oc_deny shell_path_changed\n")
	script.WriteString("[ \"${_oc_snapshot%% *}\" = " + quoteShell(fingerprint) + " ] || _oc_deny shell_path_changed\n")
	if plan.Delete {
		// Descendant platform state and mount crossings are still hard stops.
		// Ordinary secret files may be removed by the exact human decision;
		// their contents are never read or sent to either model.
		scan := shellSensitiveGuard + shellHumanTargetGuard + shellIdentityGuard + `
_oc_expected=$1
shift
for _oc_entry do
    _oc_platform_target "$_oc_entry" && { printf 'blocked\n'; exit 0; }
    if [ ! -L "$_oc_entry" ]; then
        _oc_identity=$(_oc_file_identity "$_oc_entry") || exit 1
        [ "${_oc_identity%%:*}" = "$_oc_expected" ] || { printf 'blocked\n'; exit 0; }
    fi
done
`
		script.WriteString("if [ -d \"./$_oc_leaf\" ]; then\n_oc_identity=$(_oc_file_identity \"./$_oc_leaf\") || _oc_deny shell_path_unresolved\n")
		script.WriteString("_oc_entries=$(find \"./$_oc_leaf\" -xdev -exec /bin/sh -p -c " + quoteShell(scan) + " opscairn \"${_oc_identity%%:*}\" '{}' +) || _oc_deny shell_path_unresolved\n")
		script.WriteString("[ -z \"$_oc_entries\" ] || _oc_deny protected_path\nfi\n")
	} else {
		script.WriteString("if [ -f \"./$_oc_leaf\" ]; then\n_oc_links_found=$(find \"./$_oc_leaf\" -prune -links +1 -print) || _oc_deny shell_path_unresolved\n[ -z \"$_oc_links_found\" ] || _oc_deny shell_path_unresolved\nfi\n")
	}
	// Recheck immediately before dispatch. This detects replacement; it is not
	// an OS sandbox against a hostile process running with equal privileges.
	script.WriteString("_oc_snapshot=$(_oc_target_fingerprint) || _oc_deny shell_path_changed\n")
	script.WriteString("[ \"${_oc_snapshot%% *}\" = " + quoteShell(fingerprint) + " ] || _oc_deny shell_path_changed\n")
	script.WriteString(plan.Name)
	writeShellArguments(&script, plan.Options)
	if plan.Name == "touch" {
		script.WriteString(" -h")
	}
	script.WriteString(" -- \"./$_oc_leaf\"\n")
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script.String()), true
}

// A creation marker belongs to the successful guarded execution itself. The
// runtime removes this private diagnostic before publishing a Tool Result and
// stores it as creation evidence; a later stat alone cannot establish ownership.
func compileShellCreationPlan(plan shellCommandPlan, cwd, fingerprint string) (string, bool) {
	if !shellTargetCreationPlan(plan) || !shellFingerprint(fingerprint) || protectedPosition(plan.Paths[0], cwd) {
		return "", false
	}
	var script strings.Builder
	script.WriteString(shellPathGuard + shellSensitiveGuard + shellIdentityGuard + shellHumanTargetGuard)
	script.WriteString("\nexec 3>&2\n_oc_base=" + quoteShell(cwd) + "\ncd -P \"$_oc_base\" || _oc_deny shell_path_unresolved\n")
	fmt.Fprintf(&script, "_oc_resolve %s 1 || exit $?\n", quoteShell(plan.Paths[0]))
	script.WriteString("_oc_protected_write \"$_oc_target\" && _oc_deny protected_path\n")
	script.WriteString("_oc_snapshot=$(_oc_creation_fingerprint) || _oc_deny shell_path_changed\n")
	script.WriteString("[ \"${_oc_snapshot%% *}\" = " + quoteShell(fingerprint) + " ] || _oc_deny shell_path_changed\n")
	if plan.Name == "touch" {
		script.WriteString("set -C\nexec 4>\"./$_oc_leaf\" || _oc_deny shell_path_changed\n")
	} else {
		script.WriteString("mkdir -- \"./$_oc_leaf\" || exit $?\nexec 4<\"./$_oc_leaf\" || _oc_deny shell_path_changed\n")
	}
	script.WriteString("_oc_created=$(_oc_stdin_identity <&4) || _oc_deny shell_path_changed\n")
	script.WriteString("[ ! -L \"./$_oc_leaf\" ] && [ \"$_oc_created\" = \"$(_oc_file_identity \"./$_oc_leaf\")\" ] || _oc_deny shell_path_changed\n")
	if plan.Name == "touch" {
		script.WriteString("touch")
		writeShellArguments(&script, plan.Options)
		script.WriteString(" -h -- \"./$_oc_leaf\" || exit $?\n")
	}
	script.WriteString("[ ! -L \"./$_oc_leaf\" ] && [ \"$_oc_created\" = \"$(_oc_file_identity \"./$_oc_leaf\")\" ] || _oc_deny shell_path_changed\n")
	script.WriteString("_oc_snapshot=$(_oc_target_fingerprint) || _oc_deny shell_path_changed\n")
	script.WriteString("printf '\\036opscairn-created-target:%s\\n' \"${_oc_snapshot%% *}\" >&3\n")
	return "ENV= BASH_ENV= LD_PRELOAD= LD_LIBRARY_PATH= DYLD_INSERT_LIBRARIES= DYLD_LIBRARY_PATH= /bin/sh -p -c " + quoteShell(script.String()), true
}
