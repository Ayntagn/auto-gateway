package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func newHandlerTestPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() {
		left.Close()
		right.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	if err := left.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := right.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	return left, right
}

func startHandlerTest(t *testing.T, g *gateway) net.Conn {
	t.Helper()
	client, handler := newHandlerTestPipe(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.handleConn(handler)
	}()
	t.Cleanup(func() {
		client.Close()
		handler.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("connection handler did not return")
		}
	})
	return client
}

const connectTestTarget = "service.invalid:443"

func writeHandlerTestBytes(t *testing.T, w io.Writer, data string) {
	t.Helper()
	if _, err := io.WriteString(w, data); err != nil {
		t.Fatalf("write %q: %v", data, err)
	}
}

func readConnectTestBytes(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(r, got); err != nil {
		t.Fatalf("read %q: got %q: %v", want, got, err)
	}
	if string(got) != want {
		t.Errorf("read %q, want %q", got, want)
	}
}

func readConnectTestStatus(t *testing.T, r *bufio.Reader, want int) {
	t.Helper()
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("CONNECT status = %d, want %d", resp.StatusCode, want)
	}
	// For a successful CONNECT, subsequent bytes are read through r as tunnel data.
}

func expectConnectTestEOF(t *testing.T, r io.Reader) {
	t.Helper()
	if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("read after peer closed = (%d, %v), want (0, EOF)", n, err)
	}
}

func newHandlerTestProber(upstream *url.URL) *prober {
	p := newProber([]*url.URL{upstream}, time.Minute, time.Second)
	p.now = func() time.Time { return time.Unix(0, 0) }
	p.dial = func(string, string, time.Duration) (net.Conn, error) {
		conn, peer := net.Pipe()
		peer.Close()
		return conn, nil
	}
	return p
}

func TestConnectUpstreamPreservesPipelinedBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &url.URL{Scheme: "http", Host: "proxy.invalid:8080", User: url.UserPassword("user", "pass")}
		upstream, server := newHandlerTestPipe(t)
		g := &gateway{
			prober:            newHandlerTestProber(u),
			connectTimeout:    time.Second,
			readHeaderTimeout: time.Second,
			dial: func(network, addr string, timeout time.Duration) (net.Conn, error) {
				if network != "tcp" || addr != u.Host || timeout != time.Second {
					t.Errorf("dial(%q, %q, %v), want tcp %q with 1s timeout", network, addr, timeout, u.Host)
				}
				return upstream, nil
			},
		}
		client := startHandlerTest(t, g)
		const clientEarly = "\x16\x03\x01early client data"
		const serverEarly = "\x16\x03\x03early server data"
		writeHandlerTestBytes(t, client, "CONNECT "+connectTestTarget+" HTTP/1.1\r\nHost: "+connectTestTarget+"\r\n\r\n"+clientEarly)

		upstreamReader := bufio.NewReader(server)
		req, err := http.ReadRequest(upstreamReader)
		if err != nil {
			t.Fatalf("read upstream CONNECT: %v", err)
		}
		if req.Method != http.MethodConnect || req.RequestURI != connectTestTarget {
			t.Errorf("upstream request = %s %s, want CONNECT %s", req.Method, req.RequestURI, connectTestTarget)
		}
		if got := req.Header.Get("Proxy-Authorization"); got != "Basic dXNlcjpwYXNz" {
			t.Errorf("upstream Proxy-Authorization = %q, want Basic auth for user:pass", got)
		}
		writeHandlerTestBytes(t, server, "HTTP/1.1 200 Connection Established\r\nContent-Length: 1024\r\n\r\n"+serverEarly)

		clientReader := bufio.NewReader(client)
		readConnectTestStatus(t, clientReader, http.StatusOK)
		readConnectTestBytes(t, clientReader, serverEarly)
		readConnectTestBytes(t, upstreamReader, clientEarly)

		// Advance past the handshake deadlines before relaying more data.
		time.Sleep(2 * time.Second)
		writeHandlerTestBytes(t, client, "ping")
		readConnectTestBytes(t, upstreamReader, "ping")
		writeHandlerTestBytes(t, server, "ping")
		readConnectTestBytes(t, clientReader, "ping")

		client.Close()
		expectConnectTestEOF(t, upstreamReader)
	})
}

