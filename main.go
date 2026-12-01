package main

import (
	"flag"
	"fmt"
	"gateway/parse"
	"log"
	"net"
	"os"
	"time"
)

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

	gw := &gateway{
		prober:            newProber(upstreams, time.Duration(*ttl*float64(time.Second)), time.Second),
		logger:            &logger{path: *logPath, foreground: *foreground},
		dial:              net.DialTimeout,
		connectTimeout:    defaultConnectTimeout,
		readHeaderTimeout: defaultReadHeaderTimeout,
	}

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
		go gw.handleConn(conn)
	}
}
