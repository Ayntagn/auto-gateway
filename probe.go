package main

import (
	"net"
	"net/url"
	"sync"
	"time"
)

type probeResult struct {
	chosen *url.URL
	at     time.Time
}

type prober struct {
	upstreams []*url.URL
	ttl       time.Duration
	probeTO   time.Duration
	mu        sync.Mutex
	last      probeResult
}

func newProber(upstreams []*url.URL, ttl, probeTO time.Duration) *prober {
	return &prober{
		upstreams: upstreams,
		ttl:       ttl,
		probeTO:   probeTO,
	}
}
func (p *prober) probe() *url.URL {
	now := time.Now()

	p.mu.Lock()
	if !p.last.at.IsZero() && now.Sub(p.last.at) < p.ttl {
		chosen := p.last.chosen
		p.mu.Unlock()
		return chosen
	}
	p.mu.Unlock()

	var chosen *url.URL

	for _, u := range p.upstreams {
		conn, err := net.DialTimeout("tcp", u.Host, p.probeTO)
		if err != nil {
			continue
		}
		conn.Close()
		chosen = u
		break
	}

	p.mu.Lock()
	p.last = probeResult{
		chosen: chosen,
		at:     now,
	}
	p.mu.Unlock()

	return chosen
}
