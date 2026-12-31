package router

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func TestRPCInvalidParamsCarriesControlledReason(t *testing.T) {
	err := rpcInvalidParamsReason("invalid params: bad", "schema_invalid")
	var je *jsonrpc.Error
	if !errors.As(err, &je) || je.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("unexpected error: %v", err)
	}
	var d struct {
		Reason string `json:"reason"`
	}
	if jerr := json.Unmarshal(je.Data, &d); jerr != nil || d.Reason != "schema_invalid" {
		t.Fatalf("data reason=%q err=%v", d.Reason, jerr)
	}
	err = rpcInvalidParams("invalid params")
	if !errors.As(err, &je) || je.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("unexpected default error: %v", err)
	}
	if jerr := json.Unmarshal(je.Data, &d); jerr != nil || d.Reason != "invalid_params" {
		t.Fatalf("default data reason=%q err=%v", d.Reason, jerr)
	}
}