func TestConnectFallsBackAndInvalidatesUpstream(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rejected bool
	}{
		{name: "upstream rejects CONNECT", rejected: true},
		{name: "upstream dial fails"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &url.URL{Scheme: "http", Host: "proxy.invalid:8080"}
			p := newHandlerTestProber(u)
			selected := p.probe()
			assertProbeUpstream(t, selected, u)
			upstream, proxy := newHandlerTestPipe(t)
			direct, origin := newHandlerTestPipe(t)
			g := &gateway{
				prober:            p,
				connectTimeout:    time.Second,
				readHeaderTimeout: time.Second,
				dial: func(network, addr string, timeout time.Duration) (net.Conn, error) {
					switch addr {
					case u.Host:
						if tc.rejected {
							return upstream, nil
						}
						return upstream, errors.New("upstream dial failed")
					case connectTestTarget:
						return direct, nil
					default:
						t.Errorf("unexpected dial: %q %q %v", network, addr, timeout)
						return nil, errors.New("unexpected dial")
					}
				},
			}
			client := startHandlerTest(t, g)
			writeHandlerTestBytes(t, client, "CONNECT "+connectTestTarget+" HTTP/1.1\r\nHost: "+connectTestTarget+"\r\n\r\n")
			if tc.rejected {
				if _, err := http.ReadRequest(bufio.NewReader(proxy)); err != nil {
					t.Fatalf("read upstream CONNECT: %v", err)
				}
				writeHandlerTestBytes(t, proxy, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
			}
			readConnectTestStatus(t, bufio.NewReader(client), http.StatusOK)
			expectConnectTestEOF(t, proxy)
			writeHandlerTestBytes(t, client, "direct")
			readConnectTestBytes(t, origin, "direct")
			if got := p.probe(); got == selected {
				t.Error("failed upstream selection was still cached")
			}
			client.Close()
			expectConnectTestEOF(t, origin)
		})
	}
}

func TestConnectDirectDialFailure(t *testing.T) {
	g := &gateway{
		prober:            newProber(nil, time.Minute, time.Second),
		connectTimeout:    time.Second,
		readHeaderTimeout: time.Second,
		dial: func(network, addr string, timeout time.Duration) (net.Conn, error) {
			if network != "tcp" || addr != connectTestTarget || timeout != time.Second {
				t.Errorf("dial(%q, %q, %v), want tcp %q with 1s timeout", network, addr, timeout, connectTestTarget)
			}
			return nil, errors.New("direct dial failed")
		},
	}
	client := startHandlerTest(t, g)
	writeHandlerTestBytes(t, client, "CONNECT "+connectTestTarget+" HTTP/1.1\r\nHost: "+connectTestTarget+"\r\n\r\n")
	readConnectTestStatus(t, bufio.NewReader(client), http.StatusBadGateway)
}

func TestConnectRejectsInvalidTargets(t *testing.T) {
	for _, target := range []string{"service.invalid", "service.invalid:", "service.invalid:0", "service.invalid:65536", "service.invalid:abc", ":443", "user@service.invalid:443", "service.invalid:443/path"} {
		t.Run(target, func(t *testing.T) {
			g := &gateway{
				prober:            newProber(nil, time.Minute, time.Second),
				connectTimeout:    time.Second,
				readHeaderTimeout: time.Second,
				dial: func(network, addr string, timeout time.Duration) (net.Conn, error) {
					t.Errorf("dial attempted for invalid CONNECT target: %q %q %v", network, addr, timeout)
					return nil, errors.New("unexpected dial")
				},
			}
			client := startHandlerTest(t, g)
			writeHandlerTestBytes(t, client, "CONNECT "+target+" HTTP/1.1\r\nHost: service.invalid\r\n\r\n")
			readConnectTestStatus(t, bufio.NewReader(client), http.StatusBadRequest)
		})
	}
}

// Two in-memory pipes allow one direction to close without stopping the other.
type relayTestHalfConn struct {
	net.Conn
	writer net.Conn
}

func (c *relayTestHalfConn) Write(p []byte) (int, error) { return c.writer.Write(p) }
func (c *relayTestHalfConn) CloseWrite() error           { return c.writer.Close() }
func (c *relayTestHalfConn) Close() error {
	c.Conn.Close()
	return c.writer.Close()
}

