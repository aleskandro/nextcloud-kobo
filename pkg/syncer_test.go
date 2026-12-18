package pkg

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/studio-b12/gowebdav"
)

func TestReportSync(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	folders := []syncedFolder{{"Books", []string{"a.epub"}}}
	synced := toast{title: "Nextcloud: 1 file synced", message: "Books\n• a.epub"}
	failed := toast{title: "Nextcloud: sync failed", message: "some error"}
	tests := []struct {
		name     string
		ctx      context.Context
		folders  []syncedFolder
		err      error
		expected []toast
	}{
		{"Nothing to sync", context.Background(), nil, nil, nil},
		{"Files synced", context.Background(), folders, nil, []toast{synced}},
		{"Failed", context.Background(), nil, errors.New("some error"), []toast{failed}},
		{"Failed after syncing files", context.Background(), folders, errors.New("some error"), []toast{synced, failed}},
		{"Interrupted", canceled, nil, errors.New("some error"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := &NetworkConnectionReconciler{toastsChan: make(chan toast, 16)}
			n.reportSync(tt.ctx, tt.folders, tt.err)
			close(n.toastsChan)
			var got []toast
			for sent := range n.toastsChan {
				got = append(got, sent)
			}
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("Expected %+v, got %+v", tt.expected, got)
			}
		})
	}
}

func TestSyncFolder_LocalFolderError(t *testing.T) {
	// A WebDAV server with an empty folder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		//nolint:errcheck
		w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"></d:multistatus>`))
	}))
	defer server.Close()
	// The local folder cannot be created, as its parent is a file
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatalf("Failed to create the file: %v", err)
	}
	n := &NetworkConnectionReconciler{}
	client := gowebdav.NewClient(server.URL, "", "")
	if _, err := n.syncFolder(client, context.Background(), "/", t.TempDir()); err != nil {
		t.Fatalf("Expected no error with a valid local folder, got %v", err)
	}
	if _, err := n.syncFolder(client, context.Background(), "/", filepath.Join(file, "books")); err == nil {
		t.Error("Expected an error when the local folder cannot be created")
	}
}

func TestSyncedTitle(t *testing.T) {
	for nFiles, expected := range map[int]string{
		1:  "Nextcloud: 1 file synced",
		12: "Nextcloud: 12 files synced",
	} {
		if got := syncedTitle(nFiles); got != expected {
			t.Errorf("Expected %q, got %q", expected, got)
		}
	}
}

func TestFormatSyncedFiles(t *testing.T) {
	tests := []struct {
		name     string
		folders  []syncedFolder
		expected string
	}{
		{"No folders", nil, ""},
		{"Only file names are shown", []syncedFolder{
			{"Books", []string{"/mnt/onboard/nextcloud/Books/SF/Dune.epub"}},
		}, "Books\n• Dune.epub"},
		{"At the limit", []syncedFolder{
			{"Books", []string{"a.epub", "b.epub", "c.epub"}},
		}, "Books\n• a.epub\n• b.epub\n• c.epub"},
		{"Over the limit", []syncedFolder{
			{"Books", []string{"a.epub", "b.epub", "c.epub", "d.epub", "e.epub"}},
		}, "Books\n• a.epub\n• b.epub\n• c.epub\n… and 2 more"},
		{"Folders keep their order and empty ones are omitted", []syncedFolder{
			{"Comics", []string{"z.cbz"}},
			{"Empty", []string{}},
			{"Books", []string{"a.epub"}},
		}, "Comics\n• z.cbz\nBooks\n• a.epub"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatSyncedFiles(tt.folders); got != tt.expected {
				t.Errorf("Expected %q, got %q", tt.expected, got)
			}
		})
	}
}
