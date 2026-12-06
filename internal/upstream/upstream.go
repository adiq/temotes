// Package upstream is the single HTTP client every emote provider talks to
// its upstream API through. It owns the transport, timeouts, response size
// limits, bounded retries, per-host concurrency limits and a metrics hook, so
// providers only describe requests and decode responses.
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Defaults applied by New when the corresponding option is not given.
const (
	DefaultTimeout      = 10 * time.Second
	DefaultUserAgent    = "temotes/2 (+https://github.com/adiq/temotes)"
	DefaultMaxBodyBytes = 16 << 20 // 16 MiB
	DefaultRetryBackoff = 150 * time.Millisecond

	// drainLimit bounds how much of an unwanted body (error responses) is
	// read before closing, so the connection can usually be reused without
	// letting a hostile upstream stream forever.
	drainLimit = 64 << 10
)

// ErrBodyTooLarge is returned when a response body exceeds the configured
// maximum size.
var ErrBodyTooLarge = errors.New("upstream: response body too large")

// StatusError is returned for any non-2xx upstream response.
type StatusError struct {
	Code int
	Host string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("upstream %s: HTTP %d %s", e.Host, e.Code, http.StatusText(e.Code))
}

// IsStatus reports whether err is (or wraps) a *StatusError with the given
// HTTP status code.
func IsStatus(err error, code int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == code
}

// Observer receives one call per HTTP attempt (retries are observed
// separately). status is 0 when no response was received. Implementations
// must be safe for concurrent use.
type Observer interface {
	ObserveRequest(host string, status int, dur time.Duration, err error)
}

// Client is a shared, concurrency-safe upstream HTTP client. Construct it
// once with New.
type Client struct {
	hc           *http.Client
	timeout      time.Duration
	userAgent    string
	maxBody      int64
	retryBackoff time.Duration
	observer     Observer
	hostLimits   map[string]chan struct{}
	defaultLimit int
	limitsByHost *hostSemaphores
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout sets the per-attempt timeout (default 10s). Zero or negative
// disables it; the caller's context still applies.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// WithUserAgent sets the User-Agent header sent on every request.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// WithMaxBodyBytes sets the maximum accepted response body size
// (default 16 MiB).
func WithMaxBodyBytes(n int64) Option { return func(c *Client) { c.maxBody = n } }

// WithObserver installs a metrics hook. nil is allowed and means none.
func WithObserver(o Observer) Option { return func(c *Client) { c.observer = o } }

// WithRetryBackoff sets the base delay before the single retry; the actual
// delay is jittered in [base, 2*base). Mainly useful for tests.
func WithRetryBackoff(d time.Duration) Option { return func(c *Client) { c.retryBackoff = d } }

// WithHostLimit caps the number of in-flight requests to host (a hostname
// as in URL.Hostname(), e.g. "7tv.io"). n <= 0 removes the limit.
func WithHostLimit(host string, n int) Option {
	return func(c *Client) {
		host = strings.ToLower(host)
		if n <= 0 {
			delete(c.hostLimits, host)
			return
		}
		c.hostLimits[host] = make(chan struct{}, n)
	}
}

// WithDefaultHostLimit caps in-flight requests for every host that has no
// explicit WithHostLimit. n <= 0 (the default) means unlimited.
func WithDefaultHostLimit(n int) Option { return func(c *Client) { c.defaultLimit = n } }

// WithHTTPClient replaces the underlying *http.Client (and its transport).
// Its own Timeout should be zero; use WithTimeout instead.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// NewTransport returns the tuned transport New uses by default.
func NewTransport() *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// New builds a Client.
func New(opts ...Option) *Client {
	c := &Client{
		timeout:      DefaultTimeout,
		userAgent:    DefaultUserAgent,
		maxBody:      DefaultMaxBodyBytes,
		retryBackoff: DefaultRetryBackoff,
		hostLimits:   map[string]chan struct{}{},
	}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil {
		c.hc = &http.Client{Transport: NewTransport()}
	}
	if c.maxBody <= 0 {
		c.maxBody = DefaultMaxBodyBytes
	}
	c.limitsByHost = &hostSemaphores{fixed: c.hostLimits, n: c.defaultLimit, dyn: map[string]chan struct{}{}}
	return c
}

// Request describes one upstream call.
type Request struct {
	Method string // defaults to GET
	URL    string
	Header http.Header
	// Body is sent as-is; ContentType is applied when Body is non-nil.
	Body        []byte
	ContentType string
	// Idempotent allows one retry on connection errors and 502/503/504.
	// GetJSON sets it; POSTs must opt in explicitly.
	Idempotent bool
}

// CallOption tweaks a helper call.
type CallOption func(*Request)

// Idempotent marks a request (typically a GraphQL query sent via POST) as
// safe to retry.
func Idempotent() CallOption { return func(r *Request) { r.Idempotent = true } }

// WithHeader adds a request header.
func WithHeader(key, value string) CallOption {
	return func(r *Request) {
		if r.Header == nil {
			r.Header = http.Header{}
		}
		r.Header.Add(key, value)
	}
}

// GetJSON performs an idempotent GET and decodes the JSON body into out.
func (c *Client) GetJSON(ctx context.Context, rawURL string, out any, opts ...CallOption) error {
	r := Request{Method: http.MethodGet, URL: rawURL, Idempotent: true}
	for _, o := range opts {
		o(&r)
	}
	return c.Do(ctx, r, out)
}

// PostJSON marshals in as the JSON body, POSTs it and decodes the JSON
// response into out. It is not retried unless Idempotent() is passed.
func (c *Client) PostJSON(ctx context.Context, rawURL string, in, out any, opts ...CallOption) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("upstream: encode request: %w", err)
	}
	r := Request{Method: http.MethodPost, URL: rawURL, Body: body, ContentType: "application/json"}
	for _, o := range opts {
		o(&r)
	}
	return c.Do(ctx, r, out)
}

