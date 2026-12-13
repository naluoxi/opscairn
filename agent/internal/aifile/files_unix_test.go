//go:build linux || darwin

package aifile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/execution"
	"golang.org/x/sys/unix"
)

func writeFile(t *testing.T, filename, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filename, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	clearFixtureXattrs(t, filename)
}

// A plain-file positive test explicitly constructs a file without xattrs.
// Darwin adds provenance to files created by this test process automatically;
// production edits must reject an existing attribute, never silently drop it.
func clearFixtureXattrs(t *testing.T, filename string) {
	t.Helper()
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buffer := make([]byte, 16*1024)
	count, err := unix.Flistxattr(int(file.Fd()), buffer)
	if err != nil {
		t.Skipf("cannot construct a plain metadata fixture: %v", err)
	}
	for _, name := range strings.Split(string(buffer[:count]), "\x00") {
		if name != "" {
			if err := unix.Fremovexattr(int(file.Fd()), name); err != nil {
				t.Skipf("cannot remove generated metadata from test fixture: %v", err)
			}
		}
	}
}

func requirePlainEditMetadata(t *testing.T, filename string) {
	t.Helper()
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := supportedEditMetadata(int(file.Fd())); err != nil {
		t.Skipf("this OS supplies file metadata outside the first edit capability: %s", ErrorCode(err))
	}
}

func mustRead(t *testing.T, filename string) *execution.FileSnapshot {
	t.Helper()
	snapshot, err := Read(filename)
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	return snapshot
}

func requireCode(t *testing.T, err error, want string) {
	t.Helper()
	if got := ErrorCode(err); got != want {
		t.Fatalf("error code %q, want %q (error %v)", got, want, err)
	}
}

func TestEditReplacesBoundFileAndPreservesMetadata(t *testing.T) {
	directory := t.TempDir()
	filename := filepath.Join(directory, "server.cnf")
	writeFile(t, filename, "[mysqld]\nbind-address = 127.0.0.1\n", 0640)
	before := mustRead(t, filename)
	requirePlainEditMetadata(t, filename)
	content := "[mysqld]\nbind-address = 192.0.2.10\n"
	after, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if after.Content != content || after.Hash == before.Hash || after.Identity == before.Identity || !after.Exists {
		t.Fatalf("replacement did not produce a new, complete snapshot: %+v", after)
	}
	if after.Mode != before.Mode || after.UID != before.UID || after.GID != before.GID {
		t.Fatalf("replacement changed existing ownership or permissions: before=%+v after=%+v", before, after)
	}
	actual := mustRead(t, filename)
	if *actual != *after {
		t.Fatal("returned snapshot does not match the actual replacement")
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != "server.cnf" {
		t.Fatalf("staging file was left behind: %v %v", entries, err)
	}
	_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: content})
	requireCode(t, err, "file_snapshot_changed")
}

func TestCreateConsumesAbsenceSnapshotWithoutClobbering(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "new.cnf")
	before := mustRead(t, filename)
	if before.Exists || before.Identity != "" || before.Content != "" {
		t.Fatalf("missing leaf was not recorded as absence: %+v", before)
	}
	after, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3306\n"})
	if err != nil || after == nil || !after.Exists || after.Mode != 0644 || after.Content != "port = 3306\n" {
		t.Fatalf("creation did not publish the intended regular file: %+v %v", after, err)
	}
	_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_snapshot_changed")
	if got := mustRead(t, filename).Content; got != "port = 3306\n" {
		t.Fatal("stale absence snapshot clobbered a newly created file")
	}
}

func TestUnchangedEditDoesNotReplaceFile(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "unchanged.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	before := mustRead(t, filename)
	requirePlainEditMetadata(t, filename)
	after, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: before.Content})
	if err != nil || *before != *after {
		t.Fatalf("no-op edit replaced or changed the file: %+v %v", after, err)
	}
}

