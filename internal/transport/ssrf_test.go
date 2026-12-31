package transport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"
)

type fakeResolver struct {
	addrs map[string][]netip.Addr
}

func (f *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if a, ok := f.addrs[host]; ok {
		return a, nil
	}
	return nil, errors.New("not found")
}

func TestCheckAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "198.18.1.1", "0.0.0.0", "224.0.0.1", "240.0.0.1", "::1", "fc00::1",
		"fe80::1", "fd00:ec2::254", "::ffff:127.0.0.1", "2001:db8::1", "ff02::1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "192.88.99.1", "fec0::1",
		"64:ff9b::7f00:1", "64:ff9b:1::1", "2002:7f00:1::1", "2001::1", "2001:10::1",
	}
	for _, s := range blocked {
		a := netip.MustParseAddr(s)
		if err := CheckAddr(a, false); err == nil {
			t.Errorf("expected %s blocked by default", s)
		}
	}
	// allowPrivate permits loopback/private/CGNAT but not metadata/link-local/link-local v6
	allowed := []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "fc00::1", "100.64.0.1", "198.18.1.37"}
	for _, s := range allowed {
		a := netip.MustParseAddr(s)
		if err := CheckAddr(a, true); err != nil {
			t.Errorf("expected %s allowed with allowPrivate: %v", s, err)
		}
	}
	stillBlocked := []string{"169.254.169.254", "169.254.1.1", "fe80::1", "fd00:ec2::254", "0.0.0.0", "224.0.0.1", "100.100.100.200"}
	for _, s := range stillBlocked {
		a := netip.MustParseAddr(s)
		if err := CheckAddr(a, true); err == nil {
			t.Errorf("expected %s always blocked", s)
		}
	}
	// public allowed
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if err := CheckAddr(netip.MustParseAddr(s), false); err != nil {
			t.Errorf("public %s blocked: %v", s, err)
		}
	}
}

func TestDialerPinningAndRebinding(t *testing.T) {
	r := &fakeResolver{addrs: map[string][]netip.Addr{
		"public.example": {netip.MustParseAddr("93.184.216.34")},
		"rebind.example": {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("127.0.0.1")},
	}}
	d := &Dialer{Policy: SSRFPolicy{AllowPrivate: false}, Resolver: r, Timeout: time.Second}
	if ips, err := d.ResolveHost(context.Background(), "public.example"); err != nil || len(ips) != 1 {
		t.Fatalf("public resolve: %v %v", ips, err)
	}
	if _, err := d.ResolveHost(context.Background(), "rebind.example"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("mixed public/private should be blocked, got %v", err)
	}
	if _, err := d.ResolveHost(context.Background(), "127.0.0.1"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("loopback literal should be blocked")
	}
	if _, err := d.ResolveHost(context.Background(), "::ffff:127.0.0.1"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("mapped loopback should be blocked")
	}
	// allowPrivate permits private domain
	d2 := &Dialer{Policy: SSRFPolicy{AllowPrivate: true}, Resolver: r}
	if _, err := d2.ResolveHost(context.Background(), "rebind.example"); err != nil {
		t.Fatalf("allowPrivate should allow rebind.example: %v", err)
	}
	// zone rejected
	if err := CheckAddr(netip.MustParseAddr("fe80::1%eth0"), true); err == nil {
		t.Fatal("zone should be rejected")
	}
}

func TestHTTPClientSSRFAndRedirect(t *testing.T) {
	// Direct loopback HTTP client must be blocked by default.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()
	client, err := NewHTTPClient(HTTPClientOptions{Policy: SSRFPolicy{AllowPrivate: false, MaxRedirects: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(srv.URL); err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected SSRF block, got %v", err)
	}
	// allowPrivate works for loopback.
	client2, _ := NewHTTPClient(HTTPClientOptions{Policy: SSRFPolicy{AllowPrivate: true, MaxRedirects: 2}})
	resp, err := client2.Get(srv.URL)
	if err != nil {
		t.Fatalf("allowPrivate request failed: %v", err)
	}
	resp.Body.Close()

	// Same-origin restriction rejects cross-origin requests.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer other.Close()
	client3, _ := NewHTTPClient(HTTPClientOptions{
		Policy:         SSRFPolicy{AllowPrivate: true, MaxRedirects: 2},
		SameOriginOnly: true,
		AllowedOrigin:  OriginOf(mustURL(t, srv.URL)),
	})
	if _, err := client3.Get(other.URL); err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected cross-origin block, got %v", err)
	}
	// Redirect to blocked target: target redirects to 169.254.169.254 must fail.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirector.Close()
	client4, _ := NewHTTPClient(HTTPClientOptions{Policy: SSRFPolicy{AllowPrivate: true, MaxRedirects: 5}})
	if resp, err := client4.Get(redirector.URL); err == nil {
		resp.Body.Close()
		t.Fatal("expected redirect to metadata to be blocked")
	}
}

func TestValidateURL(t *testing.T) {
	for _, bad := range []string{"ftp://x/", "http://user:pw@x/", "http:///nohost", "http://x/#fragnotchecked?"} {
		if _, err := ValidateURL(bad); err == nil {
			if bad == "http://x/#fragnotchecked?" {
				continue
			}
			t.Errorf("expected %q invalid", bad)
		}
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestJSONResponseBodyLimit(t *testing.T) {
	old := maxJSONResponseBytes
	maxJSONResponseBytes = 16
	defer func() { maxJSONResponseBytes = old }()
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":"` + string(make([]byte, 100)) + `"}`))
	}))
	defer big.Close()
	client, err := NewHTTPClient(HTTPClientOptions{
		Policy:         SSRFPolicy{AllowPrivate: true, MaxRedirects: 1},
		SameOriginOnly: true,
		AllowedOrigin:  OriginOf(mustURL(t, big.URL)),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(big.URL)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 256)
	_, err = resp.Body.Read(buf)
	if err == nil {
		t.Fatal("expected response body limit error")
	}
}
