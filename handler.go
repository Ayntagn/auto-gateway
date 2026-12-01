package main

import (
	"bufio"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultConnectTimeout    = 5 * time.Second
	defaultReadHeaderTimeout = 30 * time.Second

	badRequestResponse = "HTTP/1.1 400 Bad Request\r\n\r\n"
	badGatewayResponse = "HTTP/1.1 502 Bad Gateway\r\n\r\n"
)

type gateway struct {
	prober            *prober
	logger            *logger
	dial              func(network, addr string, timeout time.Duration) (net.Conn, error)
	connectTimeout    time.Duration
	readHeaderTimeout time.Duration
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) {
	return c.br.Read(b)
}

func (c *bufferedConn) CloseWrite() error {
	if conn, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return conn.CloseWrite()
	}
	return errors.ErrUnsupported
}

func (g *gateway) handleConn(conn net.Conn) {
	var requestBody io.ReadCloser
	defer func() {
		conn.Close()
		if requestBody != nil {
			requestBody.Close()
		}
	}()

	if err := conn.SetReadDeadline(time.Now().Add(g.readHeaderTimeout)); err != nil {
		return
	}
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		var netErr net.Error
		if !errors.Is(err, io.EOF) && !(errors.As(err, &netErr) && netErr.Timeout()) {
			io.WriteString(conn, badRequestResponse)
		}
		return
	}
	conn.SetReadDeadline(time.Time{})

	if req.Method == http.MethodConnect {
		if req.URL.User != nil || req.URL.Path != "" || req.URL.ForceQuery || req.URL.RawQuery != "" {
			io.WriteString(conn, badRequestResponse)
			return
		}
		clientConn := &bufferedConn{Conn: conn, br: br}
		g.handleConnect(clientConn, req.URL.Host)
		return
	}

	// Request.Write closes its Body even on a write error. Closing the
	// original body after the connection prevents a drain of an unfinished upload.
	requestBody = req.Body
	if requestBody != http.NoBody {
		req.Body = io.NopCloser(requestBody)
	}
	g.handleHTTP(conn, req)
}

func (g *gateway) handleConnect(conn net.Conn, target string) {
	host, port, err := net.SplitHostPort(target)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || portNumber == 0 {
		io.WriteString(conn, badRequestResponse)
		return
	}
	addr := net.JoinHostPort(host, port)

	peer, upstream := g.dialUpstream()
	route := "proxy"
	if peer != nil {
		if tunnel, ok := g.upstreamAcceptConnect(peer, upstream, addr); ok {
			peer = tunnel
		} else {
			peer.Close()
			g.prober.invalidate(upstream)
			peer = nil
		}
	}
	if peer == nil {
		route = "direct"
		peer, err = g.dialTCP(addr)
		if err != nil {
			g.badGateway(conn, route, target)
			return
		}
	}

	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		peer.Close()
		return
	}
	g.log(route, target, "200")
	relay(conn, peer)
}

func (g *gateway) upstreamAcceptConnect(conn net.Conn, upstream *url.URL, target string) (net.Conn, bool) {
	if err := conn.SetDeadline(time.Now().Add(g.connectTimeout)); err != nil {
		return nil, false
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: target},
		Host:   target,
	}
	setProxyAuthorization(req, upstream.User)
	if err := req.Write(conn); err != nil {
		return nil, false
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	// Once the tunnel is established, everything after the headers is tunnel data.
	conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, br: br}, true
}

