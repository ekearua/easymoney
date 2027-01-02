package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	value, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, value)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// clearAmbientProviderEnv neutralizes provider-selection variables that this
// developer shell or CI runner may export globally, so each Load test starts
// from the documented development defaults.
func clearAmbientProviderEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"SCREENING_PROVIDER", "CAC_PROVIDER", "FIRS_PROVIDER", "LOCATION_PROVIDER",
		"DOC_AUTH_PROVIDER", "ADVERSE_MEDIA_PROVIDER", "PAYMENT_SCREENING_PROVIDER", "LIVENESS_PROVIDER",
		"DATA_PROVIDER", "IDENTITY_PROVIDER", "PAYMENT_PROVIDER",
		"BANK_TRANSFER_MODE", "UNIONBANK_ENABLED", "UNIONBANK_BASE_URL",
		"UNIONBANK_PUBLIC_KEY", "UNIONBANK_PRIVATE_KEY",
		"UNIONBANK_TIMEOUT", "UNIONBANK_DVA_EXPIRY_HOURS",
		"INTERSWITCH_CLIENT_ID", "INTERSWITCH_CLIENT_SECRET",
		"INTERSWITCH_QUICKTELLER_CLIENT_ID", "INTERSWITCH_QUICKTELLER_CLIENT_SECRET",
		"INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "INTERSWITCH_QUICKTELLER_PAY_ITEM_ID",
		"INTERSWITCH_MERCHANT_CODE",
		"INTERSWITCH_WEBHOOK_SECRET", "INTERSWITCH_WALLETS_ENABLED",
		"INTERSWITCH_CHECKOUT_MODE", "INTERSWITCH_TRANSFER_BASE_URL",
		"INTERSWITCH_TOKEN_URL", "INTERSWITCH_PAYMENT_TOKEN_URL",
		"VTPASS_API_KEY", "VTPASS_PUBLIC_KEY", "VTPASS_SECRET_KEY",
		"DOJAH_APP_ID", "DOJAH_SECRET_KEY",
		"PAYOUT_PROVIDER", "REFUND_PROVIDER",
	} {
		t.Setenv(key, "")
	}
	unsetEnvForTest(t, "UNIONBANK_PATH_PREFIX")
	t.Setenv("APP_ENV", "development")
}

func TestUnionBankLoadDefaultsAndExplicitValues(t *testing.T) {
	clearAmbientProviderEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.UnionBankEnabled {
		t.Fatal("Union Bank should be disabled by default")
	}
	if cfg.UnionBankBaseURL != "" {
		t.Fatalf("base URL must have no default, got %q", cfg.UnionBankBaseURL)
	}
	if cfg.UnionBankPathPrefix != "/ubn-pwbt-mw" {
		t.Fatalf("default path prefix = %q", cfg.UnionBankPathPrefix)
	}
	if cfg.UnionBankTimeout != 30*time.Second {
		t.Fatalf("default timeout = %v", cfg.UnionBankTimeout)
	}
	if cfg.UnionBankDVAExpiryHours != 1 {
		t.Fatalf("default expiry hours = %d", cfg.UnionBankDVAExpiryHours)
	}
	if cfg.BankTransferMode != "interswitch" {
		t.Fatalf("default bank transfer mode = %q", cfg.BankTransferMode)
	}

	clearAmbientProviderEnv(t)
	t.Setenv("UNIONBANK_ENABLED", "true")
	t.Setenv("UNIONBANK_BASE_URL", " http://10.65.0.154:7777/ ")
	t.Setenv("UNIONBANK_PATH_PREFIX", "/custom-prefix")
	t.Setenv("UNIONBANK_PUBLIC_KEY", " pub-123 ")
	t.Setenv("UNIONBANK_PRIVATE_KEY", "0123456789abcdef")
	t.Setenv("UNIONBANK_TIMEOUT", "12s")
	t.Setenv("UNIONBANK_DVA_EXPIRY_HOURS", "4")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load explicit: %v", err)
	}
	if !cfg.UnionBankEnabled {
		t.Fatal("Union Bank should be enabled")
	}
	if cfg.UnionBankBaseURL != "http://10.65.0.154:7777" {
		t.Fatalf("base URL = %q", cfg.UnionBankBaseURL)
	}
	if cfg.UnionBankPathPrefix != "/custom-prefix" {
		t.Fatalf("path prefix = %q", cfg.UnionBankPathPrefix)
	}
	if cfg.UnionBankPublicKey != "pub-123" {
		t.Fatalf("public key = %q", cfg.UnionBankPublicKey)
	}
	if cfg.UnionBankPrivateKey != "0123456789abcdef" {
		t.Fatalf("private key = %q", cfg.UnionBankPrivateKey)
	}
	if cfg.UnionBankTimeout != 12*time.Second {
		t.Fatalf("timeout = %v", cfg.UnionBankTimeout)
	}
	if cfg.UnionBankDVAExpiryHours != 4 {
		t.Fatalf("expiry hours = %d", cfg.UnionBankDVAExpiryHours)
	}
}

