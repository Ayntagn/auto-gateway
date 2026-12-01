package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func readLogFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLoggerCreatesParentDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "logs", "gateway.log")
	l := &logger{path: path}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "example.com", "200")
	if got := readLogFile(t, path); !strings.Contains(got, "example.com") {
		t.Fatalf("log line missing from %q", got)
	}
}

func TestLoggerRotatesAfterWriteReachesLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l := &logger{path: path, maxBytes: 1}
	t.Cleanup(func() { _ = l.Close() })

	l.log("proxy", "first.example", "200")
	first := readLogFile(t, path)
	if _, err := os.Stat(path + ".1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup before second write: %v", err)
	}
	l.log("proxy", "second.example", "200")

	if got := readLogFile(t, path+".1"); got != first {
		t.Fatalf("rotated log = %q, want %q", got, first)
	}
	if got := readLogFile(t, path); !strings.Contains(got, "second.example") || strings.Contains(got, "first.example") {
		t.Fatalf("active log = %q, want second line only", got)
	}
}

func TestLoggerRotatesExistingFileAtLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	const first = "existing line\n"
	if err := os.WriteFile(path, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &logger{path: path, maxBytes: int64(len(first))}
	t.Cleanup(func() { _ = l.Close() })

	l.log("proxy", "next.example", "200")
	if got := readLogFile(t, path+".1"); got != first {
		t.Fatalf("rotated log = %q, want %q", got, first)
	}
	if got := readLogFile(t, path); !strings.Contains(got, "next.example") || strings.Contains(got, first) {
		t.Fatalf("active log = %q, want new line only", got)
	}
}

func TestLoggerConcurrentWrites(t *testing.T) {
	var stdout bytes.Buffer
	path := filepath.Join(t.TempDir(), "gateway.log")
	l := &logger{path: path, foreground: true, stdout: &stdout}
	t.Cleanup(func() { _ = l.Close() })

	const workers, writes = 8, 16
	var wg sync.WaitGroup
	expected := make(map[string]bool, workers*writes)
	for worker := range workers {
		for line := range writes {
			expected[fmt.Sprintf("target-%d-%d", worker, line)] = true
		}
		wg.Go(func() {
			for line := range writes {
				l.log("proxy", fmt.Sprintf("target-%d-%d", worker, line), "200")
			}
		})
	}
	wg.Wait()

	got := readLogFile(t, path)
	if got != stdout.String() {
		t.Fatal("file and foreground logs differ")
	}
	contents, ok := strings.CutSuffix(got, "\n")
	if !ok {
		t.Fatal("last log line is incomplete")
	}
	for line := range strings.SplitSeq(contents, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 5 || fields[2] != "proxy" || fields[4] != "200" || !expected[fields[3]] {
			t.Fatalf("unexpected, duplicate, or incomplete log line %q", line)
		}
		delete(expected, fields[3])
	}
	if len(expected) != 0 {
		t.Fatalf("%d log lines missing", len(expected))
	}
}

func TestLoggerMirrorsWithoutFile(t *testing.T) {
	var stdout bytes.Buffer
	l := &logger{foreground: true, stdout: &stdout}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "example.com", "200")
	if !strings.Contains(stdout.String(), "example.com") {
		t.Fatalf("foreground log missing line from %q", stdout.String())
	}
}

func TestLoggerClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l := &logger{path: path}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "first.example", "200")
	file := l.file
	if file == nil {
		t.Fatal("file handle is missing after write")
	}
	l.log("direct", "second.example", "200")
	if l.file != file {
		t.Fatal("file handle changed between writes")
	}

	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("file.Stat() after Close = %v, want os.ErrClosed", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	l.log("direct", "late.example", "200")
	if got := readLogFile(t, path); strings.Contains(got, "late.example") {
		t.Fatalf("Close was followed by a file write: %q", got)
	}
}

func TestLoggerExpandsHomePath(t *testing.T) {
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	l := &logger{path: "~/logs/gateway.log"}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "example.com", "200")
	path := filepath.Join(home, "logs", "gateway.log")
	if got := readLogFile(t, path); !strings.Contains(got, "example.com") {
		t.Fatalf("log line missing from %q", got)
	}
}

func TestLoggerExpandsBareTilde(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join(t.TempDir(), "gateway.log")
	t.Setenv("HOME", path)
	t.Setenv("USERPROFILE", path)
	l := &logger{path: "~"}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "example.com", "200")
	if got := readLogFile(t, path); !strings.Contains(got, "example.com") {
		t.Fatalf("log line missing from %q", got)
	}
}

func TestLoggerReportsOpenFailureAndRecovers(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(parent, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "gateway.log")
	var stdout, stderr bytes.Buffer
	l := &logger{path: path, foreground: true, stdout: &stdout, errOut: &stderr}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "first.example", "200")
	l.log("direct", "second.example", "200")
	if got := stderr.String(); strings.Count(got, "\n") != 1 {
		t.Fatalf("stderr = %q, want one file failure report", got)
	}
	for _, target := range []string{"first.example", "second.example"} {
		if !strings.Contains(stdout.String(), target) {
			t.Fatalf("foreground log lost %s during file failure", target)
		}
	}

	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	l.log("direct", "recovered.example", "200")
	if got := readLogFile(t, path); !strings.Contains(got, "recovered.example") {
		t.Fatalf("recovered file log missing line from %q", got)
	}
}

func TestLoggerReportsWriteFailureAndReopensFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	var stderr bytes.Buffer
	l := &logger{path: path, errOut: &stderr}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "first.example", "200")
	if l.file == nil {
		t.Fatal("file handle is missing after write")
	}
	if err := l.file.Close(); err != nil {
		t.Fatal(err)
	}
	l.log("direct", "failed.example", "200")
	if got := stderr.String(); strings.Count(got, "\n") != 1 {
		t.Fatalf("stderr = %q, want one write failure report", got)
	}

	l.log("direct", "recovered.example", "200")
	if got := readLogFile(t, path); !strings.Contains(got, "first.example") || !strings.Contains(got, "recovered.example") {
		t.Fatalf("log file = %q, want lines written before and after recovery", got)
	}
}

func TestLoggerRetainsEntriesWhenRotationFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	backup := path + ".1"
	if err := os.Mkdir(backup, 0o755); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	l := &logger{path: path, maxBytes: 1, errOut: &stderr}
	t.Cleanup(func() { _ = l.Close() })

	l.log("direct", "first.example", "200")
	l.log("direct", "second.example", "200")
	l.log("direct", "third.example", "200")
	active := readLogFile(t, path)
	for _, target := range []string{"first.example", "second.example", "third.example"} {
		if !strings.Contains(active, target) {
			t.Fatalf("active log lost %s during failed rotation", target)
		}
	}
	if got := stderr.String(); strings.Count(got, "\n") != 1 {
		t.Fatalf("stderr = %q, want one rotation failure report", got)
	}

	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	l.log("direct", "after.example", "200")
	if got := readLogFile(t, backup); got != active {
		t.Fatalf("rotation after recovery = %q, want %q", got, active)
	}
	if got := readLogFile(t, path); !strings.Contains(got, "after.example") || strings.Contains(got, "third.example") {
		t.Fatalf("active log = %q, want line after rotation only", got)
	}
}
