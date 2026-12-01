package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseConfigDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	cfg, err := parseConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.listen != "127.0.0.1" || cfg.port != 7898 {
		t.Errorf("listen = %q, port = %d", cfg.listen, cfg.port)
	}
	if cfg.ttl != 3*time.Second || cfg.probeTimeout != time.Second || cfg.connectTimeout != 5*time.Second {
		t.Errorf("ttl = %v, probe timeout = %v, connect timeout = %v", cfg.ttl, cfg.probeTimeout, cfg.connectTimeout)
	}
	wantLogPath := filepath.Join(home, ".local", "var", "auto-proxy-gateway.log")
	if cfg.logPath != wantLogPath || cfg.foreground {
		t.Errorf("log path = %q, want %q, foreground = %t", cfg.logPath, wantLogPath, cfg.foreground)
	}
	if len(cfg.upstreams) != 2 || cfg.upstreams[0].String() != "http://127.0.0.1:7897" ||
		cfg.upstreams[1].String() != "http://127.0.0.1:7890" {
		t.Errorf("upstreams = %v", cfg.upstreams)
	}
}

func TestParseConfigCustomFlags(t *testing.T) {
	cfg, err := parseConfig([]string{
		"--listen", "::1", "--port", "65535", "--ttl", "0.25",
		"--probe-timeout", "250ms", "--connect-timeout", "1.5s",
		"--upstream", "http://[::1]:7897", "--log", "", "--foreground",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.listen != "::1" || cfg.port != 65535 {
		t.Errorf("listen = %q, port = %d", cfg.listen, cfg.port)
	}
	if cfg.ttl != 250*time.Millisecond || cfg.probeTimeout != 250*time.Millisecond ||
		cfg.connectTimeout != 1500*time.Millisecond {
		t.Errorf("ttl = %v, probe timeout = %v, connect timeout = %v", cfg.ttl, cfg.probeTimeout, cfg.connectTimeout)
	}
	if len(cfg.upstreams) != 1 || cfg.upstreams[0].String() != "http://[::1]:7897" {
		t.Errorf("upstreams = %v", cfg.upstreams)
	}
	if cfg.logPath != "" || !cfg.foreground {
		t.Errorf("log path = %q, foreground = %t", cfg.logPath, cfg.foreground)
	}
}

func TestParseConfigDisablesProbeCacheAndUpstreams(t *testing.T) {
	cfg, err := parseConfig([]string{"--ttl=0", "--upstream="})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ttl != 0 || len(cfg.upstreams) != 0 {
		t.Errorf("ttl = %v, upstreams = %v", cfg.ttl, cfg.upstreams)
	}
}

func TestParseConfigRejectsInvalidFlags(t *testing.T) {
	for _, tc := range []struct {
		arg     string
		wantErr string
	}{
		{"--listen=", "listen"},
		{"--listen=  ", "listen"},
		{"--port=0", "port"},
		{"--port=-1", "port"},
		{"--port=65536", "port"},
		{"--ttl=-0.1", "ttl"},
		{"--ttl=NaN", "ttl"},
		{"--ttl=+Inf", "ttl"},
		{"--ttl=1e20", "ttl"},
		{"--probe-timeout=0s", "probe-timeout"},
		{"--probe-timeout=-1ms", "probe-timeout"},
		{"--connect-timeout=0s", "connect-timeout"},
		{"--connect-timeout=-1s", "connect-timeout"},
		{"--upstream=http://proxy.invalid", "upstream"},
		{"--upstream=https://proxy.invalid:8080", "upstream"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			_, err := parseConfig([]string{tc.arg})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("parseConfig(%q) error = %v, want error mentioning %q", tc.arg, err, tc.wantErr)
			}
		})
	}
}

func TestRedactedUpstreams(t *testing.T) {
	cfg, err := parseConfig([]string{"--upstream=http://user:secret@proxy.invalid:8080,http://[::1]:7897"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://user:xxxxx@proxy.invalid:8080", "http://[::1]:7897"}
	if got := redactedUpstreams(cfg.upstreams); !slices.Equal(got, want) {
		t.Errorf("redacted upstreams = %v, want %v", got, want)
	}
	if password, ok := cfg.upstreams[0].User.Password(); !ok || password != "secret" {
		t.Error("redacting upstreams changed the credentials used for forwarding")
	}
}

type channelListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChannelListener() *channelListener {
	return &channelListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *channelListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *channelListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *channelListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7898}
}

func TestServeStopsAcceptingOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ln := newChannelListener()
		done := make(chan error, 1)
		go func() { done <- serve(ctx, ln, &gateway{}) }()

		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve after cancellation: %v", err)
			}
		default:
			t.Error("serve is still running after cancellation")
		}
	})
}

func TestServeReturnsUnexpectedListenerError(t *testing.T) {
	ln := newChannelListener()
	ln.Close()
	if err := serve(context.Background(), ln, &gateway{}); !errors.Is(err, net.ErrClosed) {
		t.Errorf("serve with a closed listener = %v, want net.ErrClosed", err)
	}
}

func TestServeDrainsActiveConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ln := newChannelListener()
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		done := make(chan error, 1)
		go func() {
			done <- serve(ctx, ln, &gateway{readHeaderTimeout: time.Minute})
		}()
		ln.conns <- server
		synctest.Wait()

		cancel()
		synctest.Wait()
		select {
		case <-ln.closed:
		default:
			t.Error("listener is still open during the drain period")
		}
		select {
		case err := <-done:
			t.Fatalf("serve returned before active connection finished: %v", err)
		default:
		}

		client.Close()
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve after connection drained: %v", err)
			}
		default:
			t.Error("serve is still running after the active connection finished")
		}
	})
}

func TestServeBoundsDrainTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ln := newChannelListener()
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		done := make(chan error, 1)
		go func() {
			done <- serve(ctx, ln, &gateway{readHeaderTimeout: time.Minute})
		}()
		ln.conns <- server
		synctest.Wait()

		start := time.Now()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve after drain deadline: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 5*time.Second {
			t.Errorf("drain lasted %v, want 5s", elapsed)
		}
	})
}
