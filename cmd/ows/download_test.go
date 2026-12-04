package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAttachmentFileName(t *testing.T) {
	cases := map[string]string{
		"report.pdf":                  "report.pdf",
		"../../.claude/settings.json": "settings.json",
		"/etc/passwd":                 "passwd",
		`..\..\evil.exe`:              "evil.exe",
		"dir/":                        "dir",
		"..":                          "",
		".":                           "",
		"/":                           "",
		"":                            "",
		"  ":                          "",
		"a\x00b\nc.txt":               "abc.txt",
	}
	for in, want := range cases {
		if got := attachmentFileName(in); got != want {
			t.Errorf("attachmentFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCreateNewFileNeverOverwrites(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("report.pdf", []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := createNewFile("report.pdf", []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "report (1).pdf" {
		t.Fatalf("wrote %q, want %q", got, "report (1).pdf")
	}
	if b, _ := os.ReadFile("report.pdf"); string(b) != "original" {
		t.Fatalf("existing file was changed to %q", b)
	}
}

func TestCreateNewFileDoesNotFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	if err := os.Symlink(target, "notes.txt"); err != nil {
		t.Fatal(err)
	}
	got, err := createNewFile("notes.txt", []byte("attacker"))
	if err != nil {
		t.Fatal(err)
	}
	if got == "notes.txt" {
		t.Fatal("wrote through the symlink's name")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("symlink target was changed to %q", b)
	}
}
