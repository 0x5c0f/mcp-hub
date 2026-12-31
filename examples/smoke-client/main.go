// Command smoke-client exercises a running mcp-hub via a real MCP client
// connection (streamable HTTP) for smoke tests.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerRT struct {
	token, endpoint string
	base            http.RoundTripper
}

func (b *bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r2)
}

func main() {
	url := flag.String("url", "http://127.0.0.1:18080/mcp", "mcp-hub /mcp URL")
	token := flag.String("token", os.Getenv("MCP_HUB_TOKEN"), "bearer token")
	legacy := flag.Bool("legacy", false, "connect with protocol version 2025-11-25")
	flag.Parse()
	if *token == "" {
		fmt.Fprintln(os.Stderr, "missing -token")
		os.Exit(2)
	}
	hc := &http.Client{Transport: &bearerRT{token: *token, endpoint: *url, base: http.DefaultTransport}}
	tr := &mcp.StreamableClientTransport{Endpoint: *url, HTTPClient: hc}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-hub-smoke", Version: "1.0.0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var opts *mcp.ClientSessionOptions
	if *legacy {
		opts = &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"}
	}
	sess, err := client.Connect(ctx, tr, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		os.Exit(1)
	}
	defer sess.Close()
	version := "2026-07-28"
	if *legacy {
		version = "2025-11-25"
	}
	fmt.Printf("connected protocol=%s\n", version)
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tools/list:", err)
		os.Exit(1)
	}
	fmt.Printf("tools/list count=%d\n", len(res.Tools))
	for _, tl := range res.Tools {
		fmt.Printf("tool %s\n", tl.Name)
	}
	callName := "mock__echo"
	if len(res.Tools) > 0 {
		for _, tl := range res.Tools {
			if tl.Name == "mock__echo" {
				callName = tl.Name
			}
		}
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: callName, Arguments: map[string]any{"msg": "smoke"}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "tools/call:", err)
		os.Exit(1)
	}
	if cr.IsError {
		fmt.Fprintf(os.Stderr, "tools/call returned isError: %+v\n", cr)
		os.Exit(1)
	}
	text := ""
	for _, c := range cr.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	fmt.Printf("tools/call ok result=%q\n", text)
}
