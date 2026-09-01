package main

import (
	"bufio"
	"flag"
	"fmt"
	"gateway/parse"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

func upstreamAcceptConnect(conn net.Conn, target string) bool {
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: target},
		Host:   target,
	}
	if err := req.Write(conn); err != nil { // send the CONNECT request first
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func relay(client, upstream net.Conn) {
	defer client.Close()
	defer upstream.Close()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		io.Copy(client, upstream)
		if tc, ok := client.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()

	go func() {
		defer wg.Done()
		io.Copy(upstream, client)
		if tu, ok := upstream.(*net.TCPConn); ok {
			tu.CloseWrite()
		}
	}()

	wg.Wait()
}

func connectUpstream(u *url.URL) (net.Conn, error) {
	return net.DialTimeout("tcp", u.Host, connectTimeout)
}

func main() {
	port := flag.Int("port", 7898, "listen port")
	upstreamsFlag := flag.String("upstream", "http://127.0.0.1:7897,http://127.0.0.1:7890", "comma-separated upstream proxies")
	ttl := flag.Float64("ttl", 3.0, "probe cache ttl seconds")
	logPath := flag.String("log", os.ExpandEnv("$HOME/.local/var/auto-proxy-gateway.log"), "log file")
	foreground := flag.Bool("foreground", false, "mirror logs to stdout")
	flag.Parse()

	upstreams, err := parse.ParseUpstreams(*upstreamsFlag)
	if err != nil {
		log.Fatal(err)
	}

	p = newProber(upstreams, time.Duration(*ttl*float64(time.Second)), time.Second)
	l = &logger{path: *logPath, foreground: *foreground}

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()
	fmt.Printf("auto-proxy-gateway listening on 127.0.0.1:%d\n", *port)

	for {
		conn, err := ln.Accept()
		if err != nil {
			continue
		}
		go handleConn(conn)
	}
}
