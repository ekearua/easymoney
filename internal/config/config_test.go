package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExampleEnvTemplateLoads pins .env.example to values the loader actually
// accepts. When the simulated providers were retired the template kept
// advertising them (plus a phantom ALLOW_SIMULATED_RAILS_IN_PROD override), so
// a copied template could not boot. This guard reads the real file, applies
// every assignment in its documented development mode, and fails if the
// template drifts back to unloadable values.
func TestExampleEnvTemplateLoads(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatalf("read .env.example: %v", err)
	}
	if strings.Contains(string(raw), "ALLOW_SIMULATED_RAILS_IN_PROD") {
		t.Fatal(".env.example advertises ALLOW_SIMULATED_RAILS_IN_PROD, which the loader never reads")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("template line is not an assignment: %q", line)
		}
		t.Setenv(strings.TrimSpace(key), strings.TrimSpace(value))
	}
	if _, err := Load(); err != nil {
		t.Fatalf(".env.example no longer loads: %v", err)
	}

	t.Setenv("INTERSWITCH_VIRTUAL_ACCOUNT_BASE_URL", "https://dva.example.test/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("config with virtual-account host override does not load: %v", err)
	}
	if cfg.InterswitchVirtualAccountBaseURL != "https://dva.example.test" {
		t.Fatalf("virtual-account host override = %q", cfg.InterswitchVirtualAccountBaseURL)
	}
}

func TestProductionRequiresAtLeastOnePaymentProvider(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("PAYMENT_PROVIDER", "interswitch")
	t.Setenv("DATA_PROVIDER", "interswitch")
	t.Setenv("INTERSWITCH_CLIENT_ID", "")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "INTERSWITCH_QUICKTELLER_CLIENT_ID") {
		t.Fatalf("expected INTERSWITCH_QUICKTELLER_CLIENT_ID validation, got %v", err)
	}
}

func TestProductionAllowsInterswitchOnly(t *testing.T) {
	setProductionBaseEnv(t)
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	_, err := Load()
	if err != nil {
		t.Fatalf("interswitch-only config should be valid in production, got %v", err)
	}
}

func TestLoadKeepsInterswitchCredentialPairsSeparate(t *testing.T) {
	clearAmbientProviderEnv(t)
	t.Setenv("INTERSWITCH_CLIENT_ID", "quickteller-id")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "quickteller-secret")
	t.Setenv("INTERSWITCH_MERCHANT_CODE", "quickteller-merchant")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payments-id")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payments-secret")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "payments-merchant")
	t.Setenv("INTERSWITCH_QUICKTELLER_PAY_ITEM_ID", "payments-payitem")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.InterswitchClientID != "quickteller-id" || cfg.InterswitchClientSecret != "quickteller-secret" {
		t.Fatalf("Quickteller credentials = %q/%q", cfg.InterswitchClientID, cfg.InterswitchClientSecret)
	}
	if cfg.InterswitchMerchantCode != "quickteller-merchant" {
		t.Fatalf("Quickteller merchant = %q", cfg.InterswitchMerchantCode)
	}
	if cfg.InterswitchPaymentClientID != "payments-id" || cfg.InterswitchPaymentClientSecret != "payments-secret" {
		t.Fatalf("payment-collections credentials = %q/%q", cfg.InterswitchPaymentClientID, cfg.InterswitchPaymentClientSecret)
	}
	if cfg.InterswitchPaymentMerchantCode != "payments-merchant" || cfg.InterswitchPaymentPayItemID != "payments-payitem" {
		t.Fatalf("payment-collections merchant/pay item = %q/%q", cfg.InterswitchPaymentMerchantCode, cfg.InterswitchPaymentPayItemID)
	}
}

