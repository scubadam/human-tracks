package web

import (
	"bytes"
	"io/fs"
	"testing"
)

func TestEmbeddedBrandAndPWAAssets(t *testing.T) {
	staticFS := StaticFS()

	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	pngFiles := []string{
		"icons/icon-512.png",
		"icons/icon-maskable-512.png",
		"icons/icon-192.png",
		"icons/apple-touch-icon.png",
		"icons/favicon-32.png",
	}
	for _, path := range pngFiles {
		data, err := fs.ReadFile(staticFS, path)
		if err != nil {
			t.Fatalf("missing embedded asset %q: %v", path, err)
		}
		if len(data) < len(pngMagic) || !bytes.HasPrefix(data, pngMagic) {
			t.Errorf("asset %q does not have valid PNG signature", path)
		}
	}

	svg, err := fs.ReadFile(staticFS, "icons/icon.svg")
	if err != nil {
		t.Fatalf("missing embedded icons/icon.svg: %v", err)
	}
	if !bytes.Contains(svg, []byte("<svg")) {
		t.Errorf("icons/icon.svg does not contain <svg root element")
	}

	manifest, err := fs.ReadFile(staticFS, "manifest.json")
	if err != nil {
		t.Fatalf("missing embedded manifest.json: %v", err)
	}
	if !bytes.Contains(manifest, []byte("icon-maskable-512.png")) {
		t.Errorf("manifest.json missing maskable icon entry")
	}
}
