package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

const maxLogBytes = 5 * 1024 * 1024

type logger struct {
	path       string
	foreground bool
	mu         sync.Mutex
}

func (l *logger) log(route, target, status string) {
	line := fmt.Sprintf("%s %-6s %-40s %s\n", time.Now().Format("2006-01-02 15:04:05"), route, target, status)
	if l.path != "" {
		l.writeFile(line)
	}
	if l.foreground {
		fmt.Print(line)
	}
}

func (l *logger) writeFile(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if fi, err := os.Stat(l.path); err == nil && fi.Size() > maxLogBytes {
		_ = os.Rename(l.path, l.path+".1")
	}

	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}