func TestProductionRequiresBothInterswitchCredentialPairs(t *testing.T) {
	cases := []struct {
		name string
		key  string
		want string
	}{
		{"missing_payment_client_id", "INTERSWITCH_QUICKTELLER_CLIENT_ID", "INTERSWITCH_QUICKTELLER_CLIENT_ID"},
		{"missing_payment_client_secret", "INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "INTERSWITCH_QUICKTELLER_CLIENT_SECRET"},
		{"missing_payment_merchant_code", "INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "INTERSWITCH_QUICKTELLER_MERCHANT_CODE"},
		{"missing_quickteller_client_id", "INTERSWITCH_CLIENT_ID", "INTERSWITCH_CLIENT_ID"},
		{"missing_quickteller_client_secret", "INTERSWITCH_CLIENT_SECRET", "INTERSWITCH_CLIENT_SECRET"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setProductionBaseEnv(t)
			t.Setenv(tc.key, "")
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s validation, got %v", tc.want, err)
			}
		})
	}
}

func TestInterswitchVTUReferencePrefixMustBeFourDigits(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_PROVIDER", "vtpass")
	t.Setenv("IDENTITY_PROVIDER", "ninbvnportal")
	t.Setenv("SCREENING_PROVIDER", "http")
	t.Setenv("AI_PROVIDER", "openai")
	t.Setenv("INTERSWITCH_VTU_REFERENCE_PREFIX", "14A3")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "exactly four digits") {
		t.Fatalf("expected invalid Interswitch VTU prefix error, got %v", err)
	}

	t.Setenv("INTERSWITCH_VTU_REFERENCE_PREFIX", "1453")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("valid Interswitch VTU prefix rejected: %v", err)
	}
	if cfg.InterswitchVTUReferencePrefix != "1453" {
		t.Fatalf("prefix = %q, want 1453", cfg.InterswitchVTUReferencePrefix)
	}
}

func TestInterswitchVTUItemAmountUnitValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_PROVIDER", "vtpass")
	t.Setenv("IDENTITY_PROVIDER", "ninbvnportal")
	t.Setenv("SCREENING_PROVIDER", "http")
	t.Setenv("AI_PROVIDER", "openai")
	t.Setenv("INTERSWITCH_VTU_ITEM_AMOUNT_UNIT", "dollars")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "must be minor or major") {
		t.Fatalf("expected invalid catalog amount unit error, got %v", err)
	}
}

func TestProductionRejectsInterswitchPaymentSecretWithoutClientID(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("PAYMENT_PROVIDER", "interswitch")
	t.Setenv("DATA_PROVIDER", "vtpass")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("BASE_URL", "https://example.com")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "INTERSWITCH_QUICKTELLER_CLIENT_ID") {
		t.Fatalf("expected INTERSWITCH_QUICKTELLER_CLIENT_ID validation, got %v", err)
	}
}

func TestProductionRejectsDemoCodeInChat(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("INTERSWITCH_WALLETS_ENABLED", "true")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("BASE_URL", "https://example.com")
	t.Setenv("EMAIL_DEMO_CODE_IN_CHAT", "true")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "EMAIL_DEMO_CODE_IN_CHAT") {
		t.Fatalf("expected demo-code-in-chat rejection, got %v", err)
	}
}

func TestProductionRequiresTOTPKey(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("BASE_URL", "https://example.com")
	t.Setenv("TOTP_ENABLED", "true")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "TOTP_ENCRYPTION_KEY") {
		t.Fatalf("expected missing TOTP key rejection, got %v", err)
	}
}

func TestProductionRejectsMalformedTOTPKey(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("BASE_URL", "https://example.com")
	t.Setenv("TOTP_ENABLED", "true")
	t.Setenv("TOTP_ENCRYPTION_KEY", "short")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "64 hex") {
		t.Fatalf("expected malformed TOTP key rejection, got %v", err)
	}
}

func TestProductionRequiresDataEncryptionKey(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("BASE_URL", "https://example.com")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DATA_ENCRYPTION_KEY") {
		t.Fatalf("expected missing DATA_ENCRYPTION_KEY rejection, got %v", err)
	}
}

