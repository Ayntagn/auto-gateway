package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxLogBytes = 5 * 1024 * 1024

type logger struct {
	path       string
	foreground bool
	maxBytes   int64
	stdout     io.Writer
	errOut     io.Writer

	mu         sync.Mutex
	file       *os.File
	size       int64
	closed     bool
	fileFailed bool
}

func (l *logger) log(route, target, status string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}

	line := fmt.Sprintf("%s %-6s %-40s %s\n", time.Now().Format("2006-01-02 15:04:05"), route, target, status)
	if l.path != "" {
		err := l.writeFile(line)
		if err != nil && !l.fileFailed {
			out := l.errOut
			if out == nil {
				out = os.Stderr
			}
			fmt.Fprintf(out, "auto-proxy-gateway: log file: %v\n", err)
		}
		l.fileFailed = err != nil
	}
	if l.foreground {
		out := l.stdout
		if out == nil {
			out = os.Stdout
		}
		io.WriteString(out, line)
	}
}

// File operations run under l.mu.
func (l *logger) writeFile(line string) error {
	if l.file == nil {
		if err := l.openFile(); err != nil {
			return err
		}
	}

	limit := l.maxBytes
	if limit <= 0 {
		limit = maxLogBytes
	}
	var rotateErr error
	if l.size >= limit {
		rotateErr = l.rotate()
		// If rotation failed, reopen the existing file and keep appending.
		if err := l.openFile(); err != nil {
			return errors.Join(rotateErr, err)
		}
	}

	n, err := l.file.WriteString(line)
	l.size += int64(n)
	if err != nil {
		// Reopen and re-check the actual size on the next write.
		_ = l.closeFile()
	}
	return errors.Join(rotateErr, err)
}

func (l *logger) openFile() error {
	if l.path == "~" || strings.HasPrefix(l.path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		relative := strings.TrimPrefix(l.path, "~")
		l.path = filepath.Join(home, strings.TrimPrefix(relative, "/"))
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	l.file, l.size = file, info.Size()
	return nil
}

func (l *logger) rotate() error {
	if err := l.closeFile(); err != nil {
		return err
	}
	return os.Rename(l.path, l.path+".1")
}

func (l *logger) closeFile() error {
	if l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return file.Close()
}

// Close releases the file handle and prevents later writes.
func (l *logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	return l.closeFile()
}
