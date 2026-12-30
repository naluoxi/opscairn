package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"testing"
	"testing/fstest"

	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func TestLibraryUpgrade(t *testing.T) {
	db, _ := ciMigrationDB(t)
	ctx := context.Background()
	all, err := loadMigrations(os.DirFS("../.."), t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, m := range all {
		if m.version < 26 {
			old["migrations/"+m.name+".sql"] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	ciMigrate(t, db, old)
	ciMustExec(t, db, `INSERT INTO users(id,username,nickname,password_hash) VALUES(1,'owner','owner','fixture');
 INSERT INTO ai_models(id,name,protocol,base_url,model,system_prompt,max_output_tokens,cache_mode,encrypted_key) VALUES(1,'fixture','responses','fixture','fixture','',1024,'default','fixture');
 INSERT INTO ai_conversations(id,user_id,model_id,model_version,title) VALUES(2,1,1,1,'test');
 INSERT INTO ai_turns(id,conversation_id,user_id,input,status) VALUES(3,2,1,'','completed')`)
	vault, _ := credential.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	root := t.TempDir()
	lib := ailibrary.New(db, nil, vault, root)
	opt := MigrateOptions{MigrateLibrary: lib.Migrate}
	data := bytes.Repeat([]byte("test legacy content"), 90000)
	if _, err = db.Exec("INSERT INTO ai_images VALUES(4,3,'image/png',$1)", vault.Seal("ai-image:4", data)); err != nil {
		t.Fatal(err)
	}
	ciMustExec(t, db, "INSERT INTO ai_workspace_files VALUES(5,2,'test.bin',1,'corrupt')")
	if _, err = db.Exec("INSERT INTO ai_tool_calls(id,turn_id,call_id,name,status,encrypted_arguments,encrypted_result) VALUES(6,3,'export','workspace_export','completed','fixture',$1)", vault.Seal("ai-tool-result:6", []byte(`{"attachment":{"id":"5","name":"test.bin"}}`))); err != nil {
		t.Fatal(err)
	}
	files := os.DirFS("../..")
	if _, err = Migrate(ctx, db, files, opt); err == nil {
		t.Fatal("dropped unreadable legacy data")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("rollback left ciphertext", err)
	}
	ciCount(t, db, "SELECT count(*) FROM ai_images", 1)
	ciCount(t, db, "SELECT count(*) FROM ai_workspace_files", 1)
	if _, err = db.Exec("UPDATE ai_workspace_files SET encrypted_data=$1,size_bytes=$2", vault.Seal("ai-workspace-file:5", data), len(data)); err != nil {
		t.Fatal(err)
	}
	if _, err = Migrate(ctx, db, files, opt); err != nil {
		t.Fatal(err)
	}
	if again, err := Migrate(ctx, db, files, opt); err != nil || len(again.Applied) > 0 {
		t.Fatal("not idempotent", err)
	}
	ciCount(t, db, "SELECT count(*) FROM ai_library_files", 2)
	ciCount(t, db, "SELECT count(*) FROM information_schema.tables WHERE table_name IN ('ai_images','ai_workspace_files')", 0)
	ciCount(t, db, "SELECT count(*) FROM ai_library_refs WHERE turn_id=3", 2)
	if err = lib.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 2 {
		t.Fatal("incomplete recovery", err)
	}
	for _, id := range []idgen.ID{4, 5} {
		f, body, err := lib.Open(ctx, 1, 2, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(body)
		body.Close()
		if err != nil || !bytes.Equal(raw, data) || f.ID != id {
			t.Fatal(fmt.Sprint("content mismatch ", id, err))
		}
	}
}