func TestProductionRejectsMalformedDataEncryptionKey(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("BASE_URL", "https://example.com")
	t.Setenv("DATA_ENCRYPTION_KEY", "not-hex-short")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "64 hex") {
		t.Fatalf("expected malformed DATA_ENCRYPTION_KEY rejection, got %v", err)
	}
}

func TestCheckoutRenderEnv(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
		ok    bool
	}{
		{"defaults_to_hosted_fields", "", "hosted_fields", true},
		{"hosted_fields", "hosted_fields", "hosted_fields", true},
		{"legacy", "legacy", "legacy", true},
		{"rejects_unknown", "newwebpay", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			t.Setenv("INTERSWITCH_CHECKOUT_RENDER", tc.value)
			cfg, err := Load()
			if !tc.ok {
				if err == nil || !strings.Contains(err.Error(), "INTERSWITCH_CHECKOUT_RENDER") {
					t.Fatalf("expected INTERSWITCH_CHECKOUT_RENDER rejection, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.InterswitchCheckoutRender != tc.want {
				t.Fatalf("render = %q, want %q (INTERSWITCH_CHECKOUT_RENDER)", cfg.InterswitchCheckoutRender, tc.want)
			}
		})
	}
}

// setProductionBaseEnv sets the minimum environment that satisfies the
// production requirements so rail-guard tests reach the new validation
// without tripping earlier checks. It describes a fully live, real-rail
// production deployment (every secondary rail defaults to a real provider).
func setProductionBaseEnv(t *testing.T) {
	t.Helper()
	clearAmbientProviderEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ADMIN_PASSWORD_HASH", "hash")
	t.Setenv("PAYMENT_PROVIDER", "interswitch")
	t.Setenv("DATA_PROVIDER", "vtpass")
	t.Setenv("INTERSWITCH_CLIENT_ID", "cid_test_ok")
	t.Setenv("INTERSWITCH_CLIENT_SECRET", "cs_test_ok")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_ID", "payment-cid")
	t.Setenv("INTERSWITCH_QUICKTELLER_CLIENT_SECRET", "payment-cs")
	t.Setenv("INTERSWITCH_QUICKTELLER_MERCHANT_CODE", "M1000")
	t.Setenv("INTERSWITCH_WEBHOOK_SECRET", "wh_test_ok")
	t.Setenv("INTERSWITCH_WALLETS_ENABLED", "true")
	t.Setenv("INTERSWITCH_CHECKOUT_MODE", "LIVE")
	t.Setenv("INTERSWITCH_TRANSFER_BASE_URL", "https://live.transfer.example.com")
	t.Setenv("VTPASS_API_KEY", "vtpass-key")
	t.Setenv("VTPASS_PUBLIC_KEY", "vtpass-public")
	t.Setenv("VTPASS_SECRET_KEY", "vtpass-secret")
	t.Setenv("NINBVNPORTAL_API_KEY", "nin-key")
	t.Setenv("IDENTITY_PROVIDER", "ninbvnportal")
	t.Setenv("SCREENING_PROVIDER", "http")
	t.Setenv("AI_PROVIDER", "openai")
	t.Setenv("SCREENING_API_BASE", "https://screen.example.com")
	t.Setenv("WHATSAPP_VERIFY_TOKEN", "verify")
	t.Setenv("WHATSAPP_APP_SECRET", "app")
	t.Setenv("WHATSAPP_ACCESS_TOKEN", "access")
	t.Setenv("WHATSAPP_PHONE_NUMBER_ID", "phone")
	t.Setenv("WHATSAPP_GRAPH_VERSION", "v25.0")
	t.Setenv("DATA_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("BASE_URL", "https://example.com")
	t.Setenv("TOTP_ENABLED", "true")
	t.Setenv("TOTP_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
}

func TestProductionRejectsSimulatedRailsByDefault(t *testing.T) {
	setProductionBaseEnv(t)
	t.Setenv("PAYOUT_PROVIDER", "simulated")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "PAYOUT_PROVIDER") {
		t.Fatalf("expected simulated payout rail rejection, got %v", err)
	}
}

func TestProductionRejectsSimulatorProviders(t *testing.T) {
	cases := []struct{ key, value string }{
		{"REFUND_PROVIDER", "simulated"},
		{"DATA_PROVIDER", "simulated"},
		{"DATA_PROVIDER", "simulator"},
		{"IDENTITY_PROVIDER", "simulated"},
		{"SCREENING_PROVIDER", "simulated"},
		{"SCREENING_PROVIDER", "simulator"},
		{"AI_PROVIDER", "simulated"},
		{"BANK_TRANSFER_MODE", "simulate"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			setProductionBaseEnv(t)
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("expected %s rejection, got %v", tc.key, err)
			}
		})
	}
}

