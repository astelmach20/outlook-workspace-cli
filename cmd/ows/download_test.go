package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	if runtime.GOOS == "windows" {
		cases[`x\D:evil.exe`] = ""
		cases["NUL"] = ""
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

func TestCreateNewFileKeepsLongNamesUnderTheLimit(t *testing.T) {
	t.Chdir(t.TempDir())
	name := strings.Repeat("é", 125) + "a.pdf" // 255 bytes
	if len(name) != maxNameBytes {
		t.Fatalf("test name is %d bytes", len(name))
	}
	for i := 0; i < 3; i++ {
		got, err := createNewFile(name, []byte{byte(i)})
		if err != nil {
			t.Fatalf("download %d: %v", i+1, err)
		}
		if len(got) > maxNameBytes || !strings.HasSuffix(got, ".pdf") {
			t.Fatalf("download %d wrote %q (%d bytes)", i+1, got, len(got))
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("%d files, want 3", len(entries))
	}
}

func TestTruncateUTF8(t *testing.T) {
	if got := truncateUTF8("aé", 2); got != "a" {
		t.Fatalf("got %q, want %q", got, "a")
	}
	if got := truncateUTF8("abc", 5); got != "abc" {
		t.Fatalf("got %q", got)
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
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks not permitted: %v", err)
		}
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
