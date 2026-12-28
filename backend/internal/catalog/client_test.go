package catalog

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Keep the production HTTPS origin, redirect policy and transport limits.
// Only the local server's listener and test CA are used.
func testClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient("example.com")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	transport := client.http.Transport.(*http.Transport)
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "example.com:443" {
			t.Errorf("unexpected dial: %s", addr)
			return nil, ErrSource
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client.interval = 0
	return client
}

func TestClientOrigin(t *testing.T) {
	for _, domain := range []string{"", "*.example.com", "example.com:443", "user@example.com", "example.com/path", "http://example.com"} {
		if _, err := NewClient(domain); !errors.Is(err, ErrSource) {
			t.Errorf("domain %q: %v", domain, err)
		}
	}
	var calls atomic.Int32
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	}))
	for _, path := range []string{"", "games", "https://example.com/manual", "https://example.com.evil.invalid", "//other.invalid", "/\\other.invalid", "/bad%zz"} {
		if _, err := c.Get(t.Context(), path); !errors.Is(err, ErrSource) {
			t.Errorf("path %q: %v", path, err)
		}
	}
	for _, location := range []string{"https://other.invalid", "http://example.com", "/same-host"} {
		_, err := c.Get(t.Context(), "/redirect?to="+location)
		var status *HTTPError
		if !errors.As(err, &status) || status.StatusCode != http.StatusFound {
			t.Fatalf("redirect to %s: %v", location, err)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("got %d requests, want only three redirects", calls.Load())
	}
}

func TestClientReadLimits(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/compressed":
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			_, _ = io.WriteString(z, strings.Repeat("x", 4097))
			_ = z.Close()
		default:
			_, _ = io.WriteString(w, "1234")
		}
	}))
	c.maxBytes = 4
	if page, err := c.Get(t.Context(), "/exact"); err != nil || string(page.Body) != "1234" {
		t.Fatalf("exact limit: %q, %v", page.Body, err)
	}
	c.maxBytes = 4096
	if _, err := c.Get(t.Context(), "/compressed"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("decoded limit: %v", err)
	}
	c.timeout = 100 * time.Millisecond
	if _, err := c.Get(t.Context(), "/slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body timeout: %v", err)
	}
}

func TestClientCache(t *testing.T) {
	var calls atomic.Int32
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/error" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/private" {
			w.Header().Set("Cache-Control", "no-store")
		}
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	get := func(path string) Page {
		t.Helper()
		page, err := c.Get(t.Context(), path)
		if err != nil {
			t.Error(err)
			return Page{}
		}
		if string(page.Body) != path {
			t.Errorf("%s: wrong cached body %q", path, page.Body)
		}
		return page
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			page := get("/schedule")
			if len(page.Body) > 0 {
				page.Body[0] = '!'
			}
		})
	}
	wg.Wait()
	a, b := get("/schedule"), get("/schedule")
	if a.Source != b.Source || calls.Load() != 1 {
		t.Fatalf("cache: %+v %+v, calls=%d", a, b, calls.Load())
	}
	c.cacheTTL = 0
	get("/schedule")
	if calls.Load() != 2 {
		t.Fatal("stale page reused")
	}
	c.cacheTTL = time.Minute
	for range 2 {
		get("/private")
		if _, err := c.Get(t.Context(), "/error"); err == nil {
			t.Fatal("expected HTTP error")
		}
	}
	if calls.Load() != 6 {
		t.Fatal("cached no-store or unsuccessful response")
	}
}

func TestClientPacing(t *testing.T) {
	firstArrival := make(chan time.Time, 1)
	var calls atomic.Int32
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/first" {
			firstArrival <- time.Now()
		}
		if r.URL.Path == "/busy" {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	c.interval = time.Minute
	if _, err := c.Get(t.Context(), "/first"); err != nil {
		t.Fatal(err)
	}
	if c.nextRequest.Before((<-firstArrival).Add(c.interval)) {
		t.Fatal("connection setup consumed part of the interval between requests")
	}
	checkWait := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		if _, err := c.Get(ctx, "/second"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting for next request: %v", err)
		}
	}
	checkWait()
	c.nextRequest, c.interval = time.Time{}, 0
	if _, err := c.Get(t.Context(), "/busy"); err == nil {
		t.Fatal("expected 429")
	}
	checkWait()
	if calls.Load() != 2 {
		t.Fatal("rate limit bypassed")
	}
}