func TestProductionRequiresLiveRails(t *testing.T) {
	cases := []struct {
		key, value string
		want       string
	}{
		{"INTERSWITCH_CHECKOUT_MODE", "TEST", "INTERSWITCH_CHECKOUT_MODE"},
		{"INTERSWITCH_WALLETS_ENABLED", "false", "INTERSWITCH_WALLETS_ENABLED"},
		{"NINBVNPORTAL_API_KEY", "", "NINBVNPORTAL_API_KEY"},
		{"SCREENING_API_BASE", "", "SCREENING_API_BASE"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			setProductionBaseEnv(t)
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestValidateProductionRails(t *testing.T) {
	live := Config{
		PaymentProvider:                "interswitch",
		InterswitchCheckoutMode:        "LIVE",
		InterswitchWalletsEnabled:      true,
		InterswitchClientID:            "client-id",
		InterswitchClientSecret:        "client-secret",
		InterswitchPaymentClientID:     "payment-client-id",
		InterswitchPaymentClientSecret: "payment-client-secret",
		InterswitchPaymentMerchantCode: "merchant-code",
		InterswitchWebhookSecret:       "webhook-secret",
		BankTransferMode:               "interswitch",
		PayoutProvider:                 "interswitch",
		RefundProvider:                 "interswitch",
		InterswitchTransferBaseURL:     "https://live.transfer.example.com",
		DataProvider:                   "vtpass",
		IdentityProvider:               "ninbvnportal",
		NINBVNPortalKey:                "nin-key",
		ScreeningProvider:              "http",
		ScreeningAPIBase:               "https://screen.example.com",
	}
	if err := validateProductionRails(live); err != nil {
		t.Fatalf("fully live config rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing_screening_base", func(c *Config) { c.ScreeningAPIBase = "" }, "SCREENING_API_BASE"},
		{"test_checkout_mode", func(c *Config) { c.InterswitchCheckoutMode = "TEST" }, "INTERSWITCH_CHECKOUT_MODE"},
		{"missing_vtu_reference_prefix", func(c *Config) { c.DataProvider = "interswitch" }, "INTERSWITCH_VTU_REFERENCE_PREFIX"},
		{"missing_vtu_amount_unit", func(c *Config) {
			c.DataProvider = "interswitch"
			c.InterswitchVTUReferencePrefix = "1453"
			c.InterswitchVTUItemAmountUnit = ""
		}, "INTERSWITCH_VTU_ITEM_AMOUNT_UNIT"},
		{"missing_nin_key", func(c *Config) { c.NINBVNPortalKey = "" }, "NINBVNPORTAL_API_KEY"},
		{"missing_payment_client_id", func(c *Config) { c.InterswitchPaymentClientID = "" }, "INTERSWITCH_QUICKTELLER_CLIENT_ID"},
		{"missing_payment_client_secret", func(c *Config) { c.InterswitchPaymentClientSecret = "" }, "INTERSWITCH_QUICKTELLER_CLIENT_SECRET"},
		{"missing_quickteller_client_id", func(c *Config) { c.InterswitchClientID = "" }, "INTERSWITCH_CLIENT_ID"},
		{"missing_quickteller_client_secret", func(c *Config) { c.InterswitchClientSecret = "" }, "INTERSWITCH_CLIENT_SECRET"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := live
			tc.mutate(&cfg)
			err := validateProductionRails(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestCheckoutModeValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("INTERSWITCH_CHECKOUT_MODE", "bogus")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "INTERSWITCH_CHECKOUT_MODE") {
		t.Fatalf("expected INTERSWITCH_CHECKOUT_MODE rejection, got %v", err)
	}
}

func TestScreeningProviderValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("SCREENING_PROVIDER", "bogus")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "SCREENING_PROVIDER") {
		t.Fatalf("expected SCREENING_PROVIDER rejection, got %v", err)
	}
}

// TestOnboardingReminderValidation pins the reminder knobs' loader bounds: an
// attempt cap outside 1-10 and a quiet hour outside 0-23 are rejected by name,
// and the documented defaults load.
func TestOnboardingReminderValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	t.Run("rejects_attempt_cap_out_of_bounds", func(t *testing.T) {
		t.Setenv("ONBOARDING_REMINDER_MAX", "0")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "ONBOARDING_REMINDER_MAX") {
			t.Fatalf("expected ONBOARDING_REMINDER_MAX rejection, got %v", err)
		}
	})

	t.Run("rejects_quiet_hour_out_of_range", func(t *testing.T) {
		t.Setenv("ONBOARDING_REMINDER_MAX", "3")
		t.Setenv("ONBOARDING_REMINDER_QUIET_START", "24")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "ONBOARDING_REMINDER_QUIET_START") {
			t.Fatalf("expected ONBOARDING_REMINDER_QUIET_START rejection, got %v", err)
		}
	})

	t.Run("defaults_load", func(t *testing.T) {
		t.Setenv("ONBOARDING_REMINDER_MAX", "3")
		t.Setenv("ONBOARDING_REMINDER_QUIET_START", "20")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.OnboardingReminderMax != 3 || cfg.OnboardingReminderQuietStart != 20 {
			t.Fatalf("knobs not loaded: max=%d quietStart=%d", cfg.OnboardingReminderMax, cfg.OnboardingReminderQuietStart)
		}
	})
}

func TestSMSProviderValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")

	t.Run("rejects_unknown_provider", func(t *testing.T) {
		t.Setenv("SMS_PROVIDER", "bogus")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "SMS_PROVIDER") {
			t.Fatalf("expected SMS_PROVIDER rejection, got %v", err)
		}
	})

	t.Run("http_requires_base_url", func(t *testing.T) {
		t.Setenv("SMS_PROVIDER", "http")
		t.Setenv("SMS_API_BASE", "")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "SMS_API_BASE") {
			t.Fatalf("expected SMS_API_BASE rejection, got %v", err)
		}
	})

	t.Run("http_with_base_url_ok", func(t *testing.T) {
		t.Setenv("SMS_PROVIDER", "http")
		t.Setenv("SMS_API_BASE", "https://sms.example.test/rest/v1/send")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.SMSProvider != "http" || cfg.SMSAPIBase != "https://sms.example.test/rest/v1/send" {
			t.Fatalf("unexpected sms config: %+v", cfg)
		}
	})

	t.Run("webhook_ok", func(t *testing.T) {
		t.Setenv("SMS_PROVIDER", "webhook")
		t.Setenv("SMS_API_BASE", "")
		_, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestSMTPProviderValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_HOST", "")

	t.Run("rejects_unknown_provider", func(t *testing.T) {
		t.Setenv("SMTP_PROVIDER", "sendgrid")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "SMTP_PROVIDER") {
			t.Fatalf("expected SMTP_PROVIDER rejection, got %v", err)
		}
	})

	t.Run("infobip_fills_relay_endpoint", func(t *testing.T) {
		t.Setenv("SMTP_PROVIDER", "infobip")
		t.Setenv("SMTP_USERNAME", "App")
		t.Setenv("SMTP_PASSWORD", "api-key")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.SMTPHost != "smtp-api.infobip.com" || cfg.SMTPPort != 587 {
			t.Fatalf("unexpected relay endpoint: %s:%d", cfg.SMTPHost, cfg.SMTPPort)
		}
	})

	t.Run("infobip_keeps_explicit_regional_host", func(t *testing.T) {
		t.Setenv("SMTP_PROVIDER", "infobip")
		t.Setenv("SMTP_HOST", "smtp-api-us.infobip.com")
		t.Setenv("SMTP_PORT", "465")
		t.Setenv("SMTP_USERNAME", "App")
		t.Setenv("SMTP_PASSWORD", "api-key")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.SMTPHost != "smtp-api-us.infobip.com" || cfg.SMTPPort != 465 {
			t.Fatalf("explicit endpoint not respected: %s:%d", cfg.SMTPHost, cfg.SMTPPort)
		}
	})

	t.Run("infobip_requires_credentials", func(t *testing.T) {
		t.Setenv("SMTP_PROVIDER", "infobip")
		t.Setenv("SMTP_USERNAME", "")
		t.Setenv("SMTP_PASSWORD", "")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "SMTP_USERNAME") {
			t.Fatalf("expected credential rejection, got %v", err)
		}
	})

	t.Run("generic_smtp_needs_no_credentials", func(t *testing.T) {
		t.Setenv("SMTP_PROVIDER", "")
		t.Setenv("SMTP_HOST", "smtp.example.test")
		t.Setenv("SMTP_USERNAME", "")
		t.Setenv("SMTP_PASSWORD", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.SMTPHost != "smtp.example.test" {
			t.Fatalf("unexpected host: %s", cfg.SMTPHost)
		}
	})
}

