package application

import (
	"context"
	"time"

	"codex-lb/internal/domain"
)

func ImagesOnlyError() *ProxyError {
	return &ProxyError{Code: "images_only", Status: 403, Message: "This API key only allows image generation and editing"}
}

// RequireGeneralKey denies all non-image proxy operations for a restricted
// credential. Apply it both at ingress and when reloading a key after queuing.
func RequireGeneralKey(key domain.APIKey, err error) (domain.APIKey, error) {
	if err == nil && key.OnlyImages() {
		return domain.APIKey{}, ImagesOnlyError()
	}
	return key, err
}

func activeProxyKey(ctx context.Context, store APIKeys, keyID string, now time.Time) (domain.APIKey, error) {
	key, err := store.GetAPIKey(ctx, keyID)
	if err != nil || !key.IsActive || key.ExpiresAt != nil && !key.ExpiresAt.After(now) {
		return domain.APIKey{}, &ProxyError{Code: "invalid_api_key", Status: 401, Message: "Invalid or expired API key"}
	}
	return key, nil
}
