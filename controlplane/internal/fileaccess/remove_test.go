package fileaccess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveTreeDoesNotFollowLinks(t *testing.T) {
	session, root, _ := localSession(t)
	outside := filepath.Join(root, "outside")
	tree := filepath.Join(root, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"directory-link": outside, "file-link": keep, "dangling": filepath.Join(root, "missing")} {
		if err := os.Symlink(target, filepath.Join(tree, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := session.RemoveTree(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatal("tree was not removed", err)
	}
	if body, err := os.ReadFile(keep); err != nil || string(body) != "keep" {
		t.Fatal("followed directory or file link", err)
	}
	for _, name := range []string{"/", "/C:", tree + "/..", "relative"} {
		if err := session.RemoveTree(name); !errors.Is(err, ErrInvalid) {
			t.Fatal("unsafe root accepted", name, err)
		}
	}
}

func TestRemoveTreePreflightAndCancellation(t *testing.T) {
	session, root, cancel := localSession(t)
	tree := filepath.Join(root, "tree")
	deep := filepath.Join(tree, strings.Repeat("a/", 65))
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(tree, "keep")
	if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := session.RemoveTree(tree); !errors.Is(err, ErrInvalid) {
		t.Fatal("depth limit was ignored", err)
	}
	if _, err := os.Stat(deep); err != nil {
		t.Fatal("preflight removed entries", err)
	}
	cancel()
	if err := session.RemoveTree(keep); err == nil {
		t.Fatal("canceled removal succeeded")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("canceled removal deleted file", err)
	}
}
