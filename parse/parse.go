package parse

import (
	"fmt"
	"net/url"
	"strings"
)

func ParseUpstreams(text string) ([]*url.URL, error) {
	var result []*url.URL
	for _, u := range strings.Split(text, ",") {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if !strings.Contains(u, "://") {
			u = "http://" + u
		}
		uu, err := url.Parse(u)
		if err != nil || uu.Host == "" {
			return nil, fmt.Errorf("invalid upstream %q", u)
		}
		result = append(result, uu)
	}
	return result, nil
}
