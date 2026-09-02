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