func newRelayTestHalfPipe(t *testing.T) (*relayTestHalfConn, *relayTestHalfConn) {
	leftReader, rightWriter := newHandlerTestPipe(t)
	rightReader, leftWriter := newHandlerTestPipe(t)
	return &relayTestHalfConn{Conn: leftReader, writer: leftWriter},
		&relayTestHalfConn{Conn: rightReader, writer: rightWriter}
}

func TestRelayPreservesHalfClose(t *testing.T) {
	client, clientRelay := newRelayTestHalfPipe(t)
	upstream, upstreamRelay := newRelayTestHalfPipe(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay(
			&bufferedConn{Conn: clientRelay, br: bufio.NewReader(clientRelay)},
			&bufferedConn{Conn: upstreamRelay, br: bufio.NewReader(upstreamRelay)},
		)
	}()
	t.Cleanup(func() {
		clientRelay.Close()
		upstreamRelay.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("relay did not return")
		}
	})

	writeHandlerTestBytes(t, client, "request")
	readConnectTestBytes(t, upstream, "request")
	client.CloseWrite()
	expectConnectTestEOF(t, upstream)

	writeHandlerTestBytes(t, upstream, "response")
	readConnectTestBytes(t, client, "response")
	upstream.CloseWrite()
	expectConnectTestEOF(t, client)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not return after both peers half-closed")
	}
}
func TestHandlerHTTPViaProxy(t *testing.T) {
	for _, tt := range []struct {
		name         string
		clientHeader string
		wantAuth     string
	}{
		{"configured credentials", "", "Basic dXNlcjpwYXNz"},
		{"caller credentials", "Proxy-Authorization: Basic Y2xpZW50\r\n", "Basic Y2xpZW50"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			proxy := &url.URL{Scheme: "http", Host: "proxy.test:8080", User: url.UserPassword("user", "pass")}
			gatewaySide, peer := newHandlerTestPipe(t)
			g := newHTTPTestGateway(t, newHandlerTestProber(proxy), httpTestDial{addr: proxy.Host, conn: gatewaySide})
			client := startHandlerTest(t, g)
			writeHandlerTestBytes(t, client, "GET http://example.com/hello HTTP/1.1\r\nHost: example.com\r\n"+tt.clientHeader+"\r\n")

			req := readHandlerHTTPRequest(t, peer)
			if req.Method != "GET" || req.RequestURI != "http://example.com/hello" || req.Proto != "HTTP/1.1" {
				t.Errorf("proxy received %s %s %s", req.Method, req.RequestURI, req.Proto)
			}
			if got := req.Header.Values("Proxy-Authorization"); !slices.Equal(got, []string{tt.wantAuth}) {
				t.Errorf("Proxy-Authorization = %q, want [%q]", got, tt.wantAuth)
			}

			writeHandlerTestBytes(t, peer, "HTTP/1.1 201 Created\r\nContent-Length: 5\r\n\r\nproxy")
			readHandlerHTTPResponse(t, client, http.StatusCreated, "proxy")
		})
	}
}

