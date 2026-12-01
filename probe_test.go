package main

import (
	"errors"
	"net"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errProbeUnreachable = errors.New("unreachable")

type probeTestConn struct {
	net.Conn
	closes int
}

func (c *probeTestConn) Close() error {
	c.closes++
	return nil
}

func assertProbeUpstream(t *testing.T, got, want *url.URL) {
	t.Helper()
	if got == nil || got.String() != want.String() {
		t.Fatalf("probe() = %v, want %v", got, want)
	}
}

func TestProbeEmptyUpstreams(t *testing.T) {
	p := newProber(nil, time.Minute, time.Second)
	p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		t.Fatal("probe dialed with no upstreams")
		return nil, errProbeUnreachable
	}
	if got := p.probe(); got != nil {
		t.Fatalf("probe() = %v, want nil", got)
	}
}

func TestProbePriority(t *testing.T) {
	first := &url.URL{Scheme: "http", Host: "first.invalid:8080"}
	second := &url.URL{Scheme: "http", Host: "second.invalid:8080"}
	third := &url.URL{Scheme: "http", Host: "third.invalid:8080"}
	for _, tc := range []struct {
		name        string
		unreachable string
		want        *url.URL
		wantDials   []string
	}{
		{name: "first wins", want: first, wantDials: []string{first.Host}},
		{name: "fallback", unreachable: first.Host, want: second, wantDials: []string{first.Host, second.Host}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const timeout = time.Second
			p := newProber([]*url.URL{first, second, third}, time.Minute, timeout)
			p.now = func() time.Time { return time.Unix(0, 0) }
			conn := &probeTestConn{}
			var dialed []string
			p.dial = func(network, addr string, gotTimeout time.Duration) (net.Conn, error) {
				if !p.mu.TryLock() {
					t.Fatal("probe held its mutex while dialing")
				}
				p.mu.Unlock()
				dialed = append(dialed, addr)
				if network != "tcp" || gotTimeout != timeout {
					t.Errorf("dial(%q, %q, %v), want tcp with timeout %v", network, addr, gotTimeout, timeout)
				}
				if addr == tc.unreachable {
					return nil, errProbeUnreachable
				}
				return conn, nil
			}
			assertProbeUpstream(t, p.probe(), tc.want)
			if !slices.Equal(dialed, tc.wantDials) {
				t.Errorf("dialed %v, want %v", dialed, tc.wantDials)
			}
			if conn.closes != 1 {
				t.Errorf("probe closed its successful connection %d times, want 1", conn.closes)
			}
		})
	}
}

func TestProbeCachesUnreachableUpstreams(t *testing.T) {
	first := &url.URL{Scheme: "http", Host: "first.invalid:8080"}
	second := &url.URL{Scheme: "http", Host: "second.invalid:8080"}
	const ttl = time.Minute
	now := time.Unix(0, 0)
	p := newProber([]*url.URL{first, second}, ttl, time.Second)
	p.now = func() time.Time { return now }
	var dialed []string
	p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errProbeUnreachable
	}

	if got := p.probe(); got != nil {
		t.Fatalf("initial probe() = %v, want nil", got)
	}
	now = now.Add(ttl - time.Nanosecond)
	if got := p.probe(); got != nil {
		t.Fatalf("cached probe() = %v, want nil", got)
	}
	if want := []string{first.Host, second.Host}; !slices.Equal(dialed, want) {
		t.Fatalf("dialed before expiry %v, want %v", dialed, want)
	}

	now = now.Add(time.Nanosecond)
	if got := p.probe(); got != nil {
		t.Fatalf("expired probe() = %v, want nil", got)
	}
	if want := []string{first.Host, second.Host, first.Host, second.Host}; !slices.Equal(dialed, want) {
		t.Errorf("dialed after expiry %v, want %v", dialed, want)
	}
}

func TestProbeCacheTTLStartsAtCompletion(t *testing.T) {
	upstream := &url.URL{Scheme: "http", Host: "proxy.invalid:8080"}
	const ttl = time.Minute
	now := time.Unix(0, 0)
	p := newProber([]*url.URL{upstream}, ttl, time.Second)
	p.now = func() time.Time { return now }
	dials := 0
	p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dials++
		now = now.Add(2 * ttl)
		return &probeTestConn{}, nil
	}

	cached := p.probe()
	assertProbeUpstream(t, cached, upstream)
	now = now.Add(ttl - time.Nanosecond)
	if got := p.probe(); got != cached || dials != 1 {
		t.Fatalf("just before expiry, probe() = %p with %d dials, want cached %p with 1 dial", got, dials, cached)
	}
	now = now.Add(time.Nanosecond)
	assertProbeUpstream(t, p.probe(), upstream)
	if dials != 2 {
		t.Errorf("dials at expiry = %d, want 2", dials)
	}
}

func TestProbeCoalescesConcurrentCacheMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const callers = 20
		const ttl = time.Minute
		first := &url.URL{Scheme: "http", Host: "first.invalid:8080"}
		second := &url.URL{Scheme: "http", Host: "second.invalid:8080"}
		now := time.Unix(0, 0)
		p := newProber([]*url.URL{first, second}, ttl, time.Second)
		p.now = func() time.Time { return now }
		release := make(chan struct{})
		var firstDials, secondDials atomic.Int32
		p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
			if addr == first.Host {
				if firstDials.Add(1) == 1 {
					return &probeTestConn{}, nil
				}
				<-release
				return nil, errProbeUnreachable
			}
			secondDials.Add(1)
			return &probeTestConn{}, nil
		}
		assertProbeUpstream(t, p.probe(), first)
		now = now.Add(ttl)

		start := make(chan struct{})
		results := make(chan *url.URL, callers)
		for range callers {
			go func() {
				<-start
				results <- p.probe()
			}()
		}
		close(start)
		synctest.Wait()
		firstDialsWhileBlocked := firstDials.Load()
		close(release)
		synctest.Wait()

		if firstDialsWhileBlocked != 2 || firstDials.Load() != 2 || secondDials.Load() != 1 {
			t.Errorf("dials = %d first while blocked, then %d first and %d second total, want 2, 2, 1", firstDialsWhileBlocked, firstDials.Load(), secondDials.Load())
		}
		if got := len(results); got != callers {
			t.Fatalf("got %d results, want %d", got, callers)
		}
		chosen := <-results
		assertProbeUpstream(t, chosen, second)
		for i := 1; i < callers; i++ {
			if got := <-results; got != chosen {
				t.Errorf("caller %d got %p, want shared result %p", i, got, chosen)
			}
		}
	})
}

func TestProbeInvalidation(t *testing.T) {
	first := &url.URL{Scheme: "http", Host: "first.invalid:8080"}
	second := &url.URL{Scheme: "http", Host: "second.invalid:8080"}
	const ttl = time.Minute
	now := time.Unix(0, 0)
	p := newProber([]*url.URL{first, second}, ttl, time.Second)
	p.now = func() time.Time { return now }
	firstReachable := true
	dials := 0
	p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dials++
		if addr == first.Host && !firstReachable {
			return nil, errProbeUnreachable
		}
		return &probeTestConn{}, nil
	}

	cached := p.probe()
	assertProbeUpstream(t, cached, first)
	p.invalidate(second)
	if got := p.probe(); got != cached || dials != 1 {
		t.Fatalf("invalidating a different upstream returned %p with %d dials, want cached %p with 1 dial", got, dials, cached)
	}

	p.invalidate(cached)
	refreshed := p.probe()
	assertProbeUpstream(t, refreshed, first)
	if dials != 2 {
		t.Fatalf("dials after invalidating the cached upstream = %d, want 2", dials)
	}

	p.invalidate(cached)
	if got := p.probe(); got != refreshed || dials != 2 {
		t.Fatalf("stale invalidation returned %p with %d dials, want newer selection of the same upstream %p with 2 dials", got, dials, refreshed)
	}

	firstReachable = false
	now = now.Add(ttl)
	replacement := p.probe()
	assertProbeUpstream(t, replacement, second)
	p.invalidate(refreshed)
	if got := p.probe(); got != replacement || dials != 4 {
		t.Errorf("stale invalidation returned %p with %d dials, want replacement %p with 4 dials", got, dials, replacement)
	}
}

func TestProbeDisablesCacheForNonpositiveTTL(t *testing.T) {
	upstream := &url.URL{Scheme: "http", Host: "proxy.invalid:8080"}
	for _, ttl := range []time.Duration{0, -time.Second} {
		t.Run(ttl.String(), func(t *testing.T) {
			p := newProber([]*url.URL{upstream}, ttl, time.Second)
			p.now = func() time.Time { return time.Unix(0, 0) }
			dials := 0
			p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
				dials++
				return &probeTestConn{}, nil
			}

			for range 2 {
				assertProbeUpstream(t, p.probe(), upstream)
			}
			if dials != 2 {
				t.Errorf("dials = %d, want 2", dials)
			}
		})
	}
}

func TestNewProberCopiesUpstreamSlice(t *testing.T) {
	first := &url.URL{Scheme: "http", Host: "first.invalid:8080"}
	second := &url.URL{Scheme: "http", Host: "second.invalid:8080"}
	upstreams := []*url.URL{first}
	p := newProber(upstreams, time.Minute, time.Second)
	p.now = func() time.Time { return time.Unix(0, 0) }
	p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return &probeTestConn{}, nil
	}
	upstreams[0] = second
	assertProbeUpstream(t, p.probe(), first)
}

func TestProbePanicReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &url.URL{Scheme: "http", Host: "proxy.invalid:8080"}
		p := newProber([]*url.URL{upstream}, time.Minute, time.Second)
		p.now = func() time.Time { return time.Unix(0, 0) }
		const dialPanic = "dial panicked"
		entered := make(chan struct{})
		release := make(chan struct{})
		var dials atomic.Int32
		p.dial = func(network, addr string, timeout time.Duration) (net.Conn, error) {
			if dials.Add(1) == 1 {
				close(entered)
				<-release
				panic(dialPanic)
			}
			return &probeTestConn{}, nil
		}

		panicValue := make(chan any, 1)
		go func() {
			defer func() { panicValue <- recover() }()
			p.probe()
		}()
		<-entered
		waiter := make(chan *url.URL, 1)
		go func() { waiter <- p.probe() }()
		synctest.Wait()
		close(release)
		synctest.Wait()

		if got := <-panicValue; got != dialPanic {
			t.Errorf("leader recovered %v, want %q", got, dialPanic)
		}
		select {
		case got := <-waiter:
			if got != nil {
				t.Errorf("waiter received %v after panic, want nil", got)
			}
		default:
			t.Fatal("waiter did not return after panic")
		}
		assertProbeUpstream(t, p.probe(), upstream)
		if got := dials.Load(); got != 2 {
			t.Errorf("dials = %d, want 2", got)
		}
	})
}
