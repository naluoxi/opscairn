package operation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFindPrintfOptionIsNotAnAttachedDatabasePassword(t *testing.T) {
	const search = `/usr/bin/find /data /srv -maxdepth 3 \( -iname '*mariadb*' -o -name '*redis*' \) -printf '%p\n'`
	request := ExecutionRequest{Command: search}
	input := ReviewInput{Action: "execute_shell", Request: request}
	if executionContainsSecret(request) || !safeReviewInput(input) || input.Request.Command != search {
		t.Fatal("a literal find output option must allow review of the original request")
	}
	encoded, _ := json.Marshal(map[string]string{"stdout": search})
	if _, redacted := redactExecutionData(encoded); !redacted {
		t.Fatal("a command-specific inspection exception was applied to arbitrary output")
	}
	for _, command := range []string{
		search + "; mysql -pfixture-value",
		search + " # mariadb -pfixture-value",
		`find /data -name '*mysql*' -printf 'password=fixture-value'`,
		`find /data -name 'mariadb -pfixture-value' -printf '%p\n'`,
		`find /data -name mysql -exec mariadb -printf {} +`,
		`find /data -name mysql -name -printf -print`,
		`/tmp/find /data -name mysql -printf '%p\n'`,
		`echo 'find /data -name mysql -printf %p'`,
	} {
		request.Command = command
		if !executionContainsSecret(request) || safeReviewInput(ReviewInput{Action: "execute_shell", Request: request}) {
			t.Errorf("a recognized credential pattern outside the find option was exempted: %q", command)
		}
	}
}

func TestPrivatePrintfMaterialAllowsRuntimeCredentialFields(t *testing.T) {
	for _, command := range []string{
		`printf 'user=opscairn_qa_admin host=192.168.0.%% secret=%s\n' "$OPSCAIRN_GENERATED_SECRET" >&3`,
		`/usr/bin/printf -- 'password=%s\n' "${escaped}" >&3`,
		`/bin/printf 'secret=%s token=%s\n' "$first" "${second}" >&3`,
		`printf 'Password: %s\n' "$OPSCAIRN_GENERATED_SECRET" >&3`,
		`printf 'secret=%s\n' "$first" >&3; printf 'PW=%s\n' "$second" >&3`,
		`printf 'secret=%s\nLogin: mariadb -h example -u app -p\n' "$OPSCAIRN_GENERATED_SECRET" >&3`,
		`printf -- 'Login: mysql -p' >&3`,
		`printf '{"user":"service", "password": "%s"}\n' "$OPSCAIRN_GENERATED_SECRET" >&3`,
	} {
		t.Run(command, func(t *testing.T) {
			input := ReviewInput{Action: "execute_shell", Request: ExecutionRequest{PrivateOutput: true, Command: command}}
			if !privateShellTemplateSafe(command) || !safeReviewInput(input) {
				t.Fatal("a public format placeholder was mistaken for supplied credential material")
			}
			if input.Request.Command != command {
				t.Fatal("material inspection rewrote the request sent for review or execution")
			}
		})
	}
}

func TestPrivatePrintfMaterialRetainsKnownLiteralCredentials(t *testing.T) {
	for _, command := range []string{
		`printf 'secret=hardcoded %s' "$VAR" >&3`,
		`printf 'secret=%s secret=hardcoded\n' "$VAR" >&3`,
		`printf 'secret=%s' literal "$VAR" >&3`,
		`printf 'secret=%s' "${VAR:-literal}" >&3`,
		`printf 'secret=%s' "$(generate-value)" >&3`,
		`PW='literal-password' printf 'secret=%s\n' "$VAR" >&3`,
		`program --password='literal-password'; printf 'secret=%s\n' "$VAR" >&3`,
		`program <<SQL
CREATE USER example IDENTIFIED BY 'literal-password';
SQL
printf 'secret=%s\n' "$VAR" >&3`,
		`printf 'secret=%s\n' "$VAR" >&3
# PW='literal-password'`,
		`printf 'mariadb -pfixture-value\n' >&3`,
		`printf 'mariadb -p\\n' >&3`,
		`printf 'mariadb -p\n' >&3; mariadb -pfixture-value`,
		`printf 'mariadb -p\n' >&3 # mysql -pfixture-value`,
		`printf 'mariadb -p\n%s' 'MYSQL_PWD=fixture-value' >&3`,
		`printf 'mariadb -p\n' >&3; printf '%s' 'mariadb -pfixture-value' >&3`,
		`echo 'mariadb -p\n'`,
		`printf '{"password":"%s","token":"fixture-value"}\n' "$VAR" >&3`,
		`printf '{"password":"%s","password":"fixture-value"}\n' "$VAR" >&3`,
		`printf '{"password":"%s-suffix"}\n' "$VAR" >&3`,
		`printf '{"password":"%s"}\n' fixture-value >&3`,
		`printf '{"password":"%s"}\n' "${VAR:-fixture-value}" >&3`,
		`printf '{"password":"%s"}\n' >&3`,
		`echo '{"password":"%s"}' "$VAR" >&3`,
	} {
		t.Run(command, func(t *testing.T) {
			input := ReviewInput{Action: "execute_shell", Request: ExecutionRequest{PrivateOutput: true, Command: command}}
			if privateShellTemplateSafe(command) || safeReviewInput(input) {
				t.Fatal("format normalization removed identified literal material or an unverified value argument")
			}
		})
	}
}

func TestPrivatePrintfMaterialOnlyNormalizesTheActualFormatWord(t *testing.T) {
	command := `printf 'host=192.168.0.%% secret=%s\n' "$VAR" >&3; printf 'secret=hardcoded %s' "$VAR" >&3`
	material := shellCredentialMaterial(command, true)
	if !strings.Contains(material, "host=192.168.0.%%") || !strings.Contains(material, "secret=hardcoded %s") || !strings.Contains(material, `"$VAR" >&3`) {
		t.Fatal("normalization removed non-placeholder format data or other command arguments")
	}
	for _, command := range []string{
		`echo 'secret=%s\n' "$VAR"`,
		`/opt/custom/printf 'secret=%s\n' "$VAR"`,
		`printf -- 'secret=%s\n'`,
		`printf 'secret=%s\n' literal "$VAR"`,
	} {
		if material := shellCredentialMaterial(command, true); material != command {
			t.Errorf("non-printf data or non-variable values received a format exemption: %q", command)
		}
	}
}
