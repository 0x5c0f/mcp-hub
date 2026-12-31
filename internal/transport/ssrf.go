// Package transport implements upstream transports: a process-group aware
// stdio mcp.Transport and SSRF-hardened HTTP/SSE client transports.
package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

// Resolver is the DNS resolver abstraction used by the SSRF guard.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DefaultResolver wraps net.DefaultResolver.
type DefaultResolver struct{}

func (DefaultResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// ErrSSRFBlocked indicates a blocked upstream address.
var ErrSSRFBlocked = errors.New("ssrf blocked")

// SSRFPolicy controls address checks for one upstream.
type SSRFPolicy struct {
	AllowPrivate bool
	MaxRedirects int
	DialTimeout  time.Duration
	TLSTimeout   time.Duration
}

// HTTPClientOptions configures an upstream HTTP client.
type HTTPClientOptions struct {
	Policy                SSRFPolicy
	Resolver              Resolver
	MaxConnsPerHost       int
	MaxIdleConns          int
	IdleConnTimeout       time.Duration
	ResponseHeaderTimeout time.Duration
	SameOriginOnly        bool
	AllowedOrigin         string // scheme://host[:port] for SSE
}

var alwaysBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("100::/64"),        // discard
	netip.MustParsePrefix("fec0::/10"),       // deprecated site-local
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2002::/16"),       // 6to4 (can embed IPv4)
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2001:10::/28"),    // ORCHID
}

var metadataIPs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud metadata
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// benchmarkingPrefix (RFC 2544) is also commonly used by fake-IP TUN proxies;
// it is blocked by default but may be explicitly allowed with allow_private.
var benchmarkingPrefix = netip.MustParsePrefix("198.18.0.0/15")

// CheckAddr validates a resolved IP address against the policy.
func CheckAddr(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrSSRFBlocked)
	}
	if addr.Zone() != "" {
		return fmt.Errorf("%w: IPv6 zone is not allowed", ErrSSRFBlocked)
	}
	addr = addr.Unmap()
	for _, m := range metadataIPs {
		if addr == m {
			return fmt.Errorf("%w: cloud metadata address %s", ErrSSRFBlocked, addr)
		}
	}
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() {
		return fmt.Errorf("%w: non-routable address %s", ErrSSRFBlocked, addr)
	}
	for _, p := range alwaysBlockedPrefixes {
		if p.Contains(addr) {
			return fmt.Errorf("%w: reserved address %s", ErrSSRFBlocked, addr)
		}
	}
	if cgnatPrefix.Contains(addr) {
		if !allowPrivate {
			return fmt.Errorf("%w: shared address space %s", ErrSSRFBlocked, addr)
		}
		return nil
	}
	if benchmarkingPrefix.Contains(addr) {
		if !allowPrivate {
			return fmt.Errorf("%w: benchmarking/fake-IP range %s", ErrSSRFBlocked, addr)
		}
		return nil
	}
	if addr.IsLoopback() || addr.IsPrivate() {
		if !allowPrivate {
			return fmt.Errorf("%w: private/loopback address %s", ErrSSRFBlocked, addr)
		}
		return nil
	}
	return nil
}

// Dialer is an SSRF-safe net.Dialer replacement.
type Dialer struct {
	Policy   SSRFPolicy
	Resolver Resolver
	Timeout  time.Duration
}

func (d *Dialer) resolver() Resolver {
	if d.Resolver != nil {
		return d.Resolver
	}
	return DefaultResolver{}
}

func (d *Dialer) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	if d.Policy.DialTimeout > 0 {
		return d.Policy.DialTimeout
	}
	return 10 * time.Second
}

// ResolveHost resolves host and checks every resolved address.
func (d *Dialer) ResolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := CheckAddr(addr, d.Policy.AllowPrivate); err != nil {
			return nil, err
		}
		return []netip.Addr{addr.Unmap()}, nil
	}
	addrs, err := d.resolver().LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if err := CheckAddr(a, d.Policy.AllowPrivate); err != nil {
			return nil, err
		}
		out = append(out, a.Unmap())
	}
	return out, nil
}

// DialContext resolves, validates all addresses and dials the pinned IP.
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, d.timeout())
	defer cancel()
	ips, err := d.ResolveHost(dctx, host)
	if err != nil {
		return nil, err
	}
	var firstErr error
	for _, ip := range ips {
		nd := net.Dialer{}
		c, err := nd.DialContext(dctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = errors.New("no address")
	}
	return nil, firstErr
}