func TestEditDetectsSameSizeContentChangeWithRestoredTime(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "settings.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	info, err := os.Stat(filename)
	if err != nil {
		t.Fatal(err)
	}
	before := mustRead(t, filename)
	writeFile(t, filename, "port = 3307\n", 0600)
	if err := os.Chtimes(filename, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3308\n"})
	requireCode(t, err, "file_snapshot_changed")
	if got := mustRead(t, filename).Content; got != "port = 3307\n" {
		t.Fatal("stale edit overwrote external changes")
	}
}

func TestEditDetectsSameContentReplacementAndMetadataChanges(t *testing.T) {
	for _, change := range []string{"replacement", "mode", "parent"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			directory := filepath.Join(root, "settings")
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			filename := filepath.Join(directory, "service.cnf")
			writeFile(t, filename, "port = 3306\n", 0600)
			before := mustRead(t, filename)
			switch change {
			case "replacement":
				replacement := filepath.Join(directory, "replacement")
				writeFile(t, replacement, before.Content, 0600)
				if err := os.Rename(replacement, filename); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(filename, 0644); err != nil {
					t.Fatal(err)
				}
			case "parent":
				if err := os.Rename(directory, filepath.Join(root, "original")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(directory, 0700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filename, before.Content, 0600)
			}
			_, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
			requireCode(t, err, "file_snapshot_changed")
			if got := mustRead(t, filename).Content; got != before.Content {
				t.Fatal("changed target was overwritten")
			}
		})
	}
}

func TestReadAndEditRejectLinksAndSpecialFiles(t *testing.T) {
	directory := t.TempDir()
	filename := filepath.Join(directory, "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	before := mustRead(t, filename)
	symlink := filepath.Join(directory, "linked.cnf")
	if err := os.Symlink(filename, symlink); err != nil {
		t.Fatal(err)
	}
	_, err := Read(symlink)
	requireCode(t, err, "file_link_unsupported")
	hardlink := filepath.Join(directory, "hardlink.cnf")
	if err := os.Link(filename, hardlink); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{filename, hardlink} {
		_, err := Read(candidate)
		requireCode(t, err, "file_link_unsupported")
	}
	_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_link_unsupported")
	fifo := filepath.Join(directory, "pipe.cnf")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = Read(fifo)
	requireCode(t, err, "file_type_unsupported")
	if time.Since(started) > time.Second {
		t.Fatal("opening a nonregular input blocked")
	}
	_, err = Read(directory)
	requireCode(t, err, "file_type_unsupported")
}

func TestPhysicalParentIsBoundAndCannotAliasProtectedFiles(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "physical")
	if err := os.Mkdir(physical, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(alias, "service.cnf")
	writeFile(t, filepath.Join(physical, "service.cnf"), "port = 3306\n", 0600)
	before := mustRead(t, filename)
	resolved, err := filepath.EvalSymlinks(physical)
	if err != nil || before.ParentPath != resolved {
		t.Fatal("snapshot did not bind the physical parent")
	}
	other := filepath.Join(root, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(other, "service.cnf"), before.Content, 0600)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatal(err)
	}
	_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_snapshot_changed")
	secretDirectory := filepath.Join(root, ".ssh")
	if err := os.Mkdir(secretDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(secretDirectory, "ordinary-name"), "private data", 0600)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDirectory, alias); err != nil {
		t.Fatal(err)
	}
	_, err = Read(filepath.Join(alias, "ordinary-name"))
	requireCode(t, err, "protected_path")
}

func TestApplicationConfigRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{".env.example", "\ufeffrequire_password=false\r\nDB_PASSWORD=${DB_PASSWORD}\r\nPASSWORD=fixture\r\n"},
		{".env", "TOKEN=example\n"},
		{"service.yaml", "password: null\nurl: postgres://user:fixture@localhost/app\n"},
		{"credentials.json", `{"nested":{"api_token":"fixture"}}`},
		{"secrets.conf", "Authorization: Bearer fixture-value"},
		{"client.key", "fixture data"},
		{"init.sql", "CREATE USER 'sample' IDENTIFIED BY 'fixture'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), tc.name)
			writeFile(t, filename, tc.content, 0600)
			before := mustRead(t, filename)
			if before.Content != tc.content {
				t.Fatal("read changed application data")
			}
			requirePlainEditMetadata(t, filename)
			for _, value := range []string{tc.content + "\n", tc.content} {
				after, err := Edit(execution.FileRequest{Path: filename, Expected: before, Content: value})
				if err != nil || after.Content != value || mustRead(t, filename).Content != value {
					t.Fatal("edit did not preserve exact content", err)
				}
				before = after
			}
		})
	}
}

