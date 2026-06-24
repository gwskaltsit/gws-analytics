package auth

import (
	"context"

	"gws-prod/internal/crypto"
)

// AuthCtx is the result of successful auth, placed into request.Context() by the middleware.
//
//	User   — authenticated user (cookie session OR X-API-Key)
//	Cipher — *crypto.CryptoManager built from DEK_user; used by registries
//	         to encrypt/decrypt per-user data
//	SID    — store directory id (= sha256(apiKey)[:16] = first 16 chars of APIKeyHash).
//	         Handlers need it to build paths in registries: trading/{sid}/...
//
// Handlers retrieve AuthCtx via FromCtx(r.Context()). NO globals — everything via DI.
type AuthCtx struct {
	User   *User
	Cipher *crypto.CryptoManager
	SID    string
	// Scope — "" = full access (cookie/X-API-Key). ScopeImport = a restricted
	// principal (extension import token): allowed ONLY on import endpoints.
	Scope string
	// TokenLabel — label of the import token (as the user named it in Settings).
	// Non-empty only when Scope=ScopeImport; becomes the label of live instances.
	TokenLabel string
	// TokenIDHash — stable public id of the import token. Written to the live instance
	// so the UI resolves the current token name on the fly (not a snapshot taken at sync time).
	TokenIDHash string
}

// ScopeImport — principal restricted to import endpoints (extension import token).
const ScopeImport = "import"

type ctxKey struct{}

var authCtxKey = ctxKey{}

// WithAuth stores AuthCtx in ctx.
func WithAuth(ctx context.Context, ac *AuthCtx) context.Context {
	return context.WithValue(ctx, authCtxKey, ac)
}

// FromCtx retrieves AuthCtx. nil if the middleware did not set it (= unauthenticated).
func FromCtx(ctx context.Context) *AuthCtx {
	if v, ok := ctx.Value(authCtxKey).(*AuthCtx); ok {
		return v
	}
	return nil
}
