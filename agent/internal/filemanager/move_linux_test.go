//go:build linux

package filemanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func TestMoveNoReplaceLinksDirectoriesAndVersion(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	for _, dir := range []string{source, target} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	manager := New()
	move := func(from, to string) error {
		t.Helper()
		attributes, err := manager.Handle(ctx, filemanagement.Request{Operation: "move_attributes", Path: from})
		if err != nil {
			return err
		}
		_, err = manager.Handle(ctx, filemanagement.Request{Operation: "move", Path: from, Destination: to, Version: attributes.Version})
		return err
	}
	name := filepath.Join(source, "file")
	destination := filepath.Join(target, "file")
	if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := move(name, destination); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote target", err)
	}
	if data, err := os.ReadFile(name); err != nil || string(data) != "original" {
		t.Fatal("source lost", err)
	}
	if err := move(name, filepath.Join(target, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source remains", err)
	}
	link := filepath.Join(source, "link")
	if err := os.Symlink("missing-target", link); err != nil {
		t.Fatal(err)
	}
	if err := move(link, filepath.Join(target, "link")); err != nil {
		t.Fatal(err)
	}
	if value, err := os.Readlink(filepath.Join(target, "link")); err != nil || value != "missing-target" {
		t.Fatal("followed link", value, err)
	}
	directory := filepath.Join(source, "directory")
	if err := os.MkdirAll(filepath.Join(directory, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(directory, "child"), alias); err != nil {
		t.Fatal(err)
	}
	if err := move(directory, filepath.Join(alias, "nested")); err == nil {
		t.Fatal("accepted alias into own descendant")
	}
	if err := move(directory, filepath.Join(target, "directory")); err != nil {
		t.Fatal(err)
	}
	attributes, err := manager.Handle(ctx, filemanagement.Request{Operation: "move_attributes", Path: destination})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Handle(ctx, filemanagement.Request{Operation: "move", Path: destination, Destination: filepath.Join(source, "stale"), Version: attributes.Version}); !errors.Is(err, errChanged) {
		t.Fatal("accepted stale version", err)
	}
	if err := move(destination, destination); err == nil {
		t.Fatal("accepted same path")
	}
}
