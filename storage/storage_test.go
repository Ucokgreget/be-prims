package storage

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/madmin-go/v3"
)

func resetCapacityCache(t *testing.T) {
	t.Helper()
	capacityCache.Lock()
	capacityCache.value = Capacity{}
	capacityCache.expiresAt = time.Time{}
	capacityCache.Unlock()
}

func capacityServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	resetCapacityCache(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("MINIO_ENDPOINT", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("MINIO_ACCESS_KEY", "test-access")
	t.Setenv("MINIO_SECRET_KEY", "test-secret")
	t.Setenv("MINIO_USE_SSL", "false")
	return server
}

func TestGetCapacityCacheAndExpansion(t *testing.T) {
	var calls atomic.Int32
	var total atomic.Uint64
	total.Store(1000)
	capacityServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/minio/admin/v3/storageinfo" || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected unsigned admin request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(madmin.StorageInfo{Disks: []madmin.Disk{
			{State: "ok", TotalSpace: total.Load(), UsedSpace: 200, AvailableSpace: total.Load() - 200},
			{State: "ok", TotalSpace: 1000, UsedSpace: 300, AvailableSpace: 700},
		}})
	})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			got := GetCapacity(t.Context())
			if got != (Capacity{TotalCapacityBytes: 2000, MinIOUsedBytes: 500, FreeBytes: 1500, UsagePercent: 25, MinIOStatus: "available"}) {
				t.Errorf("unexpected capacity: %+v", got)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent cache misses made %d requests", calls.Load())
	}
	total.Store(3000)
	if got := GetCapacity(t.Context()); got.TotalCapacityBytes != 2000 {
		t.Fatalf("cache was not used: %+v", got)
	}
	capacityCache.Lock()
	capacityCache.expiresAt = time.Now().Add(-time.Second)
	capacityCache.Unlock()
	if got := GetCapacity(t.Context()); got.TotalCapacityBytes != 4000 || got.FreeBytes != 3500 || got.UsagePercent != 12.5 || calls.Load() != 2 {
		t.Fatalf("expanded disk not refreshed: %+v, calls=%d", got, calls.Load())
	}
}

func TestGetCapacityUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"no admin permission", http.StatusForbidden, `{"Code":"AccessDenied","Message":"Access denied"}`},
		{"malformed JSON", http.StatusOK, "not JSON"},
		{"no disks", http.StatusOK, `{"disks":[]}`},
		{"offline disk", http.StatusOK, `{"disks":[{"state":"ok","totalspace":100},{"state":"offline"}]}`},
		{"zero capacity", http.StatusOK, `{"disks":[{"state":"ok"}]}`},
		{"invalid counters", http.StatusOK, `{"disks":[{"state":"ok","totalspace":100,"availspace":101}]}`},
		{"int64 overflow", http.StatusOK, `{"disks":[{"state":"ok","totalspace":9223372036854775807},{"state":"ok","totalspace":1}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			capacityServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			for range 2 {
				if got := GetCapacity(t.Context()); got != (Capacity{MinIOStatus: "unavailable"}) {
					t.Fatalf("unsafe fallback: %+v", got)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("failure was not cached: %d calls", calls.Load())
			}
		})
	}
}

func TestGetCapacityTimeoutAndRecovery(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	capacityServer(t, func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(madmin.StorageInfo{Disks: []madmin.Disk{
			{State: "ok", TotalSpace: math.MaxInt64, UsedSpace: 1, AvailableSpace: math.MaxInt64 - 1},
		}})
	})
	start := time.Now()
	if got := GetCapacity(t.Context()); got.MinIOStatus != "unavailable" || time.Since(start) > capacityTimeout+time.Second {
		t.Fatalf("timeout did not bound request: %+v, elapsed=%s", got, time.Since(start))
	}
	slow.Store(false)
	if got := GetCapacity(t.Context()); got.MinIOStatus != "unavailable" {
		t.Fatalf("timeout was not cached: %+v", got)
	}
	resetCapacityCache(t)
	if got := GetCapacity(t.Context()); got.MinIOStatus != "available" || got.TotalCapacityBytes != math.MaxInt64 {
		t.Fatalf("no recovery after expiry: %+v", got)
	}
}

func TestGetCapacityMissingCredentialsAndCanceledContext(t *testing.T) {
	resetCapacityCache(t)
	t.Setenv("MINIO_ACCESS_KEY", "")
	t.Setenv("MINIO_SECRET_KEY", "")
	if got := GetCapacity(t.Context()); got.MinIOStatus != "unavailable" {
		t.Fatalf("missing credentials: %+v", got)
	}
	resetCapacityCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	GetCapacity(ctx)
	if !capacityCache.expiresAt.IsZero() {
		t.Fatal("canceled request poisoned shared cache")
	}
}
