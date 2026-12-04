package spaceowner

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	smb2 "github.com/hirochachacha/go-smb2/v2"
)

func TestPersonalFileVersionBindsFileAndChange(t *testing.T) {
	stat := smb2.FileStat{FileId: 1, CreationTime: time.Unix(12, 0), ChangeTime: time.Unix(12, 0), LastWriteTime: time.Unix(12, 0), EndOfFile: 5}
	baseline := entryFor("report", &stat).Version
	if baseline == "" {
		t.Fatal("missing file identity")
	}
	for _, change := range []func(*smb2.FileStat){
		func(s *smb2.FileStat) { s.FileId++ }, func(s *smb2.FileStat) { s.ChangeTime = s.ChangeTime.Add(time.Second) }, func(s *smb2.FileStat) { s.CreationTime = s.CreationTime.Add(time.Second) },
	} {
		changed := stat
		change(&changed)
		if entryFor("report", &changed).Version == baseline {
			t.Fatal("changed file retained version")
		}
	}
	stat.FileId = 0
	if entryFor("report", &stat).Version != "" {
		t.Fatal("missing SMB identity accepted")
	}
	stream := download{reader: io.NopCloser(strings.NewReader("demo")), remaining: 4, verify: func() error { return ErrConflict }}
	buf := make([]byte, 4)
	if n, err := stream.Read(buf); n != 0 || !errors.Is(err, ErrConflict) {
		t.Fatal("released final chunk of changed version", n, err)
	}
}
