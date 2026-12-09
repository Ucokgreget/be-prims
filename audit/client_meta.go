package audit

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	hostLookupTimeout = 300 * time.Millisecond
	hostCacheTTL      = 15 * time.Minute
	hostCacheMaxSize  = 4096
)

type cachedHost struct {
	name      string
	expiresAt time.Time
}

var (
	hostCacheMu sync.Mutex
	hostCache   = make(map[string]cachedHost)

	// lookupAddrFunc allows tests to stub Reverse DNS lookups without network delay.
	lookupAddrFunc = func(ctx context.Context, ip string) ([]string, error) {
		return net.DefaultResolver.LookupAddr(ctx, ip)
	}
)

// ResolveClientHost performs a short-timeout Reverse DNS lookup for an IP address
// with an in-memory TTL cache so repeated document views never hammer DNS.
func ResolveClientHost(ip string) string {
	cleanIP := strings.TrimSpace(ip)
	if cleanIP == "" || strings.EqualFold(cleanIP, "unknown") {
		return ""
	}
	if host, _, err := net.SplitHostPort(cleanIP); err == nil {
		cleanIP = host
	}
	parsed := net.ParseIP(cleanIP)
	if parsed == nil {
		return ""
	}
	canonical := parsed.String()

	now := time.Now()
	hostCacheMu.Lock()
	if entry, ok := hostCache[canonical]; ok && now.Before(entry.expiresAt) {
		hostCacheMu.Unlock()
		return entry.name
	}
	hostCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), hostLookupTimeout)
	defer cancel()

	var resolved string
	if names, err := lookupAddrFunc(ctx, canonical); err == nil && len(names) > 0 {
		candidate := strings.TrimSpace(strings.TrimSuffix(names[0], "."))
		if len(candidate) > 255 {
			candidate = candidate[:255]
		}
		resolved = candidate
	}

	hostCacheMu.Lock()
	if len(hostCache) >= hostCacheMaxSize {
		for k, v := range hostCache {
			if now.After(v.expiresAt) {
				delete(hostCache, k)
			}
		}
		if len(hostCache) >= hostCacheMaxSize {
			hostCache = make(map[string]cachedHost)
		}
	}
	hostCache[canonical] = cachedHost{
		name:      resolved,
		expiresAt: now.Add(hostCacheTTL),
	}
	hostCacheMu.Unlock()

	return resolved
}

// ParseDeviceSummary extracts a concise "Browser · OS" label from a User-Agent header.
func ParseDeviceSummary(userAgent string) string {
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		return ""
	}
	low := strings.ToLower(ua)

	var browser string
	switch {
	case strings.Contains(low, "edg/") || strings.Contains(low, "edge/"):
		browser = "Edge"
	case strings.Contains(low, "opr/") || strings.Contains(low, "opera"):
		browser = "Opera"
	case strings.Contains(low, "samsungbrowser"):
		browser = "Samsung Internet"
	case strings.Contains(low, "firefox/") || strings.Contains(low, "fxios"):
		browser = "Firefox"
	case strings.Contains(low, "crios") || (strings.Contains(low, "chrome/") && !strings.Contains(low, "chromium")):
		browser = "Chrome"
	case strings.Contains(low, "chromium/"):
		browser = "Chromium"
	case strings.Contains(low, "safari/") && !strings.Contains(low, "chrome/"):
		browser = "Safari"
	case strings.Contains(low, "curl/"):
		browser = "curl"
	case strings.Contains(low, "postman"):
		browser = "Postman"
	}

	var osName string
	switch {
	case strings.Contains(low, "iphone"):
		osName = "iPhone"
	case strings.Contains(low, "ipad"):
		osName = "iPad"
	case strings.Contains(low, "android"):
		osName = "Android"
	case strings.Contains(low, "windows"):
		osName = "Windows"
	case strings.Contains(low, "mac os x") || strings.Contains(low, "macintosh"):
		osName = "macOS"
	case strings.Contains(low, "cros"):
		osName = "ChromeOS"
	case strings.Contains(low, "linux"):
		osName = "Linux"
	}

	var summary string
	switch {
	case browser != "" && osName != "":
		summary = browser + " · " + osName
	case browser != "":
		summary = browser
	case osName != "":
		summary = osName
	default:
		return ""
	}

	if len(summary) > 120 {
		return summary[:120]
	}
	return summary
}
