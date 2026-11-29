package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const rateWindow = time.Minute
const maxRateKeys = 8192

const RateLimitMessage = "Terlalu banyak permintaan dalam waktu singkat. Demi keamanan, silakan tunggu 1 menit sebelum mencoba kembali."

type rateKey struct {
	ip   string
	user uint
}

type rateWindowStore struct {
	mu    sync.Mutex
	sweep time.Time
	hits  map[rateKey][]time.Time
}

func (s *rateWindowStore) allow(key rateKey, limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-rateWindow)
	if !now.Before(s.sweep) {
		for k, times := range s.hits {
			if !times[len(times)-1].After(cutoff) {
				delete(s.hits, k)
			}
		}
		s.sweep = now.Add(10 * time.Second)
	}
	times, found := s.hits[key]
	if !found && len(s.hits) >= maxRateKeys {
		return false
	}
	first := 0
	for first < len(times) && !times[first].After(cutoff) {
		first++
	}
	if first > 0 {
		times = times[:copy(times, times[first:])]
	}
	if len(times) >= limit {
		return false
	}
	s.hits[key] = append(times, now)
	return true
}

// APIRateLimit uses verified user IDs or a trusted client IP, never user-supplied IDs.
func APIRateLimit() gin.HandlerFunc {
	// ponytail: windows are per process; use a shared gateway limiter before scaling to multiple replicas.
	stores := map[int]*rateWindowStore{}
	for _, limit := range []int{5, 10, 15, 60} {
		stores[limit] = &rateWindowStore{hits: make(map[rateKey][]time.Time)}
	}
	return func(c *gin.Context) {
		limit := 60
		switch c.FullPath() {
		case "/api/v1/auth/login":
			limit = 5
		case "/api/v1/document", "/api/v1/documents/upload":
			if c.Request.Method == http.MethodPost {
				limit = 10
			}
		case "/api/v1/portal/documents/:uuid/download":
			limit = 15
		}
		var key rateKey
		if limit != 5 {
			if claims, ok := requestBearerClaims(c); ok {
				key.user = claims.UserID
			}
		}
		if key.user == 0 {
			key.ip = c.ClientIP()
		}
		if !stores[limit].allow(key, limit) {
			c.Header("Retry-After", "60")
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"status": "error", "message": RateLimitMessage})
			return
		}
		c.Next()
	}
}