func TestReadAndEditRejectUnsupportedContentWithoutChangingFile(t *testing.T) {
	cases := []struct {
		name    string
		content string
		code    string
	}{
		{"large", strings.Repeat("x", execution.MaxFileBytes+1), "file_size_limit"},
		{"nul", "value\x00hidden", "file_encoding_unsupported"},
		{"encoding", string([]byte{0xff}), "file_encoding_unsupported"},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "service.cnf")
			writeFile(t, filename, item.content, 0600)
			snapshot, err := Read(filename)
			requireCode(t, err, item.code)
			if snapshot != nil {
				t.Fatal("rejected contents escaped through a partial snapshot")
			}
			writeFile(t, filename, "port = 3306\n", 0600)
			before := mustRead(t, filename)
			_, err = Edit(execution.FileRequest{Path: filename, Expected: before, Content: item.content})
			requireCode(t, err, item.code)
			if after := mustRead(t, filename); *after != *before {
				t.Fatal("rejected edit changed the original file")
			}
		})
	}
}

func TestAgentIdentityFilesStayProtected(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "custom.json")
	original := os.Args
	t.Cleanup(func() { os.Args = original })
	os.Args = []string{original[0], "-state", state}
	for _, name := range []string{"custom.json", "custom-client-cert.pem", "custom-client-key.pem", "custom-ca.pem"} {
		filename := filepath.Join(root, name)
		_, err := Read(filename)
		requireCode(t, err, "protected_path")
		_, err = Edit(execution.FileRequest{Path: filename, Expected: &execution.FileSnapshot{Path: filename}, Content: "fixture"})
		requireCode(t, err, "protected_path")
	}
}

func TestPathAndSnapshotValidation(t *testing.T) {
	for _, filename := range []string{"", "relative.cnf", "/", "/tmp/../etc/file", "/tmp/\x00file", "/" + strings.Repeat("x", execution.MaxFilePathBytes)} {
		_, err := Read(filename)
		requireCode(t, err, "file_path_invalid")
	}
	for _, filename := range []string{
		"/etc/shadow", "/proc/self/environ", "/var/lib/opscairn/identity", "/root/.ssh/authorized_keys",
		"/tmp/.agents/instructions", "/var/lib/opscairn-private/value",
		"/etc/systemd/system/opscairn-agent.service", "/etc/systemd/system/opscairn.service.d/override.conf",
	} {
		_, err := Read(filename)
		requireCode(t, err, "protected_path")
	}
	if err := validatePath("/etc/mysql/mariadb.conf.d/50-server.cnf"); err != nil {
		t.Fatalf("ordinary application configuration acquired a template restriction: %v", err)
	}
	if err := validatePath("/etc/ordinary-application/config.yaml"); err != nil {
		t.Fatalf("an application filename was treated as platform runtime state: %v", err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePath(executable); ErrorCode(err) != "protected_path" {
		t.Fatal("the actual running Agent executable lost platform self-protection")
	}
	if err := validateContent("[mysqld]\n# password = example\npassword =\nport = 3306\nmax_tokens = 2048\ntokenizer = default\n"); err != nil {
		t.Fatalf("comments or empty settings were treated as actual secrets: %v", err)
	}
	filename := filepath.Join(t.TempDir(), "service.cnf")
	writeFile(t, filename, "port = 3306\n", 0600)
	before := mustRead(t, filename)
	_, err = Edit(execution.FileRequest{Path: filename, Content: "port = 3307\n"})
	requireCode(t, err, "file_snapshot_required")
	_, err = Edit(execution.FileRequest{Path: filename + "-other", Expected: before, Content: "port = 3307\n"})
	requireCode(t, err, "file_snapshot_required")
	forged := *before
	forged.Hash = strings.Repeat("0", 64)
	_, err = Edit(execution.FileRequest{Path: filename, Expected: &forged, Content: "port = 3307\n"})
	requireCode(t, err, "file_snapshot_changed")
}

func TestErrorCodeExcludesPrivateOSDetails(t *testing.T) {
	if ErrorCode(nil) != "" || ErrorCode(fmt.Errorf("internal: %w", failure("file_snapshot_changed"))) != "file_snapshot_changed" {
		t.Fatal("stable file error codes were not retained")
	}
	err := &os.PathError{Op: "open", Path: "private-credential", Err: syscall.EACCES}
	if code := ErrorCode(err); code != "file_access_failed" || strings.Contains(code, "private-credential") {
		t.Fatal("OS error details escaped the stable error code")
	}
	if errors.Is(failure("file_outcome_unknown"), err) {
		t.Fatal("unrelated system errors became retry signals")
	}
}
