package server

import (
	"encoding/json"
	"testing"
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