func TestAIProviderValidation(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AI_PROVIDER", "bogus")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "AI_PROVIDER") {
		t.Fatalf("expected AI_PROVIDER rejection, got %v", err)
	}
}

func TestAIMaxRPMParse(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AI_PROVIDER", "openai")
	t.Setenv("AI_MAX_REQUESTS_PER_MINUTE", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AIMaxRPM != 30 {
		t.Fatalf("default AIMaxRPM = %d, want 30", cfg.AIMaxRPM)
	}
	t.Setenv("AI_MAX_REQUESTS_PER_MINUTE", "5")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AIMaxRPM != 5 {
		t.Fatalf("AIMaxRPM = %d, want 5", cfg.AIMaxRPM)
	}
	t.Setenv("AI_MAX_REQUESTS_PER_MINUTE", "-3")
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "AI_MAX_REQUESTS_PER_MINUTE") {
		t.Fatalf("expected negative AIMaxRPM rejection, got %v", err)
	}
}

func TestAIProductionGuard(t *testing.T) {
	setProductionBaseEnv(t)

	t.Setenv("AI_ENABLED", "true")
	t.Setenv("AI_PROVIDER", "simulated")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "AI_PROVIDER") {
		t.Fatalf("expected simulated AI rejection, got %v", err)
	}

	t.Setenv("AI_PROVIDER", "openai")
	t.Setenv("AI_MAX_REQUESTS_PER_MINUTE", "30")
	_, err = Load()
	if err != nil {
		t.Fatalf("live AI provider should pass the production guard, got %v", err)
	}

	t.Setenv("AI_MAX_REQUESTS_PER_MINUTE", "0")
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "AI_MAX_REQUESTS_PER_MINUTE") {
		t.Fatalf("expected zero-RPM rejection in production, got %v", err)
	}
}

