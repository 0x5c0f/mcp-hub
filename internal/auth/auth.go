// Package auth implements token generation/hashing, bearer verification and
// profile binding for mcp-hub.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

const tokenPrefix = "mcphub_"

type loadedKey struct{}
type profileKey struct{}
type tokenNameKey struct{}

// WithLoaded stores the immutable config snapshot in ctx.
func WithLoaded(ctx context.Context, l *config.Loaded) context.Context {
	return context.WithValue(ctx, loadedKey{}, l)
}

// LoadedFromContext returns the snapshot stored in ctx.
func LoadedFromContext(ctx context.Context) *config.Loaded {
	l, _ := ctx.Value(loadedKey{}).(*config.Loaded)
	return l
}

// WithProfile stores the authenticated profile name in ctx (used when auth disabled).
func WithProfile(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, profileKey{}, name)
}

// ProfileFromContext returns the authenticated profile name.
func ProfileFromContext(ctx context.Context) string {
	p, _ := ctx.Value(profileKey{}).(string)
	return p
}

// TokenNameFromContext returns the authenticated token entry name.
func TokenNameFromContext(ctx context.Context) string {
	n, _ := ctx.Value(tokenNameKey{}).(string)
	return n
}

// GenerateToken creates a new random token and its sha256 hex digest.
func GenerateToken() (token string, hashHex string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	token = tokenPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	return token, HashToken(token), nil
}

// HashToken returns the lowercase hex sha256 of the token string.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// VerifyToken finds a matching token entry in the loaded config using a
// constant-time comparison over every configured entry.
func VerifyToken(loaded *config.Loaded, token string) (config.TokenEntry, bool) {
	if loaded == nil || token == "" {
		return config.TokenEntry{}, false
	}
	sum := sha256.Sum256([]byte(token))
	got := []byte(hex.EncodeToString(sum[:]))
	var matched config.TokenEntry
	found := false
	for _, te := range loaded.Tokens {
		want := []byte(te.HashHex)
		if len(want) != len(got) {
			continue
		}
		if subtle.ConstantTimeCompare(got, want) == 1 && !te.Disabled {
			matched = te
			found = true
		}
	}
	return matched, found
}

// Verifier is a SDK TokenVerifier backed by the request snapshot.
func Verifier(ctx context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
	loaded := LoadedFromContext(ctx)
	te, ok := VerifyToken(loaded, token)
	if !ok {
		return nil, sdkauth.ErrInvalidToken
	}
	if _, ok := loaded.Profiles[te.Profile]; !ok {
		return nil, sdkauth.ErrInvalidToken
	}
	return &sdkauth.TokenInfo{
		UserID: te.Name,
		Extra: map[string]any{
			"profile":    te.Profile,
			"token_name": te.Name,
		},
	}, nil
}

type jsonErrorWriter struct {
	http.ResponseWriter
	status  int
	swallow bool
	wrote   bool
}

func (w *jsonErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *jsonErrorWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *jsonErrorWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.status = code
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		w.swallow = true
		w.wrote = true
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json")
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.ResponseWriter.WriteHeader(code)
			_, _ = w.ResponseWriter.Write([]byte(`{"error":"unauthorized"}`))
		} else {
			w.ResponseWriter.WriteHeader(code)
			_, _ = w.ResponseWriter.Write([]byte(`{"error":"forbidden"}`))
		}
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *jsonErrorWriter) Write(b []byte) (int, error) {
	if w.swallow {
		return len(b), nil
	}
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// RequireWithProfile wraps Require and injects profile/token into context
// before invoking the downstream handler.
func RequireWithProfile() func(http.Handler) http.Handler {
	sdk := sdkauth.RequireBearerToken(Verifier, &sdkauth.RequireBearerTokenOptions{
		AllowMissingExpiration: true,
	})
	return func(next http.Handler) http.Handler {
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loaded := LoadedFromContext(r.Context())
			if loaded == nil {
				http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
				return
			}
			ti := sdkauth.TokenInfoFromContext(r.Context())
			if ti == nil {
				jw := &jsonErrorWriter{ResponseWriter: w}
				jw.WriteHeader(http.StatusUnauthorized)
				return
			}
			profile, _ := ti.Extra["profile"].(string)
			tokenName, _ := ti.Extra["token_name"].(string)
			if profile == "" || loaded.Profiles[profile] == nil {
				jw := &jsonErrorWriter{ResponseWriter: w}
				jw.WriteHeader(http.StatusUnauthorized)
				return
			}
			ctx := WithProfile(r.Context(), profile)
			ctx = context.WithValue(ctx, tokenNameKey{}, tokenName)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
		authed := sdk(inner)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loaded := LoadedFromContext(r.Context())
			if loaded == nil {
				http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
				return
			}
			if !loaded.Vals.AuthEnabled {
				ctx := WithProfile(r.Context(), "default")
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			jw := &jsonErrorWriter{ResponseWriter: w}
			authed.ServeHTTP(jw, r)
		})
	}
}

// BearerToken extracts a bearer token from an Authorization header (test helper).
func BearerToken(h string) string {
	fields := strings.Fields(h)
	if len(fields) == 2 && strings.EqualFold(fields[0], "bearer") {
		return fields[1]
	}
	return ""
}
