package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gateway/parse"
)

const shutdownGracePeriod = 5 * time.Second

type config struct {
	listen         string
	port           int
	upstreams      []*url.URL
	ttl            time.Duration
	probeTimeout   time.Duration
	connectTimeout time.Duration
	logPath        string
	foreground     bool
}

func parseConfig(args []string) (config, error) {
	var cfg config
	defaultLogPath := "~/.local/var/auto-proxy-gateway.log"
	if home, err := os.UserHomeDir(); err == nil {
		defaultLogPath = filepath.Join(home, ".local", "var", "auto-proxy-gateway.log")
	}

	flags := flag.NewFlagSet("auto-gateway", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&cfg.listen, "listen", "127.0.0.1", "listen address")
	flags.IntVar(&cfg.port, "port", 7898, "listen port")
	upstreams := flags.String("upstream", "http://127.0.0.1:7897,http://127.0.0.1:7890", "comma-separated upstream proxies")
	ttl := flags.Float64("ttl", 3.0, "probe cache ttl seconds")
	flags.DurationVar(&cfg.probeTimeout, "probe-timeout", time.Second, "TCP probe timeout per upstream")
	flags.DurationVar(&cfg.connectTimeout, "connect-timeout", defaultConnectTimeout, "connect and upstream request timeout")
	flags.StringVar(&cfg.logPath, "log", defaultLogPath, "log file (empty disables file logging)")
	flags.BoolVar(&cfg.foreground, "foreground", false, "mirror logs to stdout")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stderr)
			flags.Usage()
		}
		return config{}, err
	}
	if flags.NArg() != 0 {
		return config{}, errors.New("unexpected positional arguments")
	}

	cfg.listen = strings.TrimSpace(cfg.listen)
	if strings.HasPrefix(cfg.listen, "[") && strings.HasSuffix(cfg.listen, "]") {
		cfg.listen = cfg.listen[1 : len(cfg.listen)-1]
	}
	if cfg.listen == "" {
		return config{}, errors.New("--listen must not be empty")
	}
	if cfg.port < 1 || cfg.port > 65535 {
		return config{}, errors.New("--port must be between 1 and 65535")
	}
	if *ttl < 0 || math.IsNaN(*ttl) || math.IsInf(*ttl, 0) {
		return config{}, errors.New("--ttl must be finite and non-negative")
	}
	nanoseconds := *ttl * float64(time.Second)
	if nanoseconds >= float64(math.MaxInt64) {
		return config{}, errors.New("--ttl exceeds the maximum duration")
	}
	cfg.ttl = time.Duration(nanoseconds)
	if cfg.probeTimeout <= 0 {
		return config{}, errors.New("--probe-timeout must be positive")
	}
	if cfg.connectTimeout <= 0 {
		return config{}, errors.New("--connect-timeout must be positive")
	}

	var err error
	cfg.upstreams, err = parse.ParseUpstreams(*upstreams)
	if err != nil {
		return config{}, err
	}
	return cfg, nil
}

func redactedUpstreams(upstreams []*url.URL) []string {
	redacted := make([]string, 0, len(upstreams))
	for _, upstream := range upstreams {
		redacted = append(redacted, upstream.Redacted())
	}
	return redacted
}

func serve(ctx context.Context, ln net.Listener, gw *gateway) error {
	closeListener := sync.OnceFunc(func() { ln.Close() })
	stop := context.AfterFunc(ctx, closeListener)
	defer stop()

	var active sync.WaitGroup
	defer func() {
		closeListener()
		done := make(chan struct{})
		go func() {
			active.Wait()
			close(done)
		}()
		timer := time.NewTimer(shutdownGracePeriod)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		if ctx.Err() != nil {
			conn.Close()
			return nil
		}
		active.Go(func() { gw.handleConn(conn) })
	}
}

func run(cfg config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var listenerConfig net.ListenConfig
	ln, err := listenerConfig.Listen(ctx, "tcp", net.JoinHostPort(cfg.listen, strconv.Itoa(cfg.port)))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	l := &logger{path: cfg.logPath, foreground: cfg.foreground}
	defer func() {
		if err := l.Close(); err != nil {
			log.Printf("close log file: %v", err)
		}
	}()
	gw := &gateway{
		prober:            newProber(cfg.upstreams, cfg.ttl, cfg.probeTimeout),
		logger:            l,
		dial:              net.DialTimeout,
		connectTimeout:    cfg.connectTimeout,
		readHeaderTimeout: defaultReadHeaderTimeout,
	}
	fmt.Printf("auto-proxy-gateway listening on %s (upstreams: %v)\n", ln.Addr(), redactedUpstreams(cfg.upstreams))
	return serve(ctx, ln, gw)
}

func main() {
	cfg, err := parseConfig(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if err := run(cfg); err != nil {
		log.Fatal(err)
	}
}
