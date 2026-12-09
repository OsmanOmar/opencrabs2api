package telemetry

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogFileRotatesAtLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "gateway.log")
	sink := NewLogFile()
	if err := sink.Apply(path); err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	for i := 0; i < 33; i++ {
		if _, err := sink.Write(chunk); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if _, err := sink.Write([]byte("tail-marker\n")); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("backup missing after rotation: %v", err)
	}
	if int64(len(backup)) <= 0 || int64(len(backup)) > logFileLimit {
		t.Fatalf("backup size = %d", len(backup))
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(current), "tail-marker\n") {
		t.Fatalf("current file tail = %q", current[max(0, len(current)-32):])
	}
	if sink.Path() != path {
		t.Fatalf("path = %q", sink.Path())
	}
	if err := sink.TakeError(); err != nil {
		t.Fatalf("pending error = %v", err)
	}
}

func TestLogFileApplyEmptyClosesAndWriteIsNoOp(t *testing.T) {
	sink := NewLogFile()
	path := filepath.Join(t.TempDir(), "a.log")
	if err := sink.Apply(path); err != nil {
		t.Fatal(err)
	}
	if err := sink.Apply(""); err != nil {
		t.Fatal(err)
	}
	if sink.Path() != "" {
		t.Fatalf("path after close = %q", sink.Path())
	}
	if n, err := sink.Write([]byte("ignored")); n != 7 || err != nil {
		t.Fatalf("write after close = %d, %v", n, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("log file should exist from Apply: %v", err)
	}
}
