package parse

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

func ParseUpstreams(text string) ([]*url.URL, error) {
	var result []*url.URL
	seen := make(map[string]struct{})
	for i, entry := range strings.Split(text, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "://") {
			entry = "http://" + entry
		}
		upstream, err := url.Parse(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream %d: malformed URL", i+1)
		}
		if !strings.EqualFold(upstream.Scheme, "http") {
			return nil, fmt.Errorf("invalid upstream %d: unsupported scheme %q (expected http)", i+1, upstream.Scheme)
		}
		upstream.Scheme = "http"

		host, port, err := net.SplitHostPort(upstream.Host)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream %d: expected host:port: %w", i+1, err)
		}
		if host == "" {
			return nil, fmt.Errorf("invalid upstream %d: host is empty", i+1)
		}
		portNumber, err := strconv.ParseUint(port, 10, 16)
		if err != nil || portNumber == 0 {
			return nil, fmt.Errorf("invalid upstream %d: port must be an integer from 1 to 65535", i+1)
		}

		if upstream.Path != "" && upstream.Path != "/" {
			return nil, fmt.Errorf("invalid upstream %d: path must be empty or /", i+1)
		}
		if upstream.RawQuery != "" || upstream.ForceQuery || strings.Contains(entry, "#") {
			return nil, fmt.Errorf("invalid upstream %d: query and fragment are unsupported", i+1)
		}

		// An optional root path does not change the upstream endpoint.
		endpoint := url.URL{Scheme: upstream.Scheme, User: upstream.User, Host: upstream.Host}
		key := endpoint.String()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, upstream)
	}
	return result, nil
}