// TestAMLRecordRetentionValidation pins the G6 record-keeping floor: config
// refuses a retention period below the MLPPA five-year boundary, refuses a
// RETENTION_PERIOD that asks to purge past the floor, and accepts both the
// documented default and an explicit zero (the dev/harness escape hatch).
func TestAMLRecordRetentionValidation(t *testing.T) {
	t.Setenv("AML_RECORD_RETENTION", "2160h") // 90 days: below the floor
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "AML_RECORD_RETENTION") {
		t.Fatalf("expected sub-five-year AML retention rejection, got %v", err)
	}

	t.Setenv("AML_RECORD_RETENTION", "43800h") // 5y, but RETENTION_PERIOD asks for 10y
	t.Setenv("RETENTION_PERIOD", "87600h")
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "RETENTION_PERIOD") {
		t.Fatalf("expected RETENTION_PERIOD-above-floor rejection, got %v", err)
	}

	t.Setenv("RETENTION_PERIOD", "2160h") // the template's 90d sits under the floor
	cfg, err := Load()
	if err != nil {
		t.Fatalf("5y floor with 90d retention period should load, got %v", err)
	}
	if cfg.AMLRecordRetention != 5*365*24*3600*1e9 {
		t.Fatalf("expected 5y AML floor, got %s", cfg.AMLRecordRetention)
	}

	t.Setenv("AML_RECORD_RETENTION", "0") // documented dev escape hatch
	_, err = Load()
	if err != nil {
		t.Fatalf("explicit zero should disable the floor, got %v", err)
	}
}

// TestDojahConfigDefaults pins DOJAH_BASE_URL and DOJAH_MATCH_THRESHOLD
// defaults and the trailing-slash trim, and confirms the values load.
func TestDojahConfigDefaults(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DOJAH_BASE_URL", "https://api.dojah.io/")
	t.Setenv("DOJAH_MATCH_THRESHOLD", "0.95")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DojahBaseURL != "https://api.dojah.io" {
		t.Fatalf("DOJAH_BASE_URL = %q, want trailing slash trimmed", cfg.DojahBaseURL)
	}
	if cfg.DojahMatchThreshold != 0.95 {
		t.Fatalf("DOJAH_MATCH_THRESHOLD = %v, want 0.95", cfg.DojahMatchThreshold)
	}

	t.Setenv("DOJAH_BASE_URL", "")
	t.Setenv("DOJAH_MATCH_THRESHOLD", "")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DojahBaseURL != "https://api.dojah.io" || cfg.DojahMatchThreshold != 0.85 {
		t.Fatalf("defaults not applied: base=%q threshold=%v", cfg.DojahBaseURL, cfg.DojahMatchThreshold)
	}
}

// TestDojahProviderValuesAccepted confirms every screening-style switch
// accepts the vendored value "dojah".
func TestDojahProviderValuesAccepted(t *testing.T) {
	cases := []struct{ key, value string }{
		{"SCREENING_PROVIDER", "dojah"},
		{"PAYMENT_SCREENING_PROVIDER", "dojah"},
		{"LIVENESS_PROVIDER", "dojah"},
		{"DOC_AUTH_PROVIDER", "dojah"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv("APP_ENV", "development")
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err != nil {
				t.Fatalf("Load with %s=dojah: %v", tc.key, err)
			}
		})
	}
}

// TestDojahProviderBogusRejected confirms a near-miss value still fails the
// switch validation.
func TestDojahProviderBogusRejected(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("SCREENING_PROVIDER", "dojahx")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "SCREENING_PROVIDER") {
		t.Fatalf("expected bogus SCREENING_PROVIDER rejection, got %v", err)
	}
}

// TestProductionRequiresDojahCredentials pins the credential requirement in
// production: selecting "dojah" on any lane requires DOJAH_APP_ID and
// DOJAH_SECRET_KEY.
func TestProductionRequiresDojahCredentials(t *testing.T) {
	setProductionBaseEnv(t)
	t.Setenv("SCREENING_PROVIDER", "dojah")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DOJAH_APP_ID") {
		t.Fatalf("expected DOJAH_APP_ID requirement, got %v", err)
	}

	t.Setenv("DOJAH_APP_ID", "app-id-1")
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "DOJAH_SECRET_KEY") {
		t.Fatalf("expected DOJAH_SECRET_KEY requirement, got %v", err)
	}

	t.Setenv("DOJAH_SECRET_KEY", "secret-key")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("fully-credentialed dojah config should load in production, got %v", err)
	}
	if cfg.ScreeningProvider != "dojah" {
		t.Fatalf("ScreeningProvider = %q, want dojah", cfg.ScreeningProvider)
	}
}

