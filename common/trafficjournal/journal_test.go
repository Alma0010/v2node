package trafficjournal

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestJournalPersistsAndLocks(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir, "https://panel.example.test", 9)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "https://panel.example.test", 9); err == nil {
		t.Fatal("second writer obtained journal lock")
	}
	body := []byte("{\"1\":[12,34]}")
	id, err := j.Store(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = Open(dir, "https://panel.example.test", 9)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	batch, err := j.Next()
	if err != nil || batch == nil || batch.ID != id || !bytes.Equal(batch.Body, body) || batch.Reliable {
		t.Fatalf("saved batch = %#v, error = %v", batch, err)
	}
	if err := j.StageReliable(batch); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = Open(dir, "https://panel.example.test", 9)
	if err != nil {
		t.Fatal(err)
	}
	batch, err = j.Next()
	if err != nil || batch == nil || !batch.Reliable || batch.ID != id {
		t.Fatalf("reliable state not retained: %#v, %v", batch, err)
	}
	if err := j.StageLegacy(batch); err == nil {
		t.Fatal("reliable batch was downgraded to legacy")
	}
	if err := j.Remove(batch); err != nil {
		t.Fatal(err)
	}
	if batch, err = j.Next(); err != nil || batch != nil {
		t.Fatalf("acknowledged batch remained: %#v, %v", batch, err)
	}
}

func TestLegacyUnconfirmedIsNotAutomaticallyReplayed(t *testing.T) {
	j, err := Open(t.TempDir(), "https://panel.example.test", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	id, err := j.Store([]byte("{\"1\":[1,2]}"))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := j.Next()
	if err != nil || batch == nil {
		t.Fatal(err)
	}
	if err := j.StageLegacy(batch); err != nil {
		t.Fatal(err)
	}
	if next, err := j.Next(); err != nil || next != nil {
		t.Fatalf("legacy unconfirmed batch was replayed: %#v, %v", next, err)
	}
	if n, err := j.Unconfirmed(); err != nil || n != 1 {
		t.Fatalf("unconfirmed count=%d, error=%v", n, err)
	}
	if err := j.ResolveUnconfirmed(id, true); err != nil {
		t.Fatal(err)
	}
	batch, err = j.Next()
	if err != nil || batch == nil || batch.ID != id {
		t.Fatalf("explicitly retried batch missing: %#v, %v", batch, err)
	}
	if err := j.StageLegacy(batch); err != nil {
		t.Fatal(err)
	}
	if err := j.ResolveUnconfirmed(id, false); err != nil {
		t.Fatal(err)
	}
	if n, err := j.Unconfirmed(); err != nil || n != 0 {
		t.Fatalf("resolved count=%d, error=%v", n, err)
	}
}

func TestCorruptJournalFailsClosed(t *testing.T) {
	j, err := Open(t.TempDir(), "https://panel.example.test", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if err := os.WriteFile(filepath.Join(j.Dir(), "bad.ready.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Next(); err == nil {
		t.Fatal("corrupt batch was accepted")
	}
}
