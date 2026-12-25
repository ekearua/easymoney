package unionbank

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testPublicKey  = "pub_test_key"
	testPrivateKey = "0123456789abcdef" // 16 raw UTF-8 bytes (AES-128 + auth)
)

func testClientOptions(baseURL string) Options {
	return Options{
		BaseURL:    baseURL,
		PublicKey:  testPublicKey,
		PrivateKey: testPrivateKey,
		Now:        func() time.Time { return time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) },
	}
}

func TestAuthCachesTokenAndSendsCredentials(t *testing.T) {
	t.Parallel()
	var authCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ubn-pwbt-mw/v1/merchant/authenticate":
			authCalls.Add(1)
			if r.Method != http.MethodPost {
				t.Fatalf("auth method = %s", r.Method)
			}
			var payload struct {
				PublicKey  string `json:"publickey"`
				PrivateKey string `json:"privatekey"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode auth body: %v", err)
			}
			if payload.PublicKey != testPublicKey || payload.PrivateKey != testPrivateKey {
				t.Fatalf("unexpected auth credentials: %+v", payload)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "token-1", "expires_in": 1800, "code": "00", "message": "authentication successful",
			})
		case "/ubn-pwbt-mw/v1/merchant/account/transaction":
			if got := r.Header.Get("Authorization"); got != "Bearer token-1" {
				t.Fatalf("Authorization = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transactions": []any{}, "code": "SUCCESS", "message": "Successful",
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := New(testClientOptions(srv.URL))
	ctx := context.Background()
	if _, err := client.QueryTransactions(ctx, TransactionQuery{LinkingReference: "L-1"}); err != nil {
		t.Fatalf("first query: %v", err)
	}
	if _, err := client.QueryTransactions(ctx, TransactionQuery{LinkingReference: "L-2"}); err != nil {
		t.Fatalf("second query: %v", err)
	}
	if got := authCalls.Load(); got != 1 {
		t.Fatalf("auth calls = %d, want 1 (cached token reused)", got)
	}
}

func TestAuthorizedRequestRetriesOnceAfterInvalidToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "http 401", status: http.StatusUnauthorized, body: `{"code":"S1","message":"Invalid credentials"}`},
		{name: "business code S1", status: http.StatusOK, body: `{"code":"S1","message":"Invalid credentials"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var authCalls, apiCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/ubn-pwbt-mw/v1/merchant/authenticate":
					n := authCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "token-" + string(rune('0'+n)), "expires_in": 1800, "code": "00",
					})
				case "/ubn-pwbt-mw/v1/merchant/account/transaction":
					apiCalls.Add(1)
					if apiCalls.Load() == 1 {
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"transactions": []any{}, "code": "SUCCESS", "message": "Successful",
					})
				default:
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()

			client := New(testClientOptions(srv.URL))
			if _, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "L-1"}); err != nil {
				t.Fatalf("expected retry success, got %v", err)
			}
			if got := authCalls.Load(); got != 2 {
				t.Fatalf("auth calls = %d, want 2", got)
			}
			if got := apiCalls.Load(); got != 2 {
				t.Fatalf("api calls = %d, want 2", got)
			}
		})
	}
}

func TestAuthorizedRequestDoesNotRetryForever(t *testing.T) {
	t.Parallel()
	var authCalls, apiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ubn-pwbt-mw/v1/merchant/authenticate":
			n := authCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "token-" + string(rune('0'+n)), "expires_in": 1800, "code": "00",
			})
		case "/ubn-pwbt-mw/v1/merchant/account/transaction":
			apiCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"S1","message":"Invalid credentials"}`))
		}
	}))
	defer srv.Close()

	client := New(testClientOptions(srv.URL))
	_, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "L-1"})
	if err == nil || !IsCode(err, "S1") {
		t.Fatalf("want S1 APIError, got %v", err)
	}
	if got := apiCalls.Load(); got != 2 {
		t.Fatalf("api calls = %d, want 2", got)
	}
	if got := authCalls.Load(); got != 2 {
		t.Fatalf("auth calls = %d, want 2", got)
	}
}

func TestPathPrefixNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		prefix     string
		wantPrefix string
	}{
		{name: "empty uses documented default", prefix: "", wantPrefix: "/ubn-pwbt-mw"},
		{name: "root slash disables prefix", prefix: "/", wantPrefix: ""},
		{name: "custom prefix trimmed", prefix: "/custom/", wantPrefix: "/custom"},
		{name: "prefix gets leading slash", prefix: "api/v1", wantPrefix: "/api/v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var authPath, apiPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.wantPrefix+"/v1/merchant/authenticate" {
					authPath = r.URL.Path
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "token", "expires_in": 1800, "code": "00",
					})
					return
				}
				if r.URL.Path == tc.wantPrefix+"/v1/merchant/account/transaction" {
					apiPath = r.URL.Path
					_ = json.NewEncoder(w).Encode(map[string]any{
						"transactions": []any{}, "code": "SUCCESS", "message": "Successful",
					})
					return
				}
				t.Fatalf("unexpected path %s", r.URL.Path)
			}))
			defer srv.Close()

			options := testClientOptions(srv.URL)
			options.PathPrefix = tc.prefix
			client := New(options)
			if _, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "L-1"}); err != nil {
				t.Fatalf("query: %v", err)
			}
			if authPath == "" || apiPath == "" {
				t.Fatalf("authPath=%q apiPath=%q", authPath, apiPath)
			}
		})
	}
}

func TestAuthBusinessErrorIsAPIError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "S1", "message": "Invalid credentials"})
	}))
	defer srv.Close()

	client := New(testClientOptions(srv.URL))
	_, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "L-1"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "S1" || apiErr.Message != "Invalid credentials" {
		t.Fatalf("want S1 APIError, got %v", err)
	}
	if !IsCode(err, "s1") {
		t.Fatalf("IsCode should be case-insensitive")
	}
	if IsCode(err, "S12") {
		t.Fatalf("unexpected S12 match")
	}
}

func TestAuthorizedRequestRequiresBaseURL(t *testing.T) {
	t.Parallel()
	client := New(Options{PublicKey: testPublicKey, PrivateKey: testPrivateKey})
	_, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "L-1"})
	if err == nil {
		t.Fatal("expected error for missing base URL")
	}
}
