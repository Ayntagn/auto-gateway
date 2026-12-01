package main

import (
	"net"
	"net/url"
	"slices"
	"sync"
	"time"
)

type probeCall struct {
	done   chan struct{}
	chosen *url.URL
	at     time.Time
}

type prober struct {
	upstreams []*url.URL
	ttl       time.Duration
	probeTO   time.Duration
	dial      func(network, addr string, timeout time.Duration) (net.Conn, error)
	now       func() time.Time

	mu       sync.Mutex
	last     *probeCall
	inFlight *probeCall
}

func newProber(upstreams []*url.URL, ttl, probeTO time.Duration) *prober {
	return &prober{
		upstreams: slices.Clone(upstreams),
		ttl:       ttl,
		probeTO:   probeTO,
		dial:      net.DialTimeout,
		now:       time.Now,
	}
}

func (p *prober) probe() *url.URL {
	if len(p.upstreams) == 0 {
		return nil
	}

	call, started := p.beginProbe()
	if !started {
		// A cached call is already done. An in-flight call publishes on close.
		<-call.done
		return call.chosen
	}

	completed := false
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if completed && p.ttl > 0 {
			p.last = call
		}
		p.inFlight = nil
		close(call.done)
	}()

	var chosen *url.URL
	for _, u := range p.upstreams {
		conn, err := p.dial("tcp", u.Host, p.probeTO)
		if err != nil {
			continue
		}
		conn.Close()
		// Use a new pointer for each probe so late failures cannot invalidate a newer result.
		selected := *u
		chosen = &selected
		break
	}

	if p.ttl > 0 {
		call.at = p.now()
	}
	call.chosen = chosen
	completed = true
	return chosen
}

func (p *prober) beginProbe() (*probeCall, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.inFlight != nil {
		return p.inFlight, false
	}
	if p.last != nil && p.ttl > 0 && p.now().Sub(p.last.at) < p.ttl {
		return p.last, false
	}
	p.last = nil
	p.inFlight = &probeCall{done: make(chan struct{})}
	return p.inFlight, true
}

// invalidate clears the cached selection only for the probe that returned failed.
func (p *prober) invalidate(failed *url.URL) {
	if failed == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last != nil && p.last.chosen == failed {
		p.last = nil
	}
}