// TestValidateProductionDojahRails pins the shared-credential model on every
// lane that accepts "dojah": whichever lane selects it drives the same
// DOJAH_APP_ID / DOJAH_SECRET_KEY / DOJAH_BASE_URL requirement.
func TestValidateProductionDojahRails(t *testing.T) {
	live := Config{
		PaymentProvider:                "interswitch",
		InterswitchCheckoutMode:        "LIVE",
		InterswitchWalletsEnabled:      true,
		InterswitchClientID:            "client-id",
		InterswitchClientSecret:        "client-secret",
		InterswitchPaymentClientID:     "payment-client-id",
		InterswitchPaymentClientSecret: "payment-client-secret",
		InterswitchPaymentMerchantCode: "merchant-code",
		InterswitchWebhookSecret:       "webhook-secret",
		InterswitchTransferBaseURL:     "https://live.transfer.example.com",
		DataProvider:                   "vtpass",
		IdentityProvider:               "ninbvnportal",
		NINBVNPortalKey:                "nin-key",
		ScreeningProvider:              "dojah",
		DojahAppID:                     "app-id-1",
		DojahSecretKey:                 "secret-key",
		DojahBaseURL:                   "https://api.dojah.io",
		DojahMatchThreshold:            0.85,
	}
	if err := validateProductionRails(live); err != nil {
		t.Fatalf("fully live dojah config rejected: %v", err)
	}

	lanes := []struct {
		name  string
		apply func(*Config)
	}{
		{"screening", func(c *Config) {
			c.ScreeningProvider = "dojah"
			c.PaymentScreeningProvider = ""
			c.LivenessProvider = ""
			c.DocAuthenticityProvider = ""
		}},
		{"payment", func(c *Config) {
			c.ScreeningProvider = ""
			c.PaymentScreeningProvider = "dojah"
			c.LivenessProvider = ""
			c.DocAuthenticityProvider = ""
		}},
		{"liveness", func(c *Config) {
			c.ScreeningProvider = ""
			c.PaymentScreeningProvider = ""
			c.LivenessProvider = "dojah"
			c.DocAuthenticityProvider = ""
		}},
		{"docauth", func(c *Config) {
			c.ScreeningProvider = ""
			c.PaymentScreeningProvider = ""
			c.LivenessProvider = ""
			c.DocAuthenticityProvider = "dojah"
		}},
	}
	for _, lane := range lanes {
		t.Run(lane.name+"_credential_gate", func(t *testing.T) {
			cfg := live
			lane.apply(&cfg)
			cfg.DojahAppID = ""
			if err := validateProductionRails(cfg); err == nil || !strings.Contains(err.Error(), "DOJAH_APP_ID") {
				t.Fatalf("expected DOJAH_APP_ID requirement, got %v", err)
			}
			cfg.DojahAppID = "app-id-1"
			if err := validateProductionRails(cfg); err != nil {
				t.Fatalf("credentialed dojah %s lane should pass, got %v", lane.name, err)
			}
		})
	}

	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing_secret_key", func(c *Config) { c.DojahSecretKey = "" }, "DOJAH_SECRET_KEY"},
		{"empty_base_url", func(c *Config) { c.DojahBaseURL = "" }, "DOJAH_BASE_URL"},
		{"threshold_above_one", func(c *Config) { c.DojahMatchThreshold = 1.5 }, "DOJAH_MATCH_THRESHOLD"},
		{"threshold_below_zero", func(c *Config) { c.DojahMatchThreshold = -0.1 }, "DOJAH_MATCH_THRESHOLD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := live
			tc.mutate(&cfg)
			err := validateProductionRails(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}