// ValidateURL checks scheme/userinfo/host of an upstream URL.
func ValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme must be http or https, got %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("userinfo is not allowed")
	}
	if u.Hostname() == "" {
		return nil, errors.New("missing host")
	}
	return u, nil
}

// OriginOf returns scheme://host[:port] with default ports normalised.
func OriginOf(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
}

// NewHTTPClient builds an SSRF-safe HTTP client for an upstream.
func NewHTTPClient(opts HTTPClientOptions) (*http.Client, error) {
	policy := opts.Policy
	if policy.MaxRedirects < 0 {
		policy.MaxRedirects = 0
	}
	dialer := &Dialer{Policy: policy, Resolver: opts.Resolver}
	tr := &http.Transport{
		Proxy:                  nil, // never inherit proxy environment variables
		DialContext:            dialer.DialContext,
		TLSHandshakeTimeout:    chooseDur(policy.TLSTimeout, 10*time.Second),
		ResponseHeaderTimeout:  chooseDur(opts.ResponseHeaderTimeout, 30*time.Second),
		MaxConnsPerHost:        chooseInt(opts.MaxConnsPerHost, 20),
		MaxIdleConns:           chooseInt(opts.MaxIdleConns, 100),
		IdleConnTimeout:        chooseDur(opts.IdleConnTimeout, 90*time.Second),
		MaxResponseHeaderBytes: 1 << 20,
		ForceAttemptHTTP2:      true,
	}
	var rt http.RoundTripper = tr
	if opts.SameOriginOnly {
		rt = &originRoundTripper{base: tr, allowedOrigin: opts.AllowedOrigin, dialer: dialer}
	}
	client := &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > policy.MaxRedirects {
				return fmt.Errorf("%w: too many redirects", ErrSSRFBlocked)
			}
			if _, err := ValidateURL(req.URL.String()); err != nil {
				return fmt.Errorf("%w: redirect %v", ErrSSRFBlocked, err)
			}
			prev := via[len(via)-1]
			if prev.URL.Scheme == "https" && req.URL.Scheme == "http" {
				return fmt.Errorf("%w: https to http redirect downgrade", ErrSSRFBlocked)
			}
			if req.URL.User != nil {
				return fmt.Errorf("%w: redirect with userinfo", ErrSSRFBlocked)
			}
			if _, err := dialer.ResolveHost(req.Context(), req.URL.Hostname()); err != nil {
				return err
			}
			if !sameOrigin(prev.URL, req.URL) {
				req.Header.Del("Authorization")
				req.Header.Del("Proxy-Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
	return client, nil
}

type originRoundTripper struct {
	base          http.RoundTripper
	allowedOrigin string
	dialer        *Dialer
}

func (o *originRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, err := ValidateURL(req.URL.String()); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSSRFBlocked, err)
	}
	if o.allowedOrigin != "" && OriginOf(req.URL) != o.allowedOrigin {
		return nil, fmt.Errorf("%w: cross-origin request to %s is not allowed", ErrSSRFBlocked, OriginOf(req.URL))
	}
	if _, err := o.dialer.ResolveHost(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	return o.base.RoundTrip(req)
}

func sameOrigin(a, b *url.URL) bool { return OriginOf(a) == OriginOf(b) }

func chooseDur(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

func chooseInt(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// PolicyFromConfig builds an SSRF policy from loaded config and an upstream flag.
func PolicyFromConfig(vals config.Values, allowPrivate bool) SSRFPolicy {
	return SSRFPolicy{
		AllowPrivate: allowPrivate,
		MaxRedirects: vals.MaxRedirects,
		DialTimeout:  vals.DialTimeout,
		TLSTimeout:   vals.TLSHandshakeTimeout,
	}
}

// HTTPOptionsFromConfig builds client options from config.
func HTTPOptionsFromConfig(vals config.Values, allowPrivate bool, resolver Resolver) HTTPClientOptions {
	return HTTPClientOptions{
		Policy:                PolicyFromConfig(vals, allowPrivate),
		Resolver:              resolver,
		MaxConnsPerHost:       vals.MaxConnectionsPerHost,
		MaxIdleConns:          vals.MaxIdleConnections,
		IdleConnTimeout:       vals.IdleConnectionTimeout,
		ResponseHeaderTimeout: vals.ResponseHeaderTimeout,
	}
}