// PostForm POSTs url-encoded form values and decodes the JSON response into
// out. It is never retried.
func (c *Client) PostForm(ctx context.Context, rawURL string, form url.Values, out any, opts ...CallOption) error {
	r := Request{
		Method:      http.MethodPost,
		URL:         rawURL,
		Body:        []byte(form.Encode()),
		ContentType: "application/x-www-form-urlencoded",
	}
	for _, o := range opts {
		o(&r)
	}
	return c.Do(ctx, r, out)
}

// Do performs r, retrying at most once when allowed, and decodes a 2xx JSON
// body into out (skipped when out is nil). Non-2xx responses yield a
// *StatusError.
func (c *Client) Do(ctx context.Context, r Request, out any) error {
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		return fmt.Errorf("upstream: bad url: %w", err)
	}
	host := strings.ToLower(u.Hostname())

	const maxAttempts = 2
	for attempt := 1; ; attempt++ {
		body, err := c.attempt(ctx, r, u, host)
		if err == nil {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("upstream %s: decode response: %w", host, err)
			}
			return nil
		}
		if attempt >= maxAttempts || !r.Idempotent || !retryable(ctx, err) {
			return err
		}
		if werr := c.backoff(ctx); werr != nil {
			return err
		}
	}
}

// attempt performs one HTTP exchange and returns the full 2xx body.
func (c *Client) attempt(ctx context.Context, r Request, u *url.URL, host string) (body []byte, err error) {
	release, err := c.limitsByHost.acquire(ctx, host)
	if err != nil {
		return nil, err
	}
	defer release()

	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}

	var rdr io.Reader
	if r.Body != nil {
		rdr = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), rdr)
	if err != nil {
		return nil, fmt.Errorf("upstream: build request: %w", err)
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if r.Body != nil && r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)

	start := time.Now()
	status := 0
	defer func() {
		if c.observer != nil {
			c.observer.ObserveRequest(host, status, time.Since(start), err)
		}
	}()

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream %s: %w", host, err)
	}
	defer resp.Body.Close()
	status = resp.StatusCode

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
		return nil, &StatusError{Code: resp.StatusCode, Host: host}
	}
	if resp.ContentLength > c.maxBody {
		return nil, fmt.Errorf("upstream %s: %w (%d bytes)", host, ErrBodyTooLarge, resp.ContentLength)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("upstream %s: read body: %w", host, err)
	}
	if int64(len(body)) > c.maxBody {
		return nil, fmt.Errorf("upstream %s: %w", host, ErrBodyTooLarge)
	}
	return body, nil
}

func (c *Client) backoff(ctx context.Context) error {
	d := c.retryBackoff
	if d > 0 {
		d += rand.N(d) // jitter in [base, 2*base)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryable reports whether a failed attempt may be retried: gateway-ish
// statuses and connection-level failures, but never caller cancellation,
// timeouts, oversized bodies or other 4xx/5xx.
func retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	if errors.Is(err, ErrBodyTooLarge) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	// Anything else from the transport (refused, reset, EOF, broken pipe,
	// TLS failure) is a connection error.
	return true
}

// hostSemaphores hands out per-host concurrency slots.
type hostSemaphores struct {
	fixed map[string]chan struct{} // read-only after New
	n     int
	mu    sync.Mutex
	dyn   map[string]chan struct{}
}

func (h *hostSemaphores) sem(host string) chan struct{} {
	if s, ok := h.fixed[host]; ok {
		return s
	}
	if h.n <= 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.dyn[host]
	if !ok {
		s = make(chan struct{}, h.n)
		h.dyn[host] = s
	}
	return s
}

func (h *hostSemaphores) acquire(ctx context.Context, host string) (func(), error) {
	s := h.sem(host)
	if s == nil {
		return func() {}, nil
	}
	select {
	case s <- struct{}{}:
		return func() { <-s }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("upstream %s: waiting for concurrency slot: %w", host, ctx.Err())
	}
}
