package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImageIndexRegisterAndResolve(t *testing.T) {
	dir := t.TempDir()
	img1 := filepath.Join(dir, "a.jpg")
	img2 := filepath.Join(dir, "b.png")
	if err := os.WriteFile(img1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(img2, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}

	idx := NewImageIndex()
	if tag := idx.Tag(img1); tag != "[img:001]" {
		t.Fatalf("expected [img:001], got %q", tag)
	}
	// Duplicate path reuses existing index.
	if tag := idx.Tag(img1); tag != "[img:001]" {
		t.Fatalf("expected duplicate path to reuse [img:001], got %q", tag)
	}
	if tag := idx.Tag(img2); tag != "[img:002]" {
		t.Fatalf("expected [img:002], got %q", tag)
	}
	if tag := idx.Tag("data:image/png;base64,abc"); tag != "" {
		t.Fatalf("expected data URI to be skipped, got %q", tag)
	}

	if got := idx.ResolveOrKeep("[img:001]"); got != img1 {
		t.Fatalf("expected %q, got %q", img1, got)
	}
	if got := idx.ResolveOrKeep("[img:2]"); got != img2 {
		t.Fatalf("expected %q, got %q", img2, got)
	}
	if got := idx.ResolveOrKeep("yuki"); got != "yuki" {
		t.Fatalf("expected passthrough 'yuki', got %q", got)
	}
}
