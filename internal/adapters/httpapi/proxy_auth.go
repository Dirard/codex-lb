package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

type localProxyAccess struct{}

func (s *Server) proxyIngress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.keylessClient(r) {
			r = r.WithContext(context.WithValue(r.Context(), localProxyAccess{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

// keylessClient admits a request to keyless proxy access only when its client
// address belongs to an operator-listed unauthenticated network. The client is
// the raw peer for direct connections and the trusted-proxy-resolved address
// for proxied ones; a trusted proxy without client identity, or forwarded
// headers from an untrusted peer, never qualify. Socket or Host locality is
// not considered.
func (s *Server) keylessClient(r *http.Request) bool {
	if len(s.config.UnauthenticatedClientCIDRs) == 0 {
		return false
	}
	id := ResolveIdentity(r, s.config.TrustedProxies)
	if !id.IP.IsValid() || id.Forwarded != id.TrustedPeer {
		return false
	}
	return containsIP(s.config.UnauthenticatedClientCIDRs, id.IP)
}

func authenticateProxyKey(r *http.Request, store ProxyRepository) (domain.APIKey, error) {
	return application.RequireGeneralKey(resolveProxyKey(r, store))
}

// resolveProxyKey also accepts restricted keys. Only the dedicated Images
// handlers use it directly, keeping the decision independent of request data.
func resolveProxyKey(r *http.Request, store ProxyRepository) (domain.APIKey, error) {
	usagePath := strings.TrimSuffix(r.URL.Path, "/")
	if allowed, _ := r.Context().Value(localProxyAccess{}).(bool); allowed && len(r.Header.Values("X-Codex-Lb-Required-Capability")) == 0 && usagePath != "/v1/usage" && usagePath != "/api/codex/usage" {
		settings, err := store.LoadSettings(r.Context())
		if err != nil {
			return domain.APIKey{}, err
		}
		if !settings.APIKeyAuthEnabled {
			// Keep recognized keys bound to their own ledger. Their scope
			// may change while waiting. Local tools can still use placeholders.
			if value := bearerKeyValue(r); value != "" {
				key, err := findKeyBySecret(r.Context(), store, value)
				if !errors.Is(err, domain.ErrNotFound) {
					return activeBearerKey(key, err)
				}
			}
			return store.GetAPIKey(r.Context(), domain.LocalProxyKeyID)
		}
	}
	return authenticateBearerKey(r, store)
}

// authenticateBearerKey never substitutes a local or administrator principal.
func authenticateBearerKey(r *http.Request, store interface {
	FindAPIKeyByHash(context.Context, string) (domain.APIKey, error)
}) (domain.APIKey, error) {
	return authenticateKeyValue(r, store, bearerKeyValue(r))
}

func bearerKeyValue(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	parts := strings.Fields(values[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 4096 {
		return ""
	}
	return parts[1]
}

// authenticateKeyValue accepts a credential that hashes to an active,
// unexpired API key.
func authenticateKeyValue(r *http.Request, store interface {
	FindAPIKeyByHash(context.Context, string) (domain.APIKey, error)
}, value string) (domain.APIKey, error) {
	if value == "" || len(value) > 4096 {
		return domain.APIKey{}, invalidKey()
	}
	return activeBearerKey(findKeyBySecret(r.Context(), store, value))
}

func activeBearerKey(key domain.APIKey, err error) (domain.APIKey, error) {
	if errors.Is(err, domain.ErrNotFound) || err == nil && (!key.IsActive || key.ExpiresAt != nil && !key.ExpiresAt.After(time.Now())) {
		return domain.APIKey{}, invalidKey()
	}
	return key, err
}

// findKeyBySecret looks a secret up by its plain hash and, for a fork secret,
// by the fork hash; every key issued before forks keeps its plain hash.
func findKeyBySecret(ctx context.Context, store interface {
	FindAPIKeyByHash(context.Context, string) (domain.APIKey, error)
}, secret string) (domain.APIKey, error) {
	key, err := store.FindAPIKeyByHash(ctx, domain.APIKeyHash(secret))
	if errors.Is(err, domain.ErrNotFound) && strings.HasPrefix(secret, domain.ForkSecretPrefix) {
		key, err = store.FindAPIKeyByHash(ctx, domain.ForkKeyHash(secret))
	}
	return key, err
}
