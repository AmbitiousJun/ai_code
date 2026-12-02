package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServiceCloseCancelsWorkAndPreservesReopenData(t *testing.T) {
	root := t.TempDir()
	s, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	id, err := s.createTask(Defaults(), map[string][]any{"group": {M{}, M{}}}, 2, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"template":"https://example.com/saved"}`)
	if err = os.WriteFile(filepath.Join(root, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Add(1)
	checkpoint := make(chan error, 1)
	go func() {
		defer s.wg.Done()
		<-ctx.Done()
		// In-flight work must be able to finish writing before SQLite closes.
		checkpoint <- s.checkpoint(id, 0, 1)
	}()
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not cancel active work")
	}
	if err = <-checkpoint; err != nil {
		t.Fatal(err)
	}
	s.Close()
	reopened, err := New(root)
	if err != nil {
		t.Fatalf("instance lock was not released: %v", err)
	}
	defer reopened.Close()
	task, err := reopened.loadTask(id)
	if err != nil || task.Row != 0 || task.Path != 1 {
		t.Fatalf("saved checkpoint=%+v err=%v", task, err)
	}
	got, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil || string(got) != string(settings) {
		t.Fatalf("settings changed: %s, %v", got, err)
	}
}
