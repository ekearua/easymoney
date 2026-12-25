package unionbank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
	Code        string `json:"code"`
	Message     string `json:"message"`
}

type tokenManager struct {
	publicKey  string
	privateKey string
	authURL    string
	http       *http.Client
	now        func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

// AccessToken returns a cached token or refreshes it from the authenticate
// endpoint. Tokens refresh before expiry with a margin capped at 60 seconds.
func (tm *tokenManager) AccessToken(ctx context.Context) (string, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.token != "" && tm.now().Before(tm.expiresAt) {
		return tm.token, nil
	}
	return tm.refresh(ctx)
}

// Invalidate discards the cached token so the next call refreshes.
func (tm *tokenManager) Invalidate() {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.token = ""
	tm.expiresAt = time.Time{}
}

// refresh acquires a fresh access token. Must be called with tm.mu held.
func (tm *tokenManager) refresh(ctx context.Context) (string, error) {
	if strings.TrimSpace(tm.publicKey) == "" || tm.privateKey == "" {
		return "", errors.New("unionbank: public key and private key are required for authentication")
	}
	payload, err := json.Marshal(struct {
		PublicKey  string `json:"publickey"`
		PrivateKey string `json:"privatekey"`
	}{PublicKey: tm.publicKey, PrivateKey: tm.privateKey})
	if err != nil {
		return "", fmt.Errorf("unionbank auth: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tm.authURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("unionbank auth: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := tm.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("unionbank auth: request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("unionbank auth: read response: %w", err)
	}
	var decoded tokenResponse
	_ = json.Unmarshal(raw, &decoded)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		code := strings.TrimSpace(decoded.Code)
		if code == "" {
			code = fmt.Sprintf("HTTP_%d", resp.StatusCode)
		}
		message := strings.TrimSpace(decoded.Message)
		if message == "" {
			message = truncate(string(raw))
		}
		return "", &APIError{Code: code, Message: message}
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return "", fmt.Errorf("unionbank auth: decode response: %w", err)
	}
	if strings.TrimSpace(decoded.Code) != "00" || strings.TrimSpace(decoded.AccessToken) == "" {
		code := strings.TrimSpace(decoded.Code)
		if code == "" {
			code = "INVALID_RESPONSE"
		}
		return "", &APIError{Code: code, Message: strings.TrimSpace(decoded.Message)}
	}
	expiresIn := decoded.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 1800
	}
	lifetime := time.Duration(expiresIn) * time.Second
	margin := 60 * time.Second
	if tenth := lifetime / 10; tenth < margin {
		margin = tenth
	}
	if margin < 0 {
		margin = 0
	}
	now := tm.now()
	tm.token = strings.TrimSpace(decoded.AccessToken)
	tm.expiresAt = now.Add(lifetime - margin)
	return tm.token, nil
}
