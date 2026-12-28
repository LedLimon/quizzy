package catalog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrSource   = errors.New("catalog: invalid source domain or path")
	ErrTooLarge = errors.New("catalog: page too large")
)

// HTTPError includes redirects, which the client never follows.
type HTTPError struct {
	StatusCode int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("catalog: HTTP %d", e.StatusCode)
}

type Page struct {
	Source
	Body []byte
}

// Client is shared by all imports for one approved domain. A single slot
// serializes cache misses, pacing and reads independently of other workers.
type Client struct {
	domain      string
	http        *http.Client
	slot        chan struct{}
	nextRequest time.Time
	interval    time.Duration
	timeout     time.Duration
	maxBytes    int64
	cacheTTL    time.Duration
	cache       []Page
}

var domainName = regexp.MustCompile(`^([a-zA-Z0-9-]+\.)+[a-zA-Z]+$`)

// NewClient takes a domain from trusted adapter configuration. Only HTTPS
// on the default port is supported. Never take the domain from a game form.
func NewClient(domain string) (*Client, error) {
	return newClient(domain, &http.Transport{
		MaxConnsPerHost:        1,
		MaxIdleConns:           1,
		IdleConnTimeout:        time.Minute,
		MaxResponseHeaderBytes: 64 << 10,
	})
}

// NewClientWithTransport uses a trusted transport, for example to replay
// fixtures while keeping the production origin, pacing and cache policy.
func NewClientWithTransport(domain string, transport http.RoundTripper) (*Client, error) {
	if transport == nil {
		return NewClient(domain)
	}
	return newClient(domain, transport)
}

func newClient(domain string, transport http.RoundTripper) (*Client, error) {
	if !domainName.MatchString(domain) {
		return nil, ErrSource
	}
	return &Client{
		domain: domain,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		slot:     make(chan struct{}, 1),
		interval: 5 * time.Second,
		timeout:  20 * time.Second,
		maxBytes: 2 << 20,
		cacheTTL: 5 * time.Minute,
		cache:    make([]Page, 0, 8),
	}, nil
}

func (c *Client) CloseIdleConnections() {
	c.http.CloseIdleConnections()
}

// Get accepts an adapter-built absolute path, never a game or registration
// URL. The deadline covers the queue, rate limit, headers and decoded body.
func (c *Client) Get(ctx context.Context, path string) (Page, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\#") {
		return Page{}, ErrSource
	}
	u, err := url.ParseRequestURI(path)
	if err != nil {
		return Page{}, ErrSource
	}
	u.Scheme, u.Host = "https", c.domain
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	select {
	case c.slot <- struct{}{}:
		defer func() { <-c.slot }()
	case <-ctx.Done():
		return Page{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	key := u.String()
	for _, page := range c.cache {
		if page.URL == key && time.Since(page.ReadAt) < c.cacheTTL {
			page.Body = bytes.Clone(page.Body)
			return page, nil
		}
	}
	if wait := time.Until(c.nextRequest); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return Page{}, ctx.Err()
		case <-timer.C:
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, key, nil)
	if err != nil {
		return Page{}, err
	}
	resp, err := c.http.Do(req)
	// Count from the response so that a slow dial or TLS handshake cannot
	// consume the delay before the next request reaches the provider.
	c.nextRequest = time.Now().Add(c.interval)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests {
			c.backoff(resp.Header.Get("Retry-After"))
		}
		return Page{}, &HTTPError{StatusCode: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	// A canceled response can end in EOF. Never parse or cache that body.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Page{}, ctxErr
	}
	if err != nil {
		return Page{}, err
	}
	if int64(len(body)) > c.maxBytes {
		return Page{}, ErrTooLarge
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return Page{}, ErrSchedule
	}
	page := Page{Source: Source{URL: key, ReadAt: time.Now().UTC()}, Body: body}
	// Use a short local TTL only for pages without explicit cache policy.
	if len(resp.Header.Values("Cache-Control")) == 0 && len(resp.Header.Values("Expires")) == 0 {
		if len(c.cache) == cap(c.cache) {
			c.cache = slices.Delete(c.cache, 0, 1)
		}
		c.cache = append(c.cache, page)
		page.Body = bytes.Clone(body)
	}
	return page, nil
}

func (c *Client) backoff(value string) {
	until, err := http.ParseTime(value)
	if err != nil {
		seconds, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return
		}
		until = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	if until.After(c.nextRequest) {
		c.nextRequest = until
	}
}
