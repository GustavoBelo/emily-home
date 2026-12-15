// ganache-check is an offline compatibility check. It never writes to a device.
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"os"
)

type target struct{ model, version string }

// Add exact pairs only after hardware validation. Never trust a checksum
// supplied alongside an unverified image.
var approved = map[target][sha256.Size]byte{}

func check(t target, path string, releases map[target][sha256.Size]byte) error {
	if t.model != "B7W644" {
		return fmt.Errorf("unsupported model: expected B7W644")
	}
	want, ok := releases[t]
	if !ok || t.version == "" {
		return fmt.Errorf("no validated release for this software version")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("expected a nonempty regular image file")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open image")
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("cannot read image")
	}
	if [sha256.Size]byte(h.Sum(nil)) != want {
		return fmt.Errorf("image digest mismatch")
	}
	return nil
}

func main() {
	model := flag.String("model", "", "device model, not serial number")
	version := flag.String("version", "", "device software version")
	image := flag.String("image", "", "local image file")
	flag.Parse()
	if err := check(target{*model, *version}, *image, approved); err != nil {
		fmt.Fprintln(os.Stderr, "Blocked:", err)
		os.Exit(1)
	}
	fmt.Println("Image matches the validated release. No device was modified.")
}
