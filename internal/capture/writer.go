package capture

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Writer appends complete GT06 frames to a hex capture file.
//
// The file contains device identifiers and coordinates (PII), so it is
// explicitly opt-in, created with 0600, and never written to the log stream.
type Writer struct {
	mu       sync.Mutex
	file     *os.File
	now      func() time.Time
	warnOnce sync.Once
	onError  func(error)
}

// Open appends to path, creating it with 0600 if needed. Existing files are
// chmodded to 0600 because the contents are sensitive.
func Open(path string, onError func(error)) (*Writer, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("capture: create dir %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("capture: open %s: %w", path, err)
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, fmt.Errorf("capture: chmod %s: %w", path, err)
	}
	w := &Writer{file: f, now: time.Now, onError: onError}

	info, err := f.Stat()
	if err == nil && info.Size() == 0 {
		_, _ = f.WriteString("# tracker2json hex capture v1\n" +
			"# format: <timestamp> <RX|TX> <frame-hex>; RX=device->gateway, TX=gateway->device\n")
	}
	return w, nil
}

// Record appends one frame. Errors disable the writer after the first warning
// so a full disk cannot turn into a log storm.
func (w *Writer) Record(direction string, frame []byte) {
	if w == nil || w.file == nil {
		return
	}
	if direction != "RX" && direction != "TX" {
		return
	}
	line := fmt.Sprintf("%s %s %s\n", w.now().UTC().Format(time.RFC3339Nano), direction, hex.EncodeToString(frame))

	w.mu.Lock()
	_, err := w.file.WriteString(line)
	if err != nil {
		w.file.Close()
		w.file = nil
	}
	w.mu.Unlock()

	if err != nil && w.onError != nil {
		w.warnOnce.Do(func() { w.onError(err) })
	}
}

// Close flushes and closes the capture file.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
