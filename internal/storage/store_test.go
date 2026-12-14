package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/allenqi666888/shishice-probe/internal/probe"
)

func TestPersistenceDeduplicationAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "results.json")
	s, err := Open(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	a := probe.Result{ID: "a", Node: "node"}
	b := probe.Result{ID: "b", Node: "node"}
	c := probe.Result{ID: "c", Node: "node"}
	if _, err = s.Add([]probe.Result{a, a, b}); err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 2 {
		t.Fatal("duplicate not removed")
	}
	dropped, err := s.Add([]probe.Result{c})
	if err != nil || dropped != 1 {
		t.Fatalf("dropped=%d err=%v", dropped, err)
	}
	reloaded, err := Open(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.List(); len(got) != 2 || got[0].ID != "b" || got[1].ID != "c" {
		t.Fatalf("bad persisted window: %+v", got)
	}
	if err := reloaded.Remove([]probe.Result{b}); err != nil {
		t.Fatal(err)
	}
	reloaded, err = Open(path, 2)
	if err != nil || len(reloaded.List()) != 1 {
		t.Fatalf("remove not persisted: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("state permissions=%v", info.Mode())
	}
}

func TestFailedWriteDoesNotAcknowledgeOrMutate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parent")
	s, err := Open(filepath.Join(path, "results.json"), 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("block directory creation"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add([]probe.Result{{ID: "1"}}); err == nil {
		t.Fatal("expected storage failure")
	}
	if len(s.List()) != 0 {
		t.Fatal("failed write was acknowledged in memory")
	}
}

func TestCorruptStateIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.json")
	os.WriteFile(path, []byte("broken"), 0600)
	if _, err := Open(path, 10); err == nil {
		t.Fatal("expected corrupt-state error")
	}
	content, _ := os.ReadFile(path)
	if string(content) != "broken" {
		t.Fatal("corrupt state overwritten")
	}
}
