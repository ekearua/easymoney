// Package unionbank integrates with Union Bank of Nigeria's Virtual Account
// Service (VAS) for bank-transfer collection. The client satisfies the
// bank-transfer gateway ports; card methods are explicit unsupported stubs.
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
	"time"

	"whatsapp-payment-demo/internal/ports"
)

const (
	defaultPathPrefix = "/ubn-pwbt-mw"
	defaultTimeout    = 30 * time.Second
	maxResponseBytes  = 4 << 20
)

// ErrUnsupported is returned when a caller invokes a card-checkout method on
// the Union Bank bank-transfer client.
var ErrUnsupported = errors.New("unionbank: operation is not supported by the virtual-account provider")

// InstructionLookup resolves a payment's stored bank-transfer instruction so
// status queries can use the Union Bank linking reference rather than the
// merchant transaction reference.
type InstructionLookup interface {
	VirtualAccountInstructionByPaymentReference(ctx context.Context, reference string) (ports.TransferInstruction, error)
}

// Options configures the Union Bank client.
type Options struct {
	BaseURL      string
	PathPrefix   string
	PublicKey    string
	PrivateKey   string
	Timeout      time.Duration
	ExpiryHours  int
	Now          func() time.Time
	Instructions InstructionLookup
}

// Client is the Union Bank VAS adapter.
type Client struct {
	baseURL      string
	pathPrefix   string
	publicKey    string
	privateKey   string
	http         *http.Client
	now          func() time.Time
	expiryHours  int
	instructions InstructionLookup
	token        *tokenManager
}

// New creates a Union Bank client. An empty PathPrefix uses the documented
// "/ubn-pwbt-mw" prefix; "/" explicitly selects an empty (root) prefix.
func New(options Options) *Client {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	expiryHours := options.ExpiryHours
	if expiryHours <= 0 {
		expiryHours = 1
	}
	httpClient := &http.Client{Timeout: timeout}
	baseURL := strings.TrimRight(strings.TrimSpace(options.BaseURL), "/")
	prefix := normalizePathPrefix(options.PathPrefix)
	client := &Client{
		baseURL:      baseURL,
		pathPrefix:   prefix,
		publicKey:    strings.TrimSpace(options.PublicKey),
		privateKey:   options.PrivateKey,
		http:         httpClient,
		now:          now,
		expiryHours:  expiryHours,
		instructions: options.Instructions,
	}
	client.token = &tokenManager{
		publicKey:  client.publicKey,
		privateKey: client.privateKey,
		authURL:    baseURL + prefix + "/v1/merchant/authenticate",
		http:       httpClient,
		now:        now,
	}
	return client
}

func normalizePathPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	switch prefix {
	case "":
		return defaultPathPrefix
	case "/":
		return ""
	}
	prefix = strings.TrimRight(prefix, "/")
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return prefix
}

// APIError is a Union Bank business or HTTP error carrying the provider code.
type APIError struct {
	Code    string
	Message string
}

func (e *APIError) Error() string {
	code := strings.TrimSpace(e.Code)
	message := strings.TrimSpace(e.Message)
	if code == "" {
		return "unionbank: " + message
	}
	if message == "" {
		return "unionbank: " + code
	}
	return fmt.Sprintf("unionbank: %s (%s)", message, code)
}

// IsCode reports whether err is a Union Bank APIError with the given code.
func IsCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && strings.EqualFold(strings.TrimSpace(apiErr.Code), strings.TrimSpace(code))
}

// doAuthorized performs a JSON request against a merchant API path using the
// cached Bearer token. HTTP 401 or business code S1 invalidates the token and
// retries once.
func (c *Client) doAuthorized(ctx context.Context, method, path string, payload, target any) error {
	if strings.TrimSpace(c.baseURL) == "" {
		return errors.New("unionbank: base URL is required")
	}
	var body []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("unionbank: encode request: %w", err)
		}
		body = encoded
	}
	endpoint := c.baseURL + c.pathPrefix + path
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.token.AccessToken(ctx)
		if err != nil {
			return err
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return fmt.Errorf("unionbank: build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("unionbank: request failed: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("unionbank: read response: %w", readErr)
		}
		var probe struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &probe)
		if resp.StatusCode == http.StatusUnauthorized || strings.EqualFold(strings.TrimSpace(probe.Code), "S1") {
			c.token.Invalidate()
			if attempt == 0 {
				continue
			}
			code := strings.TrimSpace(probe.Code)
			if code == "" {
				code = "S1"
			}
			message := strings.TrimSpace(probe.Message)
			if message == "" {
				message = fmt.Sprintf("unauthorized (HTTP %d)", resp.StatusCode)
			}
			return &APIError{Code: code, Message: message}
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			code := strings.TrimSpace(probe.Code)
			if code == "" {
				code = fmt.Sprintf("HTTP_%d", resp.StatusCode)
			}
			message := strings.TrimSpace(probe.Message)
			if message == "" {
				message = truncate(string(raw))
			}
			return &APIError{Code: code, Message: message}
		}
		if target != nil {
			if err := json.Unmarshal(raw, target); err != nil {
				return fmt.Errorf("unionbank: decode response: %w", err)
			}
		}
		return nil
	}
	return errors.New("unionbank: request failed after token refresh")
}

func truncate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}