func (g *gateway) handleHTTP(conn net.Conn, req *http.Request) {
	target := req.URL.Host
	if target == "" {
		target = req.Host
	}
	if target == "" {
		io.WriteString(conn, badRequestResponse)
		return
	}
	if req.Host == "" {
		req.Host = target
	}
	req.Close = true // Handle one request per client connection.

	peer, upstream := g.dialUpstream()
	route := "proxy"
	writeRequest := req.WriteProxy
	if peer != nil {
		setProxyAuthorization(req, upstream.User)
		if req.URL.Scheme == "" {
			req.URL.Scheme = "http"
		}
	} else {
		route = "direct"
		defaultPort := "80"
		if req.URL.Scheme == "https" {
			defaultPort = "443"
		}

		var err error
		peer, err = g.dialTCP(ensureDefaultPort(target, defaultPort))
		if err != nil {
			g.badGateway(conn, route, target)
			return
		}
		stripOriginHopHeaders(req)
		req.RequestURI = ""
		req.URL.Scheme = ""
		writeRequest = req.Write
	}

	var resp *http.Response
	err := writeRequest(httpRequestWriter{conn: peer, timeout: g.connectTimeout})
	if err == nil {
		peer.SetWriteDeadline(time.Time{})
		err = peer.SetReadDeadline(time.Now().Add(g.readHeaderTimeout))
		if err == nil {
			resp, err = http.ReadResponse(bufio.NewReader(peer), req)
		}
	}
	if err != nil {
		peer.Close()
		if upstream != nil {
			g.prober.invalidate(upstream)
		}
		g.badGateway(conn, route, target)
		return
	}
	peer.SetReadDeadline(time.Time{})

	// Keep response body cleanup under the handler's control for failed writes.
	defer func(body io.ReadCloser) {
		peer.Close()
		body.Close()
	}(resp.Body)
	if resp.Body != http.NoBody {
		resp.Body = io.NopCloser(resp.Body)
	}
	if err := resp.Write(conn); err == nil {
		g.log(route, target, strconv.Itoa(resp.StatusCode))
	}
}

// Bound each upstream write while allowing long uploads that keep making progress.
type httpRequestWriter struct {
	conn    net.Conn
	timeout time.Duration
}

func (w httpRequestWriter) Write(p []byte) (int, error) {
	if err := w.conn.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil {
		return 0, err
	}
	return w.conn.Write(p)
}

func (g *gateway) dialTCP(addr string) (net.Conn, error) {
	conn, err := g.dial("tcp", addr, g.connectTimeout)
	if err != nil && conn != nil {
		conn.Close()
	}
	return conn, err
}

func (g *gateway) dialUpstream() (net.Conn, *url.URL) {
	if g.prober == nil {
		return nil, nil
	}
	upstream := g.prober.probe()
	if upstream == nil {
		return nil, nil
	}
	conn, err := g.dialTCP(upstream.Host)
	if err != nil {
		g.prober.invalidate(upstream)
		return nil, nil
	}
	return conn, upstream
}

func ensureDefaultPort(target, defaultPort string) string {
	if host, port, err := net.SplitHostPort(target); err == nil {
		if port != "" {
			return target
		}
		return net.JoinHostPort(host, defaultPort)
	}
	if strings.HasPrefix(target, "[") && strings.HasSuffix(target, "]") {
		target = target[1 : len(target)-1]
	}
	return net.JoinHostPort(target, defaultPort)
}

func stripOriginHopHeaders(req *http.Request) {
	for _, value := range req.Header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			req.Header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{
		"Connection", "Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate",
		"Keep-Alive", "TE", "Trailer", "Upgrade",
	} {
		req.Header.Del(name)
	}
	// Request.Write re-encodes chunked bodies using req.TransferEncoding.
	req.Trailer = nil
}

func setProxyAuthorization(req *http.Request, user *url.Userinfo) {
	if user == nil || len(req.Header.Values("Proxy-Authorization")) != 0 {
		return
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	password, _ := user.Password()
	credentials := base64.StdEncoding.EncodeToString([]byte(user.Username() + ":" + password))
	req.Header.Set("Proxy-Authorization", "Basic "+credentials)
}

func (g *gateway) badGateway(conn net.Conn, route, target string) {
	io.WriteString(conn, badGatewayResponse)
	g.log(route, target, "502")
}

func (g *gateway) log(route, target, status string) {
	if g.logger != nil {
		g.logger.log(route, target, status)
	}
}

func relay(client, upstream net.Conn) {
	defer client.Close()
	defer upstream.Close()

	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err == nil {
			if writer, ok := dst.(interface{ CloseWrite() error }); ok && writer.CloseWrite() == nil {
				return
			}
		}
		// Unblock the other copy after an error or when half-closing is unavailable.
		client.Close()
		upstream.Close()
	}
	var wg sync.WaitGroup
	wg.Go(func() { copyHalf(upstream, client) })
	copyHalf(client, upstream)
	wg.Wait()
}