func TestHandlerHTTPDirect(t *testing.T) {
	for _, tt := range []struct {
		name, requestURI, host, addr string
		failProxyDial                bool
	}{
		{"domain", "http://example.com/hello?x=1", "example.com", "example.com:80", false},
		{"IPv6", "/hello?x=1", "[::1]", "[::1]:80", false},
		{"HTTPS port", "https://example.com/hello?x=1", "example.com", "example.com:443", false},
		{"proxy dial failure", "http://example.com/hello?x=1", "example.com", "example.com:80", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gatewaySide, origin := newHandlerTestPipe(t)
			var p *prober
			var dials []httpTestDial
			if tt.failProxyDial {
				proxy := &url.URL{Scheme: "http", Host: "proxy.test:8080", User: url.UserPassword("user", "pass")}
				p = newHandlerTestProber(proxy)
				dials = append(dials, httpTestDial{addr: proxy.Host, err: errors.New("proxy unavailable")})
			}
			dials = append(dials, httpTestDial{addr: tt.addr, conn: gatewaySide})
			client := startHandlerTest(t, newHTTPTestGateway(t, p, dials...))
			writeHandlerTestBytes(t, client, "GET "+tt.requestURI+" HTTP/1.1\r\nHost: "+tt.host+"\r\n"+
				"Proxy-Connection: keep-alive\r\nProxy-Authorization: Basic Y2xpZW50\r\n"+
				"Proxy-Authenticate: Basic\r\nKeep-Alive: timeout=5\r\nTE: trailers\r\n"+
				"Connection: keep-alive, x-remove\r\nConnection: X-Also-Remove\r\n"+
				"X-Remove: one\r\nX-Also-Remove: two\r\nAuthorization: Bearer origin\r\n\r\n")

			req := readHandlerHTTPRequest(t, origin)
			if req.Method != "GET" || req.RequestURI != "/hello?x=1" || req.Proto != "HTTP/1.1" || req.Host != tt.host {
				t.Errorf("origin received %s %s %s with Host %q, want GET /hello?x=1 HTTP/1.1 with Host %q",
					req.Method, req.RequestURI, req.Proto, req.Host, tt.host)
			}
			for _, key := range []string{"Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Keep-Alive", "TE", "X-Remove", "X-Also-Remove"} {
				if got := req.Header.Values(key); len(got) != 0 {
					t.Errorf("origin received %s: %q", key, got)
				}
			}
			if got := req.Header.Get("Authorization"); got != "Bearer origin" {
				t.Errorf("origin Authorization = %q, want Bearer origin", got)
			}

			writeHandlerTestBytes(t, origin, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\norigin")
			readHandlerHTTPResponse(t, client, http.StatusOK, "origin")
			if p != nil {
				assertHTTPTestProxyInvalidated(t, p)
			}
		})
	}
}

func TestHandlerHTTPDirectChunkedBody(t *testing.T) {
	gatewaySide, origin := newHandlerTestPipe(t)
	g := newHTTPTestGateway(t, nil, httpTestDial{addr: "example.com:80", conn: gatewaySide})
	client := startHandlerTest(t, g)
	writeHandlerTestBytes(t, client, "POST /upload HTTP/1.1\r\nHost: example.com\r\n"+
		"Transfer-Encoding: chunked\r\nTrailer: X-Checksum\r\n\r\n"+
		"5\r\nhello\r\n0\r\nX-Checksum: client-only\r\n\r\n")

	req := readHandlerHTTPRequest(t, origin)
	if !slices.Equal(req.TransferEncoding, []string{"chunked"}) {
		t.Errorf("origin transfer encoding = %v, want [chunked]", req.TransferEncoding)
	}
	if len(req.Trailer) != 0 {
		t.Errorf("origin received trailer declaration: %v", req.Trailer)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil || string(body) != "hello" {
		t.Fatalf("origin body = %q, err = %v, want hello", body, err)
	}
	if len(req.Trailer) != 0 {
		t.Errorf("origin received trailers: %v", req.Trailer)
	}

	writeHandlerTestBytes(t, origin, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	readHandlerHTTPResponse(t, client, http.StatusOK, "")
}

func TestHandlerHTTPExchangeFailure(t *testing.T) {
	for _, tt := range []struct {
		name       string
		proxy      bool
		writeFails bool
	}{
		{"proxy write", true, true},
		{"proxy read", true, false},
		{"direct write", false, true},
		{"direct read", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var p *prober
			addr := "example.com:80"
			if tt.proxy {
				proxy := &url.URL{Scheme: "http", Host: "proxy.test:8080"}
				p = newHandlerTestProber(proxy)
				addr = proxy.Host
			}
			gatewaySide, peer := newHandlerTestPipe(t)
			if tt.writeFails {
				gatewaySide = &failingHTTPWriteConn{Conn: gatewaySide}
			}
			client := startHandlerTest(t, newHTTPTestGateway(t, p, httpTestDial{addr: addr, conn: gatewaySide}))
			if tt.writeFails {
				// The handler must send 502 without waiting for the rest of the upload.
				writeHandlerTestBytes(t, client, "POST http://example.com/upload HTTP/1.1\r\nHost: example.com\r\nContent-Length: 10\r\n\r\n")
			} else {
				writeHandlerTestBytes(t, client, "GET http://example.com/hello HTTP/1.1\r\nHost: example.com\r\n\r\n")
				readHandlerHTTPRequest(t, peer)
				peer.Close()
			}

			readHandlerHTTPResponse(t, client, http.StatusBadGateway, "")
			if p != nil {
				assertHTTPTestProxyInvalidated(t, p)
			}
		})
	}
}

func TestHandlerHTTPStalledWriteReturnsBadGateway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gatewaySide, _ := newHandlerTestPipe(t)
		if err := gatewaySide.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		g := &gateway{
			connectTimeout:    time.Second,
			readHeaderTimeout: time.Second,
			dial: func(string, string, time.Duration) (net.Conn, error) {
				return gatewaySide, nil
			},
		}
		client := startHandlerTest(t, g)
		writeHandlerTestBytes(t, client, "GET /hello HTTP/1.1\r\nHost: example.com\r\n\r\n")
		readHandlerHTTPResponse(t, client, http.StatusBadGateway, "")
	})
}

