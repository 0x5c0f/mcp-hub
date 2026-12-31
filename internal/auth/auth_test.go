package auth

import (
	"context"
	"strings"
	"testing"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

func TestGenerateAndVerifyToken(t *testing.T) {
	tok, hash, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "mcphub_") || len(tok) != len("mcphub_")+43 {
		t.Fatalf("bad token format: %q", tok)
	}
	if len(hash) != 64 || HashToken(tok) != hash {
		t.Fatalf("hash mismatch")
	}
	cfg := `
version: 1
auth:
  enabled: true
  tokens:
    - name: a
      profile: default
      token_hash: "sha256:` + hash + `"
    - name: b
      profile: default
      token_hash: "sha256:` + strings.Repeat("0", 64) + `"
      disabled: true
profiles:
  default: {}
`
	l, err := config.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	te, ok := VerifyToken(l, tok)
	if !ok || te.Name != "a" || te.Profile != "default" {
		t.Fatalf("verify failed: %+v %v", te, ok)
	}
	if _, ok := VerifyToken(l, tok+"x"); ok {
		t.Fatal("mutated token verified")
	}
	if _, ok := VerifyToken(l, ""); ok {
		t.Fatal("empty token verified")
	}
	// disabled token must not verify even if hash matches
	cfg2 := strings.Replace(cfg, "disabled: true", "disabled: true", 1)
	_ = cfg2
	tokB, hashB, _ := GenerateToken()
	cfg3 := strings.Replace(cfg, strings.Repeat("0", 64), hashB, 1)
	l3, err := config.Parse([]byte(cfg3))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := VerifyToken(l3, tokB); ok {
		t.Fatal("disabled token verified")
	}
}

func TestProfileContextAndVerifier(t *testing.T) {
	tok, hash, _ := GenerateToken()
	l, err := config.Parse([]byte(`
version: 1
auth:
  enabled: true
  tokens:
    - name: a
      profile: default
      token_hash: "sha256:` + hash + `"
profiles:
  default: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithLoaded(context.Background(), l)
	ti, err := Verifier(ctx, tok, nil)
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	if ti.UserID != "a" || ti.Extra["profile"] != "default" {
		t.Fatalf("token info: %+v", ti)
	}
	if _, err := Verifier(ctx, "bogus", nil); err == nil {
		t.Fatal("bogus token accepted")
	}
}
