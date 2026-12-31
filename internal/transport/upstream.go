package transport

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

// UpstreamHTTPOptions describes how to build an HTTP/SSE upstream transport.
type UpstreamHTTPOptions struct {
	Transport    string // "streamable_http" or "sse"
	URL          string
	Headers      map[string]string
	AllowPrivate bool
	Vals         config.Values
	Resolver     Resolver
}

// BuildUpstreamTransport builds the SDK client transport for HTTP/SSE upstreams.
func BuildUpstreamTransport(opts UpstreamHTTPOptions) (mcp.Transport, error) {
	u, err := ValidateURL(opts.URL)
	if err != nil {
		return nil, err
	}
	origin := OriginOf(u)
	clientOpts := HTTPOptionsFromConfig(opts.Vals, opts.AllowPrivate, opts.Resolver)
	if opts.Transport == "sse" {
		clientOpts.SameOriginOnly = true
		clientOpts.AllowedOrigin = origin
	}
	client, err := NewHTTPClient(clientOpts)
	if err != nil {
		return nil, err
	}
	// Inject static headers only for requests to the configured origin.
	if len(opts.Headers) > 0 {
		base := client.Transport
		client.Transport = &headerRoundTripper{base: base, headers: opts.Headers, origin: origin}
	}
	switch opts.Transport {
	case "streamable_http":
		return &mcp.StreamableClientTransport{
			Endpoint:     opts.URL,
			HTTPClient:   client,
			MaxRetries:   2,
			MaxEventSize: 8 << 20,
		}, nil
	case "sse":
		return &mcp.SSEClientTransport{
			Endpoint:     opts.URL,
			HTTPClient:   client,
			MaxEventSize: 8 << 20,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported http upstream transport %q", opts.Transport)
	}
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
	origin  string
}

// maxJSONResponseBytes bounds upstream non-SSE JSON responses (default 64 MiB).
// SSE streams are bounded per event by the SDK MaxEventSize instead.
var maxJSONResponseBytes int64 = 64 << 20

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if OriginOf(req.URL) == h.origin {
		// Clone to avoid mutating original request.
		r2 := req.Clone(req.Context())
		for k, v := range h.headers {
			if http.CanonicalHeaderKey(k) == "Host" {
				continue
			}
			r2.Header.Set(k, v)
		}
		req = r2
	}
	resp, err := h.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Body != nil {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "application/json") && maxJSONResponseBytes > 0 {
			resp.Body = &limitedReadCloser{rc: resp.Body, remaining: maxJSONResponseBytes + 1}
		}
	}
	return resp, nil
}

type limitedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		return 0, errors.New("upstream response body too large")
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.rc.Read(p)
	l.remaining -= int64(n)
	if l.remaining <= 0 {
		return n, errors.New("upstream response body too large")
	}
	return n, err
}

func (l *limitedReadCloser) Close() error { return l.rc.Close() }

// ParseOrigin parses a URL and returns its origin string.
func ParseOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return OriginOf(u), nil
}
