package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/astelmach20/outlook-workspace-cli/internal/graph"
)

type staticToken string

func (s staticToken) AccessToken(context.Context) (string, error) { return string(s), nil }

func newTestApp(t *testing.T, handler http.HandlerFunc) (*app, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := graph.New(staticToken("test-token"))
	client.BaseURL = server.URL
	client.HTTP = server.Client()
	return &app{
		out:    &bytes.Buffer{},
		errOut: &bytes.Buffer{},
		in:     strings.NewReader(""),
		graph:  client,
		format: "json",
	}, server
}

func TestDriveEndpointsAndEncoding(t *testing.T) {
	got, err := driveChildrenEndpoint("", "")
	if err != nil || got != "/me/drive/root/children" {
		t.Fatalf("root children = %q, %v", got, err)
	}
	got, err = driveChildrenEndpoint("", "/Documents/My Folder/a#b/")
	if err != nil || got != "/me/drive/root:/Documents/My%20Folder/a%23b:/children" {
		t.Fatalf("path children = %q, %v", got, err)
	}
	got, err = driveChildrenEndpoint("item-123", "")
	if err != nil || got != "/me/drive/items/item-123/children" {
		t.Fatalf("id children = %q, %v", got, err)
	}
	if _, err := driveChildrenEndpoint("id", "path"); err == nil {
		t.Fatal("expected error when both item-id and path are given")
	}
	got, err = driveItemEndpoint("", "Documents/report final.pdf", "", true)
	if err != nil || got != "/me/drive/root:/Documents/report%20final.pdf" {
		t.Fatalf("item endpoint = %q, %v", got, err)
	}
	got, err = driveItemEndpoint("", "Documents/report final.pdf", "/content", true)
	if err != nil || got != "/me/drive/root:/Documents/report%20final.pdf:/content" {
		t.Fatalf("content endpoint = %q, %v", got, err)
	}
	if _, err := driveItemEndpoint("", "", "", true); err == nil {
		t.Fatal("expected error when target is required and omitted")
	}
	if _, err := driveItemEndpoint("", "Documents/../secret.txt", "", true); err == nil {
		t.Fatal("expected error for parent-directory '..' segment")
	}
	if _, err := driveChildrenEndpoint("", "../etc"); err == nil {
		t.Fatal("expected error for '..' in children path")
	}
}

func TestDriveQuotaAndList(t *testing.T) {
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/me/drive":
			json.NewEncoder(w).Encode(map[string]any{
				"id":        "drv1",
				"driveType": "personal",
				"quota":     map[string]any{"total": 5368709120, "used": 2147483648, "remaining": 3221225472, "deleted": 0, "state": "normal"},
			})
		case "/me/drive/root:/Documents/My Folder:/children":
			if got := r.URL.Query().Get("$orderby"); got != "size desc" {
				t.Errorf("$orderby = %q", got)
			}
			json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"id": "f1", "name": "notes.txt", "size": 128}}})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})

	qRaw, err := a.driveCommand([]string{"quota"})
	if err != nil {
		t.Fatal(err)
	}
	q := qRaw.(map[string]any)
	if q["driveType"] != "personal" {
		t.Fatalf("quota = %#v", q)
	}

	listRaw, err := a.driveCommand([]string{"list", "--path", "Documents/My Folder", "--order-by", "size desc"})
	if err != nil {
		t.Fatal(err)
	}
	items := listRaw.(map[string]any)["value"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
}