func TestUnionBankPathPrefixEmptyAndRootMeanRoot(t *testing.T) {
	for _, value := range []string{"", "/"} {
		t.Run("value="+value, func(t *testing.T) {
			clearAmbientProviderEnv(t)
			t.Setenv("UNIONBANK_PATH_PREFIX", value)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.UnionBankPathPrefix != "/" {
				t.Fatalf("path prefix = %q, want root marker /", cfg.UnionBankPathPrefix)
			}
		})
	}
}

func TestUnionBankModeValidation(t *testing.T) {
	clearAmbientProviderEnv(t)
	t.Setenv("BANK_TRANSFER_MODE", "unionbank")
	t.Setenv("UNIONBANK_BASE_URL", "http://10.65.0.154:7777")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load mode=unionbank: %v", err)
	}
	if cfg.BankTransferMode != "unionbank" || !cfg.UnionBankEnabled {
		t.Fatalf("mode=%q enabled=%v", cfg.BankTransferMode, cfg.UnionBankEnabled)
	}

	clearAmbientProviderEnv(t)
	t.Setenv("BANK_TRANSFER_MODE", "UNIONBANK")
	t.Setenv("UNIONBANK_BASE_URL", "http://10.65.0.154:7777")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load upper-case mode: %v", err)
	}
	if cfg.BankTransferMode != "unionbank" || !cfg.UnionBankEnabled {
		t.Fatalf("normalized mode=%q enabled=%v", cfg.BankTransferMode, cfg.UnionBankEnabled)
	}

	clearAmbientProviderEnv(t)
	t.Setenv("BANK_TRANSFER_MODE", "unionbank")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "UNIONBANK_BASE_URL") {
		t.Fatalf("expected missing base URL error, got %v", err)
	}

	clearAmbientProviderEnv(t)
	t.Setenv("BANK_TRANSFER_MODE", "simulate")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "BANK_TRANSFER_MODE") {
		t.Fatalf("expected mode rejection, got %v", err)
	}
}

