package main

import (
	"bufio"
	"net"
	"net/http"
	"strconv"
	"time"
)

const connectTimeout = 5 * time.Second

var (
	p *prober
	l *logger
)

func handleConn(conn net.Conn) {
	defer conn.Close()
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	if req.Method == "CONNECT" {
		handleConnect(conn, req.URL.Host) // Go puts the CONNECT target in URL.Host
		return
	}
	handleHTTP(conn, req)
}

func handleConnect(conn net.Conn, target string) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
		return
	}
	addr := net.JoinHostPort(host, port)

	if u := p.probe(); u != nil {
		uconn, err := connectUpstream(u)
		if err == nil {
			if upstreamAcceptConnect(uconn, target) {
				conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				l.log("proxy", target, "200")
				relay(conn, uconn)
				return
			}
			uconn.Close()
		}
		p.invalidate(u)
	}

	dconn, err := net.DialTimeout("tcp", addr, connectTimeout)
	if err != nil {
		conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		l.log("direct", target, "502")
		return
	}
	conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	l.log("direct", target, "200")
	relay(conn, dconn)
}

func handleHTTP(conn net.Conn, req *http.Request) {
	u := p.probe()
	var uconn net.Conn
	var err error
	if u != nil {
		uconn, err = connectUpstream(u)
		if err != nil {
			p.invalidate(u)
		}
	}
	target := req.URL.Host
	if target == "" {
		target = req.Host
	}
	route := "proxy"
	if uconn == nil { // direct: forward to the origin server, origin-form
		route = "direct"
		uconn, err = net.DialTimeout("tcp", target, connectTimeout)
		if err != nil {
			conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
			l.log("direct", target, "502")
			return
		}
		req.RequestURI = "" // must be empty: Request.Write emits "GET /path"
		req.URL.Scheme = "http"
		req.URL.Host = req.Host
	}
	defer uconn.Close()
	req.Close = true // one request per connection, like the original

	if route == "proxy" {
		// WriteProxy emits absolute-form (GET http://host/path),
		// which upstream HTTP proxies require (RFC 7230 5.3.2).
		if err := req.WriteProxy(uconn); err != nil {
			return
		}
	} else {
		if err := req.Write(uconn); err != nil { // origin-form for the origin server
			return
		}
	}

	resp, err := http.ReadResponse(bufio.NewReader(uconn), req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	resp.Write(conn)
	l.log(route, target, strconv.Itoa(resp.StatusCode))
}