func TestDriveLargestRootDeltaReconstructsPathsAndDeduplicates(t *testing.T) {
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me/drive/root/delta" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		// Realistic Graph delta response: omits parentReference.path, includes root facet,
		// duplicate item updates (last wins), and a later deletion entry.
		json.NewEncoder(w).Encode(map[string]any{
			"value": []any{
				map[string]any{"id": "root-id", "name": "root", "folder": map[string]any{}, "root": map[string]any{}},
				map[string]any{"id": "dir-desktop", "name": "Desktop", "folder": map[string]any{}, "parentReference": map[string]any{"id": "root-id"}},
				map[string]any{"id": "dir-proj", "name": "proj", "folder": map[string]any{}, "parentReference": map[string]any{"id": "dir-desktop"}},
				map[string]any{"id": "dir-docs", "name": "Documents", "folder": map[string]any{}, "parentReference": map[string]any{"id": "root-id"}},
				map[string]any{"id": "f1", "name": "small.txt", "file": map[string]any{}, "size": 100, "parentReference": map[string]any{"id": "dir-docs"}},
				// Appears twice: first 200 MB, then updated to 10 MB (last wins).
				map[string]any{"id": "f2", "name": "big.zip", "file": map[string]any{}, "size": 200 * 1024 * 1024, "parentReference": map[string]any{"id": "dir-proj"}},
				map[string]any{"id": "f2", "name": "big.zip", "file": map[string]any{}, "size": 10 * 1024 * 1024, "parentReference": map[string]any{"id": "dir-proj"}},
				// Appears as 500 MB then later deleted (must be excluded).
				map[string]any{"id": "f-del", "name": "gone.bin", "file": map[string]any{}, "size": 500 * 1024 * 1024, "parentReference": map[string]any{"id": "dir-docs"}},
				map[string]any{"id": "f-del", "name": "gone.bin", "deleted": map[string]any{"state": "deleted"}},
				map[string]any{"id": "f3", "name": "med.bin", "file": map[string]any{}, "size": 50 * 1024 * 1024, "parentReference": map[string]any{"id": "dir-docs"}},
			},
		})
	})

	resRaw, err := a.driveCommand([]string{"+largest", "--limit", "5", "--min-mb", "1"})
	if err != nil {
		t.Fatal(err)
	}
	res := resRaw.(map[string]any)
	if res["scanned_files"] != 3 {
		t.Fatalf("scanned_files = %v, want 3", res["scanned_files"])
	}
	wantBytes := int64(100 + 10*1024*1024 + 50*1024*1024)
	if res["scanned_bytes"] != wantBytes {
		t.Fatalf("scanned_bytes = %v, want %d", res["scanned_bytes"], wantBytes)
	}
	vals := res["value"].([]any)
	if len(vals) != 2 {
		t.Fatalf("len(value) = %d, want 2", len(vals))
	}
	first := vals[0].(map[string]any)
	second := vals[1].(map[string]any)
	if first["path"] != "Documents/med.bin" || second["path"] != "Desktop/proj/big.zip" {
		t.Fatalf("unexpected order/paths: %#v, %#v", first, second)
	}
}

func TestDriveDownloadFailurePreservesExistingFile(t *testing.T) {
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	tmp := t.TempDir()
	existing := filepath.Join(tmp, "keep.txt")
	if err := os.WriteFile(existing, []byte("precious data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.driveCommand([]string{"+download", "--path", "missing.txt", "--output", existing}); err == nil {
		t.Fatal("expected download error for 404")
	}
	got, err := os.ReadFile(existing)
	if err != nil || string(got) != "precious data" {
		t.Fatalf("existing file was damaged: content=%q err=%v", string(got), err)
	}
}

func TestDriveDeleteRejectsAmbiguousPermanentTarget(t *testing.T) {
	called := false
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	if _, err := a.driveCommand([]string{"+delete", "--item-id", "id1", "--path", "Docs/file.txt", "--permanent"}); err == nil {
		t.Fatal("expected error when both --item-id and --path are passed with --permanent")
	}
	if _, err := a.driveCommand([]string{"+delete", "--permanent", "--path", "My", "Documents"}); err == nil {
		t.Fatal("expected error for unexpected positional arguments on +delete")
	}
	if called {
		t.Fatal("Graph API must not be called for invalid delete targets")
	}
}

func TestDriveDownloadRejectsExplicitDirectoryOutput(t *testing.T) {
	called := false
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Write([]byte("content"))
	})
	if _, err := a.driveCommand([]string{"+download", "--item-id", "id1", "--output", "."}); err == nil {
		t.Fatal("expected error when --output is '.'")
	}
	if _, err := a.driveCommand([]string{"+download", "--path", "Docs/a.txt", "--output", t.TempDir()}); err == nil {
		t.Fatal("expected error when --output is a directory")
	}
	if called {
		t.Fatal("Graph API must not be called when --output is a directory")
	}
}

