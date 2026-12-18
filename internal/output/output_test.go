package output

import (
	"bytes"
	"testing"
)

func TestMessageTable(t *testing.T) {
	value := map[string]any{"value": []any{map[string]any{
		"id": "abc", "subject": "Hello", "isRead": false, "receivedDateTime": "2026-01-01",
		"from": map[string]any{"emailAddress": map[string]any{"name": "Ada"}},
	}}}
	var output bytes.Buffer
	if err := Write(&output, value, "table"); err != nil {
		t.Fatal(err)
	}
	if got, want := output.String(), "2026-01-01\tUNREAD\tAda\tHello\tabc\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDriveTableAndQuota(t *testing.T) {
	items := map[string]any{"value": []any{
		map[string]any{"id": "d1", "name": "Desktop", "folder": map[string]any{}, "size": 2048.0, "lastModifiedDateTime": "2026-05-09T00:00:00Z"},
		map[string]any{"id": "f1", "name": "jdk.zip", "file": map[string]any{}, "size": 1048576.0, "lastModifiedDateTime": "2026-05-09T00:00:00Z", "parentReference": map[string]any{"path": "/drive/root:/My%20Desktop"}},
	}}
	var buf bytes.Buffer
	if err := Write(&buf, items, "table"); err != nil {
		t.Fatal(err)
	}
	want := "DIR\t2.0 KB\t2026-05-09T00:00:00Z\tDesktop\td1\nFILE\t1.0 MB\t2026-05-09T00:00:00Z\tMy Desktop/jdk.zip\tf1\n"
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}

	quota := map[string]any{"quota": map[string]any{
		"used": 2147483648.0, "total": 5368709120.0, "remaining": 3221225472.0, "deleted": 0.0, "state": "normal",
	}}
	buf.Reset()
	if err := Write(&buf, quota, "table"); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "2.0 GB\t5.0 GB\t40.0%\tremaining=3.0 GB\tdeleted=0 B\tstate=normal\n" {
		t.Fatalf("quota table = %q", got)
	}

	single := map[string]any{"id": "f2", "name": "report.pdf", "file": map[string]any{}, "size": 512.0, "lastModifiedDateTime": "2026-05-09T00:00:00Z", "parentReference": map[string]any{"path": "/drive/root:/My%20Docs"}}
	buf.Reset()
	if err := Write(&buf, single, "table"); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "FILE\t512 B\t2026-05-09T00:00:00Z\tMy Docs/report.pdf\tf2\n" {
		t.Fatalf("single item table = %q", got)
	}

	// Ensure Outlook attachments (which have name+size but no drive facets) are not misclassified as OneDrive files.
	attachment := map[string]any{"value": []any{map[string]any{"id": "att1", "name": "invoice.pdf", "size": 1024.0}}}
	buf.Reset()
	if err := Write(&buf, attachment, "table"); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got == "FILE\t1.0 KB\t\tinvoice.pdf\tatt1\n" {
		t.Fatalf("attachment was misclassified as OneDrive file: %q", got)
	}
}
