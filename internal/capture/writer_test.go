package capture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriterRecordsHexLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device.hexcap")
	w, err := Open(path, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	w.Record("RX", []byte{0x78, 0x78, 0x05, 0x01, 0x00, 0x01, 0xD9, 0xDC, 0x0D, 0x0A})
	w.Record("TX", []byte{0x78, 0x78})
	w.Record("invalid", []byte{0xFF})
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, " RX 787805010001d9dc0d0a") {
		t.Fatalf("missing RX line: %q", content)
	}
	if !strings.Contains(content, " TX 7878") {
		t.Fatalf("missing TX line: %q", content)
	}
	if strings.Contains(content, "invalid") || strings.Contains(content, "ff\n") {
		t.Fatalf("invalid direction was written: %q", content)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWriterNilSafe(t *testing.T) {
	var w *Writer
	w.Record("RX", []byte{1})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenExistingChmods(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.hexcap")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}
