package server

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFindToolsToolReflectsConfiguredLimits(t *testing.T) {
	tool := findToolsTool(3, 7)
	var schema struct {
		Properties struct {
			Limit struct {
				Minimum int `json:"minimum"`
				Maximum int `json:"maximum"`
				Default int `json:"default"`
			} `json:"limit"`
		} `json:"properties"`
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal schema: %v", err)
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("invalid schema: %v", err)
	}
	if schema.Properties.Limit.Minimum != 1 || schema.Properties.Limit.Maximum != 7 || schema.Properties.Limit.Default != 3 {
		t.Fatalf("schema limits not applied: %+v", schema.Properties.Limit)
	}
}

func TestDescribeMCPRequest(t *testing.T) {
	req := &mcp.ServerRequest[*mcp.CallToolParamsRaw]{Params: &mcp.CallToolParamsRaw{Name: "svc__tool"}}
	tool, fields := describeMCPRequest(req, &mcp.CallToolResult{IsError: true})
	if tool != "svc__tool" {
		t.Fatalf("tool=%q, want svc__tool", tool)
	}
	f := map[string]any{}
	for i := 0; i+1 < len(fields); i += 2 {
		f[fields[i].(string)] = fields[i+1]
	}
	if f["is_error"] != true {
		t.Fatalf("debug fields missing is_error: %v", fields)
	}

	listReq := &mcp.ServerRequest[*mcp.ListToolsParams]{Params: &mcp.ListToolsParams{}}
	_, fields = describeMCPRequest(listReq, &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "a"}}, NextCursor: "next"})
	f = map[string]any{}
	for i := 0; i+1 < len(fields); i += 2 {
		f[fields[i].(string)] = fields[i+1]
	}
	if f["tools_count"] != 1 || f["has_next_cursor"] != true {
		t.Fatalf("list debug fields unexpected: %v", fields)
	}
}

func TestDescribeMCPRequestTypedNil(t *testing.T) {
	var nilRes *mcp.CallToolResult
	req := &mcp.ServerRequest[*mcp.CallToolParamsRaw]{Params: nil}
	tool, fields := describeMCPRequest(req, nilRes)
	if tool != "" || len(fields) != 0 {
		t.Fatalf("unexpected nil result handling: tool=%q fields=%v", tool, fields)
	}
}

func TestErrorReason(t *testing.T) {
	var je jsonrpc.Error
	je.Code = 1004
	je.Message = "upstream unavailable"
	je.Data = json.RawMessage(`{"reason":"circuit_open"}`)
	if got := errorReason(&je); got != "circuit_open" {
		t.Fatalf("reason=%q", got)
	}
	if got := errorReason(errors.New("raw secret message")); got != "" {
		t.Fatalf("unexpected reason for plain error: %q", got)
	}
}
