package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestPreflight(t *testing.T) {
	device := target{"B7W644", "fixture"}
	data := []byte("test only")
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	releases := map[target][sha256.Size]byte{device: sha256.Sum256(data)}
	if err := check(device, path, releases); err != nil {
		t.Fatal(err)
	}
	if check(device, path, approved) == nil {
		t.Fatal("fixture trusted in production")
	}
	for _, other := range []target{{"B7W64E", "fixture"}, {"B7W644", "other"}} {
		if check(other, path, releases) == nil {
			t.Fatal("wrong target accepted")
		}
	}
	if err := os.WriteFile(path, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if check(device, path, releases) == nil {
		t.Fatal("modified image accepted")
	}
}