func TestUnionBankValidationErrors(t *testing.T) {
	cases := []struct {
		name   string
		setenv map[string]string
		want   string
	}{
		{
			name:   "enabled without base URL",
			setenv: map[string]string{"UNIONBANK_ENABLED": "true"},
			want:   "UNIONBANK_BASE_URL",
		},
		{
			name:   "non-positive timeout",
			setenv: map[string]string{"UNIONBANK_TIMEOUT": "0s"},
			want:   "UNIONBANK_TIMEOUT",
		},
		{
			name:   "negative timeout",
			setenv: map[string]string{"UNIONBANK_TIMEOUT": "-5s"},
			want:   "UNIONBANK_TIMEOUT",
		},
		{
			name:   "non-positive expiry",
			setenv: map[string]string{"UNIONBANK_DVA_EXPIRY_HOURS": "0"},
			want:   "UNIONBANK_DVA_EXPIRY_HOURS",
		},
		{
			name:   "path prefix missing leading slash",
			setenv: map[string]string{"UNIONBANK_PATH_PREFIX": "ubn-pwbt-mw"},
			want:   "UNIONBANK_PATH_PREFIX",
		},
		{
			name:   "path prefix trailing slash",
			setenv: map[string]string{"UNIONBANK_PATH_PREFIX": "/ubn/"},
			want:   "UNIONBANK_PATH_PREFIX",
		},
		{
			name:   "private key too short",
			setenv: map[string]string{"UNIONBANK_PRIVATE_KEY": "short"},
			want:   "UNIONBANK_PRIVATE_KEY",
		},
		{
			name:   "private key invalid AES length",
			setenv: map[string]string{"UNIONBANK_PRIVATE_KEY": strings.Repeat("k", 20)},
			want:   "UNIONBANK_PRIVATE_KEY",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAmbientProviderEnv(t)
			for key, value := range tc.setenv {
				t.Setenv(key, value)
			}
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}

	for _, key := range []string{
		"0123456789abcdef",
		strings.Repeat("a", 24),
		strings.Repeat("b", 32),
	} {
		t.Run("valid key length "+string(rune('0'+len(key)/8)), func(t *testing.T) {
			clearAmbientProviderEnv(t)
			t.Setenv("UNIONBANK_PRIVATE_KEY", key)
			if _, err := Load(); err != nil {
				t.Fatalf("key length %d rejected: %v", len(key), err)
			}
		})
	}
}

func TestUnionBankProductionRequirements(t *testing.T) {
	setProductionEnvForUnionBank := func(t *testing.T) {
		t.Helper()
		clearAmbientProviderEnv(t)
		setProductionBaseEnv(t)
		t.Setenv("UNIONBANK_ENABLED", "")
		t.Setenv("BANK_TRANSFER_MODE", "unionbank")
		t.Setenv("UNIONBANK_BASE_URL", "http://10.65.0.90:7777")
		t.Setenv("UNIONBANK_PUBLIC_KEY", "pub-key")
		t.Setenv("UNIONBANK_PRIVATE_KEY", "0123456789abcdef")
	}

	t.Run("valid", func(t *testing.T) {
		setProductionEnvForUnionBank(t)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !cfg.UnionBankEnabled {
			t.Fatal("expected Union Bank enabled in production")
		}
	})

	for _, key := range []string{"UNIONBANK_BASE_URL", "UNIONBANK_PUBLIC_KEY", "UNIONBANK_PRIVATE_KEY"} {
		t.Run("missing "+key, func(t *testing.T) {
			setProductionEnvForUnionBank(t)
			t.Setenv(key, "")
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("expected error containing %q, got %v", key, err)
			}
		})
	}

	t.Run("invalid key length", func(t *testing.T) {
		setProductionEnvForUnionBank(t)
		t.Setenv("UNIONBANK_PRIVATE_KEY", "wrong-length")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "UNIONBANK_PRIVATE_KEY") {
			t.Fatalf("expected key length error, got %v", err)
		}
	})

	t.Run("validateProductionRails requires keys", func(t *testing.T) {
		cfg := Config{
			PaymentProvider:                "interswitch",
			InterswitchCheckoutMode:        "LIVE",
			InterswitchWalletsEnabled:      true,
			InterswitchClientID:            "client-id",
			InterswitchClientSecret:        "client-secret",
			InterswitchPaymentClientID:     "payment-client-id",
			InterswitchPaymentClientSecret: "payment-client-secret",
			InterswitchPaymentMerchantCode: "merchant-code",
			InterswitchWebhookSecret:       "webhook-secret",
			BankTransferMode:               "unionbank",
			PayoutProvider:                 "interswitch",
			RefundProvider:                 "interswitch",
			InterswitchTransferBaseURL:     "https://live.transfer.example.com",
			DataProvider:                   "vtpass",
			IdentityProvider:               "ninbvnportal",
			NINBVNPortalKey:                "nin-key",
			ScreeningProvider:              "http",
			ScreeningAPIBase:               "https://screen.example.com",
		}
		if err := validateProductionRails(cfg); err == nil || !strings.Contains(err.Error(), "UNIONBANK_BASE_URL") {
			t.Fatalf("expected UNIONBANK_BASE_URL error, got %v", err)
		}
		cfg.UnionBankEnabled = true
		cfg.UnionBankBaseURL = "http://10.65.0.90:7777"
		cfg.UnionBankPublicKey = "pub"
		if err := validateProductionRails(cfg); err == nil || !strings.Contains(err.Error(), "UNIONBANK_PRIVATE_KEY") {
			t.Fatalf("expected UNIONBANK_PRIVATE_KEY error, got %v", err)
		}
		cfg.UnionBankPrivateKey = "0123456789abcdef"
		if err := validateProductionRails(cfg); err != nil {
			t.Fatalf("fully live unionbank config rejected: %v", err)
		}
	})
}
