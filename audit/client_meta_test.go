package audit

import (
	"context"
	"testing"
)

func TestParseDeviceSummary(t *testing.T) {
	cases := []struct {
		ua   string
		want string
	}{
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36", "Chrome · Windows"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36 Edg/125.0.0.0", "Edge · Windows"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1", "Safari · iPhone"},
		{"Mozilla/5.0 (X11; Ubuntu; Linux x86_64; rv:126.0) Gecko/20100101 Firefox/126.0", "Firefox · Linux"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ParseDeviceSummary(tc.ua); got != tc.want {
			t.Fatalf("ParseDeviceSummary(%q) = %q, want %q", tc.ua, got, tc.want)
		}
	}
}

func TestResolveClientHost(t *testing.T) {
	orig := lookupAddrFunc
	t.Cleanup(func() {
		lookupAddrFunc = orig
		hostCacheMu.Lock()
		hostCache = make(map[string]cachedHost)
		hostCacheMu.Unlock()
	})

	calls := 0
	lookupAddrFunc = func(_ context.Context, ip string) ([]string, error) {
		calls++
		if ip == "10.20.30.40" {
			return []string{"pc-sdm-04.pusri.co.id."}, nil
		}
		return nil, nil
	}

	if got := ResolveClientHost("10.20.30.40"); got != "pc-sdm-04.pusri.co.id" {
		t.Fatalf("ResolveClientHost = %q, want pc-sdm-04.pusri.co.id", got)
	}
	if got := ResolveClientHost("10.20.30.40"); got != "pc-sdm-04.pusri.co.id" {
		t.Fatalf("cached ResolveClientHost = %q, want pc-sdm-04.pusri.co.id", got)
	}
	if calls != 1 {
		t.Fatalf("expected 1 DNS lookup due to cache, got %d", calls)
	}
	if got := ResolveClientHost("unknown"); got != "" {
		t.Fatalf("ResolveClientHost(unknown) = %q, want empty", got)
	}
}
