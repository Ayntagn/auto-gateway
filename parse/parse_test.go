package parse

import (
	"strings"
	"testing"
)

func TestParseUpstreams(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "single upstream",
			input: "http://127.0.0.1:7897",
			want:  []string{"http://127.0.0.1:7897"},
		},
		{
			name:  "multiple upstreams",
			input: "http://proxy.test:1,http://127.0.0.1:65535",
			want:  []string{"http://proxy.test:1", "http://127.0.0.1:65535"},
		},
		{
			name:  "schemeless upstream",
			input: "127.0.0.1:7897",
			want:  []string{"http://127.0.0.1:7897"},
		},
		{
			name:  "whitespace and empty entries",
			input: " , 127.0.0.1:7897,\t,\n http://proxy.test:7898 , ",
			want:  []string{"http://127.0.0.1:7897", "http://proxy.test:7898"},
		},
		{
			name:  "IPv6 with and without scheme",
			input: "[::1]:7897,http://[2001:db8::1]:7898",
			want:  []string{"http://[::1]:7897", "http://[2001:db8::1]:7898"},
		},
		{
			name:  "uppercase HTTP",
			input: "HTTP://proxy.test:7897",
			want:  []string{"http://proxy.test:7897"},
		},
		{
			name:  "duplicates preserve first-seen order",
			input: "HTTP://proxy.test:7898/,127.0.0.1:7897,http://proxy.test:7898,127.0.0.1:7897",
			want:  []string{"http://proxy.test:7898/", "http://127.0.0.1:7897"},
		},
		{
			name:  "distinct hosts and ports are kept",
			input: "proxy.test:7897,proxy.test:7898,backup.test:7897",
			want:  []string{"http://proxy.test:7897", "http://proxy.test:7898", "http://backup.test:7897"},
		},
		{
			name:  "userinfo distinguishes upstreams",
			input: "http://user:one@proxy.test:7897,http://user:two@proxy.test:7897,http://user:one@proxy.test:7897,http://proxy.test:7897",
			want:  []string{"http://user:one@proxy.test:7897", "http://user:two@proxy.test:7897", "http://proxy.test:7897"},
		},
		{name: "empty input"},
		{name: "whitespace only", input: " \t\n"},
		{name: "empty entries only", input: ", ,\t,"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseUpstreams(tt.input)
			if err != nil {
				t.Fatalf("ParseUpstreams(%q) returned an error: %v", tt.input, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("ParseUpstreams(%q) returned %v, want %v", tt.input, got, tt.want)
			}
			for i, want := range tt.want {
				if got[i] == nil || got[i].String() != want {
					t.Errorf("upstream %d = %v, want %q", i, got[i], want)
				}
			}
		})
	}
}

func TestParseUpstreamsPreservesUserinfo(t *testing.T) {
	got, err := ParseUpstreams("http://proxy-user:p%40ss@127.0.0.1:7897")
	if err != nil {
		t.Fatalf("ParseUpstreams returned an error: %v", err)
	}
	if len(got) != 1 || got[0] == nil || got[0].User == nil {
		t.Fatalf("expected one upstream with userinfo, got %v", got)
	}
	user := got[0].User
	if username := user.Username(); username != "proxy-user" {
		t.Errorf("username = %q, want proxy-user", username)
	}
	if password, ok := user.Password(); !ok || password != "p@ss" {
		t.Errorf("Password() = (%q, %t), want (%q, true)", password, ok, "p@ss")
	}
}

func TestParseUpstreamsRejectsInvalidEntries(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{name: "schemeless missing port", input: "127.0.0.1"},
		{name: "missing port", input: "http://127.0.0.1"},
		{name: "empty port", input: "http://127.0.0.1:"},
		{name: "zero port", input: "http://127.0.0.1:0"},
		{name: "port out of range", input: "http://127.0.0.1:70000"},
		{name: "non-numeric port", input: "http://127.0.0.1:abc"},
		{name: "empty host", input: "http://:7897"},
		{name: "SOCKS5", input: "socks5://127.0.0.1:7890", wantErr: "unsupported scheme"},
		{name: "FTP", input: "ftp://127.0.0.1:21", wantErr: "unsupported scheme"},
		{name: "HTTPS", input: "https://127.0.0.1:7897", wantErr: "unsupported scheme"},
		{name: "malformed URL", input: "http://[::1:7897"},
		{name: "non-root path", input: "http://127.0.0.1:7897/proxy"},
		{name: "query", input: "http://127.0.0.1:7897/?proxy=true"},
		{name: "fragment", input: "http://127.0.0.1:7897/#proxy"},
		{name: "empty query", input: "http://127.0.0.1:7897?"},
		{name: "empty fragment", input: "http://127.0.0.1:7897#"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseUpstreams(tt.input)
			if err == nil {
				t.Fatalf("ParseUpstreams(%q) = %v, want an error", tt.input, got)
			}
			if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