func TestHandlerHTTPMissingTarget(t *testing.T) {
	client := startHandlerTest(t, newHTTPTestGateway(t, nil))
	writeHandlerTestBytes(t, client, "GET /hello HTTP/1.1\r\n\r\n")
	readHandlerHTTPResponse(t, client, http.StatusBadRequest, "")
}

func TestEnsureDefaultPort(t *testing.T) {
	for _, tt := range []struct {
		target, port, want string
	}{
		{"192.0.2.1", "80", "192.0.2.1:80"},
		{"192.0.2.1:8080", "80", "192.0.2.1:8080"},
		{"example.com", "80", "example.com:80"},
		{"example.com:8080", "80", "example.com:8080"},
		{"[::1]", "80", "[::1]:80"},
		{"[::1]:8080", "80", "[::1]:8080"},
		{"::1", "80", "[::1]:80"},
		{"2001:db8::1234", "443", "[2001:db8::1234]:443"},
	} {
		t.Run(tt.target, func(t *testing.T) {
			if got := ensureDefaultPort(tt.target, tt.port); got != tt.want {
				t.Errorf("ensureDefaultPort(%q, %q) = %q, want %q", tt.target, tt.port, got, tt.want)
			}
		})
	}
}

type httpTestDial struct {
	addr string
	conn net.Conn
	err  error
}

func newHTTPTestGateway(t *testing.T, p *prober, dials ...httpTestDial) *gateway {
	t.Helper()
	const timeout = 5 * time.Second
	var count atomic.Int32
	t.Cleanup(func() {
		if got := int(count.Load()); got != len(dials) {
			t.Errorf("dialed %d times, want %d", got, len(dials))
		}
	})
	return &gateway{
		prober:            p,
		connectTimeout:    timeout,
		readHeaderTimeout: timeout,
		dial: func(network, addr string, gotTimeout time.Duration) (net.Conn, error) {
			index := int(count.Add(1)) - 1
			if index >= len(dials) {
				t.Errorf("unexpected dial(%q, %q, %s)", network, addr, gotTimeout)
				return nil, errors.New("unexpected dial")
			}
			want := dials[index]
			if network != "tcp" || addr != want.addr || gotTimeout != timeout {
				t.Errorf("dial(%q, %q, %s), want dial(tcp, %q, %s)", network, addr, gotTimeout, want.addr, timeout)
			}
			return want.conn, want.err
		},
	}
}

func assertHTTPTestProxyInvalidated(t *testing.T, p *prober) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last != nil {
		t.Error("failed upstream selection is still cached")
	}
}

type failingHTTPWriteConn struct{ net.Conn }

func (*failingHTTPWriteConn) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func readHandlerHTTPRequest(t *testing.T, conn net.Conn) *http.Request {
	t.Helper()
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		t.Fatalf("reading forwarded request: %v", err)
	}
	return req
}

func readHandlerHTTPResponse(t *testing.T, conn net.Conn, wantStatus int, wantBody string) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		t.Errorf("response status = %d, want %d", resp.StatusCode, wantStatus)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != wantBody {
		t.Errorf("response body = %q, err = %v, want %q", body, err, wantBody)
	}
}