func TestDriveImplicitDownloadRefusesOverwrite(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	if err := os.WriteFile(filepath.Join(tmp, "existing.txt"), []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("remote-overwrite"))
	})
	if _, err := a.driveCommand([]string{"+download", "--path", "Docs/existing.txt"}); err == nil {
		t.Fatal("expected implicit download to refuse overwriting existing local file")
	}
	got, _ := os.ReadFile(filepath.Join(tmp, "existing.txt"))
	if string(got) != "keep-me" {
		t.Fatalf("existing file was overwritten: %q", string(got))
	}
}

func TestDriveUploadNameHandling(t *testing.T) {
	var targetPath string
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		targetPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "up2", "name": "backup.txt"})
	})
	src := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.driveCommand([]string{"+upload", "--file", src, "--path", "Docs/a.txt", "--name", "b.txt"}); err == nil {
		t.Fatal("expected error when both --path and --name are supplied")
	}
	if _, err := a.driveCommand([]string{"+upload", "--file", src, "--name", "backup.txt"}); err != nil {
		t.Fatal(err)
	}
	if targetPath != "/me/drive/root:/backup.txt:/content" {
		t.Fatalf("upload target = %q, want /me/drive/root:/backup.txt:/content", targetPath)
	}
}

func TestDriveGetStripsPreauthenticatedDownloadURL(t *testing.T) {
	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$select") == "" {
			t.Errorf("expected explicit $select on +get")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id":                           "f9",
			"name":                         "secret.pdf",
			"@microsoft.graph.downloadUrl": "https://cdn.example.com/secret?tempauth=LEAK",
		})
	})
	raw, err := a.driveCommand([]string{"+get", "--item-id", "f9"})
	if err != nil {
		t.Fatal(err)
	}
	m := raw.(map[string]any)
	if _, leaked := m["@microsoft.graph.downloadUrl"]; leaked {
		t.Fatalf("@microsoft.graph.downloadUrl must be stripped: %#v", m)
	}
}

func TestDriveUploadDownloadDeleteAndMove(t *testing.T) {
	var uploaded []byte
	var patched map[string]any
	var permanentDeleted bool

	a, _ := newTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/me/drive/root:/Uploads/hello.txt:/content":
			uploaded, _ = io.ReadAll(r.Body)
			json.NewEncoder(w).Encode(map[string]any{"id": "up1", "name": "hello.txt", "size": len(uploaded)})
		case r.Method == http.MethodGet && r.URL.Path == "/me/drive/items/up1/content":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(uploaded)
		case r.Method == http.MethodGet && r.URL.Path == "/me/drive/root:/Archive":
			json.NewEncoder(w).Encode(map[string]any{"id": "arch-id"})
		case r.Method == http.MethodPatch && r.URL.Path == "/me/drive/items/up1":
			json.NewDecoder(r.Body).Decode(&patched)
			json.NewEncoder(w).Encode(map[string]any{"id": "up1", "name": patched["name"]})
		case r.Method == http.MethodPost && r.URL.Path == "/me/drive/items/up1/permanentDelete":
			permanentDeleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	tmp := t.TempDir()
	src := filepath.Join(tmp, "hello.txt")
	if err := os.WriteFile(src, []byte("hello onedrive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.driveCommand([]string{"+upload", "--file", src, "--path", "Uploads/hello.txt"}); err != nil {
		t.Fatal(err)
	}
	if string(uploaded) != "hello onedrive" {
		t.Fatalf("uploaded = %q", string(uploaded))
	}

	dst := filepath.Join(tmp, "downloaded.txt")
	if _, err := a.driveCommand([]string{"+download", "--item-id", "up1", "--output", dst}); err != nil {
		t.Fatal(err)
	}
	gotBytes, err := os.ReadFile(dst)
	if err != nil || string(gotBytes) != "hello onedrive" {
		t.Fatalf("downloaded = %q, %v", string(gotBytes), err)
	}

	if _, err := a.driveCommand([]string{"+move", "--item-id", "up1", "--destination-path", "Archive", "--name", "moved.txt"}); err != nil {
		t.Fatal(err)
	}
	parentRef, _ := patched["parentReference"].(map[string]any)
	if parentRef["id"] != "arch-id" || patched["name"] != "moved.txt" {
		t.Fatalf("patched = %#v", patched)
	}

	if _, err := a.driveCommand([]string{"+delete", "--item-id", "up1", "--permanent"}); err != nil {
		t.Fatal(err)
	}
	if !permanentDeleted {
		t.Fatal("expected permanentDelete call")
	}
}
