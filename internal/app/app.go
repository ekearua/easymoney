// Package app assembles the HTTP server, background workers, and CLI commands.
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	kafkabus "whatsapp-payment-demo/internal/bus/kafka"
	memorybus "whatsapp-payment-demo/internal/bus/memory"
	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/logging"
	"whatsapp-payment-demo/internal/ports"
	adversemedia "whatsapp-payment-demo/internal/providers/adversemedia"
	aiprovider "whatsapp-payment-demo/internal/providers/ai"
	cacprovider "whatsapp-payment-demo/internal/providers/cac"
	docauthprovider "whatsapp-payment-demo/internal/providers/docauth"
	emailprovider "whatsapp-payment-demo/internal/providers/email"
	"whatsapp-payment-demo/internal/providers/facebookmessenger"
	firsprovider "whatsapp-payment-demo/internal/providers/firs"
	geoprovider "whatsapp-payment-demo/internal/providers/geo"
	identityprovider "whatsapp-payment-demo/internal/providers/identity"
	"whatsapp-payment-demo/internal/providers/instagram"
	interswitchprovider "whatsapp-payment-demo/internal/providers/interswitch"
	livenessprovider "whatsapp-payment-demo/internal/providers/liveness"
	paymentscreening "whatsapp-payment-demo/internal/providers/paymentscreening"
	screeningprovider "whatsapp-payment-demo/internal/providers/screening"
	smsprovider "whatsapp-payment-demo/internal/providers/sms"
	"whatsapp-payment-demo/internal/providers/telegram"
	"whatsapp-payment-demo/internal/providers/tiktok"
	unionbankprovider "whatsapp-payment-demo/internal/providers/unionbank"
	"whatsapp-payment-demo/internal/providers/vtpass"
	"whatsapp-payment-demo/internal/providers/whatsapp"
	xprovider "whatsapp-payment-demo/internal/providers/x"
	"whatsapp-payment-demo/internal/ratelimit"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
	"whatsapp-payment-demo/web"
)

const adminCookieName = "wpd_admin"
const merchantCookieName = "wpd_merchant"
const agentCookieName = "wpd_agent"
const groupLeaderCookieName = "wpd_group_leader"

// App is the fully assembled payment demo.
type App struct {
	cfg                   config.Config
	logger                *slog.Logger
	store                 *store.Store
	interswitch           *interswitchprovider.Client
	quickteller           *interswitchprovider.Client
	unionbank             *unionbankprovider.Client
	telegram              *telegram.Client
	instagram             *instagram.Client
	facebookmessenger     *facebookmessenger.Client
	tiktok                *tiktok.Client
	x                     *xprovider.Client
	whatsapp              *whatsapp.Client
	payments              *service.PaymentService
	data                  *service.DataService
	bills                 *service.BillService
	conversation          *service.ConversationService
	templates             *template.Template
	limiter               *loginLimiter
	rateLimiter           ratelimit.Limiter
	rateClose             func() error
	totpKey               []byte
	sanctionsScreener     ports.SanctionsScreener
	screeningProviderName string

	// G9: adverse-media screening (the domestic-list/adverse-media lane).
	// Domestic lists are owned via the internal watchlist; this is the
	// vendor lane, defaulting to the deterministic simulator.
	adverseMediaScreener ports.AdverseMediaScreener

	// G10: biometric liveness for the Tier-3 EDD step. Defaults to the
	// deterministic simulator, which never passes a missing capture.
	livenessVerifier ports.LivenessVerifier

	// G2: payment-time counterparty screening for money-out rails (merchant
	// payout, wallet withdrawal). Defaults to the deterministic simulator so
	// the hold/interdiction semantics are live without a vendor contract.
	paymentScreener ports.PaymentScreener

	// KYB document verification. These default to their deterministic
	// simulators, so the admin review panel always has a proposal to show
	// even when no registry or geocoding vendor is configured.
	corporateRegistry ports.CorporateRegistryVerifier
	taxIDVerifier     ports.TaxIDVerifier
	locationVerifier  ports.LocationVerifier

	// G12: document authenticity (tamper detection and face-to-document
	// comparison) for the KYB document review panel. Defaults to the
	// deterministic simulator; a reviewer-verified key counts as evidence
	// only when this verifier's verdict is genuine.
	docAuthenticityVerifier ports.DocumentAuthenticityVerifier

	smsSender        ports.SMSSender
	eventBus         ports.EventBus
	publisher        *service.EventPublisher
	merchantWebhooks *service.MerchantWebhookDeliverer
	settlements      *service.SettlementService
	walletPayouts    *service.WalletPayoutService
	refunds          *service.RefundService
	disputes         *service.DisputeService
	onboardReminders *service.OnboardingReminderService
	bulkPayments     *service.BulkPaymentsService
	programPurses    *service.ProgramPursesService
	agentRemittance  *service.AgentRemittanceService
	bulkSlots        chan struct{}
	workerWg         sync.WaitGroup
	// workerPools holds the bounded worker-pool slots and per-handler gates
	// that let every tick handler run concurrently without overlapping itself
	// (internal/app/worker_pool.go).
	workerPools workerPools

	// Transactional email, used for merchant confirmation and for emailed
	// second-factor codes.
	email ports.EmailSender

	// Passkeys (nil when BASE_URL cannot give the ceremonies an origin).
	webAuthn *webauthn.WebAuthn

	// AI providers (nil when AI_ENABLED=false).
	imageReader  ports.ImageReader
	speechToText ports.SpeechToText
	chatAI       ports.ChatAI
}

// newInterswitchClients builds the two Interswitch clients. Payment collections
// authenticate with the INTERSWITCH_QUICKTELLER_CLIENT_ID/SECRET pair (checkout
// requery, DVA, wallets, refunds), while Quickteller services authenticate with
// the existing INTERSWITCH_CLIENT_ID/SECRET pair (transfers, bills/VTU, Payouts
// API). The two pairs are deliberately kept separate.
func newInterswitchClients(cfg config.Config) (payment, quickteller *interswitchprovider.Client) {
	options := interswitchprovider.Options{
		ClientID:              cfg.InterswitchPaymentClientID,
		ClientSecret:          cfg.InterswitchPaymentClientSecret,
		WebhookSecret:         cfg.InterswitchWebhookSecret,
		MerchantCode:          cfg.InterswitchPaymentMerchantCode,
		PayItemID:             cfg.InterswitchPaymentPayItemID,
		BaseURL:               cfg.InterswitchBaseURL,
		VirtualAccountBaseURL: cfg.InterswitchVirtualAccountBaseURL,
		WalletBaseURL:         cfg.InterswitchMerchantWalletBaseURL,
		TokenURL:              cfg.InterswitchPaymentTokenURL,
		CheckoutBaseURL:       cfg.InterswitchCheckoutBaseURL,
		Mode:                  cfg.InterswitchCheckoutMode,
		TerminalID:            cfg.InterswitchTerminalID,
		HostedFieldsSDKURL:    cfg.InterswitchHostedFieldsSDKURL,
		TransferBaseURL:       cfg.InterswitchTransferBaseURL,
		PayoutsBaseURL:        cfg.InterswitchPayoutsBaseURL,
		PayoutsWalletID:       cfg.InterswitchPayoutsWalletID,
		PayoutsWalletPIN:      cfg.InterswitchPayoutsWalletPIN,
		SenderName:            cfg.InterswitchSenderName,
		SenderPhone:           cfg.InterswitchSenderPhone,
		SenderEmail:           cfg.InterswitchSenderEmail,
		InitiatingEntityCode:  cfg.InterswitchInitiatingEntityCode,
	}
	payment = interswitchprovider.New(options)
	quicktellerOptions := options
	quicktellerOptions.ClientID = cfg.InterswitchClientID
	quicktellerOptions.ClientSecret = cfg.InterswitchClientSecret
	quicktellerOptions.TokenURL = cfg.InterswitchTokenURL
	quicktellerOptions.MerchantCode = cfg.InterswitchMerchantCode
	quicktellerOptions.PayItemID = ""
	quickteller = interswitchprovider.New(quicktellerOptions)
	return payment, quickteller
}

// New creates all application dependencies.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (*App, error) {
	logger = slog.New(logging.WithRequestID(logger.Handler()))
	repository, err := store.OpenWithPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		return nil, err
	}
	repository.SetDataKey(cfg.DataEncryptionKey)
	// Risk observations decay so a customer's score follows the suspicions
	// still standing rather than every alert ever raised against them.
	repository.RiskDecayHalfLife = cfg.RiskDecayHalfLife
	// The geography score weight (G14) the risk engine adds for a FATF
	// high-risk country of residence; zero falls back to the kyc default.
	repository.RiskGeographyWeight = cfg.RiskGeographyWeight
	// The AML record-keeping floor (G6): retention may archive financial
	// history but never hard-delete AML-scope records younger than the
	// MLPPA five-year boundary the config validates.
	repository.AMLRecordRetention = cfg.AMLRecordRetention
	// Interswitch is the sole payment gateway: card checkout (Hosted Fields /
	// legacy redirect form), bank-transfer DVA collection, refunds, and wallets
	// use the payment-collection credentials; NIP payouts and VTU/bills use the
	// separate Quickteller-services credentials.
	interswitchClient, quicktellerClient := newInterswitchClients(cfg)
	// Union Bank VAS is an optional bank-transfer DVA provider. It shares the
	// bank_transfer rail with Interswitch; BANK_TRANSFER_MODE chooses which
	// gateway serves that rail while card checkout stays on Interswitch.
	var unionBankClient *unionbankprovider.Client
	if cfg.UnionBankEnabled || cfg.BankTransferMode == "unionbank" {
		unionBankClient = unionbankprovider.New(unionbankprovider.Options{
			BaseURL:      cfg.UnionBankBaseURL,
			PathPrefix:   cfg.UnionBankPathPrefix,
			PublicKey:    cfg.UnionBankPublicKey,
			PrivateKey:   cfg.UnionBankPrivateKey,
			Timeout:      cfg.UnionBankTimeout,
			ExpiryHours:  cfg.UnionBankDVAExpiryHours,
			Instructions: repository,
		})
	}
	// Build the payment gateway registry. Interswitch is always registered so
	// card checkout resolves even in the backlog demo where no secret is set.
	// The bank-transfer rail defaults to Interswitch and switches to Union
	// Bank only when BANK_TRANSFER_MODE=unionbank.
	gateways := map[string]ports.PaymentGateway{
		service.ProviderInterswitch:  interswitchClient,
		service.ProviderBankTransfer: interswitchClient,
	}
	if strings.EqualFold(strings.TrimSpace(cfg.BankTransferMode), "unionbank") && unionBankClient != nil {
		gateways[service.ProviderBankTransfer] = unionBankClient
	}
	router := service.NewProviderRouter(gateways, logger)
	whatsappClient := whatsapp.New(cfg.WhatsAppAppSecret, cfg.WhatsAppAccessToken, cfg.WhatsAppPhoneNumberID, cfg.WhatsAppGraphVersion, cfg.WhatsAppTemplateLocale)
	var telegramClient *telegram.Client
	var instagramClient *instagram.Client
	var facebookMessengerClient *facebookmessenger.Client
	var tiktokClient *tiktok.Client
	var xClient *xprovider.Client
	messengers := map[string]ports.Messenger{service.ChannelWhatsApp: whatsappClient}
	if cfg.TelegramEnabled {
		telegramClient = telegram.New(cfg.TelegramBotToken, cfg.TelegramAPIBase, cfg.TelegramWebhookSecret)
		messengers[service.ChannelTelegram] = telegramClient
	}
	if cfg.InstagramEnabled {
		sendObjectID := cfg.InstagramPageID
		if sendObjectID == "" {
			sendObjectID = cfg.InstagramIGID
		}
		instagramClient = instagram.New(cfg.InstagramAppSecret, cfg.InstagramAccessToken, sendObjectID, cfg.InstagramGraphVersion)
		messengers[service.ChannelInstagram] = instagramClient
	}
	if cfg.FacebookMessengerEnabled {
		facebookMessengerClient = facebookmessenger.New(cfg.FacebookMessengerAppSecret, cfg.FacebookMessengerAccessToken, cfg.FacebookMessengerPageID, cfg.FacebookMessengerGraphVersion)
		messengers[service.ChannelFacebookMessenger] = facebookMessengerClient
	}
	if cfg.TikTokEnabled {
		tiktokClient = tiktok.New(cfg.TikTokAppSecret, cfg.TikTokAccessToken, cfg.TikTokAPIBase)
		messengers[service.ChannelTikTok] = tiktokClient
	}
	if cfg.XEnabled {
		xClient = xprovider.New(cfg.XAPIBase, cfg.XBearerToken, cfg.XRefreshToken, cfg.XClientID, cfg.XClientSecret, cfg.XOAuth2TokenURL, cfg.XWebhookSecret, cfg.XBotUserID)
		messengers[service.ChannelX] = xClient
	}
	paymentService := service.NewPaymentService(cfg, repository, gateways, router, logger)
	if cfg.InterswitchWalletsEnabled {
		paymentService.SetCustomerWalletProvider(interswitchClient)
	}
	var dataProvider ports.DataProvider
	switch strings.ToLower(cfg.DataProvider) {
	case "", "vtpass":
		dataProvider = vtpass.NewWithTimeout(cfg.VTPassBaseURL, cfg.VTPassAPIKey, cfg.VTPassPublicKey, cfg.VTPassSecretKey, cfg.VTPassTimeout)
	case "interswitch":
		dataProvider = quicktellerClient
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported DATA_PROVIDER %q", cfg.DataProvider)
	}
	dataService := service.NewDataService(repository, paymentService, dataProvider)
	dataProviderName := strings.ToLower(strings.TrimSpace(cfg.DataProvider))
	if dataProviderName == "" {
		dataProviderName = "vtpass"
	}
	dataService.SetProviderName(dataProviderName)
	if dataProviderName == "interswitch" {
		dataService.SetInterswitchReferencePrefix(cfg.InterswitchVTUReferencePrefix)
	}
	billService := service.NewBillService(repository, paymentService, quicktellerClient)
	billService.SetProviderName("interswitch")
	billService.SetInterswitchReferencePrefix(cfg.InterswitchVTUReferencePrefix)
	billService.SetItemAmountUnit(cfg.InterswitchVTUItemAmountUnit)
	var identityVerifier ports.IdentityVerifier
	identityProviderName := "ninbvnportal"
	switch strings.ToLower(cfg.IdentityProvider) {
	case "", "ninbvnportal":
		if cfg.NINBVNPortalKey == "" {
			repository.Close()
			return nil, errors.New("NINBVNPORTAL_API_KEY is required when IDENTITY_PROVIDER=ninbvnportal")
		}
		p := identityprovider.NewNINBVNPortal(cfg.NINBVNPortalURL, cfg.NINBVNPortalKey, cfg.NINBVNPortalTimeout)
		identityVerifier = p
		identityProviderName = p.ProviderName()
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when IDENTITY_PROVIDER=interswitch")
		}
		p := interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.IdentityTimeout)
		identityVerifier = p
		identityProviderName = "interswitch"
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported IDENTITY_PROVIDER %q", cfg.IdentityProvider)
	}
	var sanctionsScreener ports.SanctionsScreener
	screeningProviderName := "http"
	switch strings.ToLower(cfg.ScreeningProvider) {
	case "", "http":
		if cfg.ScreeningAPIBase == "" {
			repository.Close()
			return nil, errors.New("SCREENING_API_BASE is required when SCREENING_PROVIDER=http")
		}
		p := screeningprovider.NewHTTP(cfg.ScreeningAPIBase, cfg.ScreeningAPIKey, cfg.ScreeningTimeout)
		sanctionsScreener = p
		screeningProviderName = p.ProviderName()
	case "dojah":
		p := screeningprovider.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.ScreeningTimeout, cfg.DojahMatchThreshold, cfg.DojahListVersion)
		sanctionsScreener = p
		screeningProviderName = p.ProviderName()
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when SCREENING_PROVIDER=interswitch")
		}
		p := interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.ScreeningTimeout)
		sanctionsScreener = p
		screeningProviderName = "interswitch"
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported SCREENING_PROVIDER %q", cfg.ScreeningProvider)
	}
	// Corporate-registry, tax-authority and location verifiers for the KYB
	// document review panel. All three default to a deterministic simulator,
	// so a missing vendor degrades to "a proposal a human must confirm"
	// rather than blocking the flow.
	var corporateRegistry ports.CorporateRegistryVerifier
	switch strings.ToLower(cfg.CorporateRegistryProvider) {
	case "", "simulated":
		corporateRegistry = cacprovider.NewSimulated()
	case "dojah":
		corporateRegistry = cacprovider.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.CorporateRegistryTimeout, cfg.DojahCACCompanyType)
	case "http":
		if cfg.CorporateRegistryAPIBase == "" {
			repository.Close()
			return nil, errors.New("CAC_API_BASE is required when CAC_PROVIDER=http")
		}
		corporateRegistry = cacprovider.NewHTTP(cfg.CorporateRegistryAPIBase, cfg.CorporateRegistryAPIKey, cfg.CorporateRegistryTimeout)
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when CAC_PROVIDER=interswitch")
		}
		corporateRegistry = interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.CorporateRegistryTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported CAC_PROVIDER %q (only \"simulated\", \"http\", \"dojah\" or \"interswitch\" exist)", cfg.CorporateRegistryProvider)
	}
	var taxIDVerifier ports.TaxIDVerifier
	switch strings.ToLower(cfg.TaxIDProvider) {
	case "", "simulated":
		taxIDVerifier = firsprovider.NewSimulated()
	case "dojah":
		taxIDVerifier = firsprovider.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.TaxIDTimeout)
	case "http":
		if cfg.TaxIDAPIBase == "" {
			repository.Close()
			return nil, errors.New("FIRS_API_BASE is required when FIRS_PROVIDER=http")
		}
		taxIDVerifier = firsprovider.NewHTTP(cfg.TaxIDAPIBase, cfg.TaxIDAPIKey, cfg.TaxIDTimeout)
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when FIRS_PROVIDER=interswitch")
		}
		taxIDVerifier = interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.TaxIDTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported FIRS_PROVIDER %q (only \"simulated\", \"http\", \"dojah\" or \"interswitch\" exist)", cfg.TaxIDProvider)
	}
	var locationVerifier ports.LocationVerifier
	switch strings.ToLower(cfg.LocationProvider) {
	case "", "simulated":
		locationVerifier = geoprovider.NewSimulated()
	case "http":
		if cfg.LocationAPIBase == "" {
			repository.Close()
			return nil, errors.New("LOCATION_API_BASE is required when LOCATION_PROVIDER=http")
		}
		locationVerifier = geoprovider.NewHTTP(cfg.LocationAPIBase, cfg.LocationAPIKey, cfg.LocationMaxDistanceM, cfg.LocationTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported LOCATION_PROVIDER %q", cfg.LocationProvider)
	}
	var docAuthenticityVerifier ports.DocumentAuthenticityVerifier
	switch strings.ToLower(cfg.DocAuthenticityProvider) {
	case "", "simulated":
		docAuthenticityVerifier = docauthprovider.NewSimulated()
	case "http":
		if cfg.DocAuthenticityAPIBase == "" {
			repository.Close()
			return nil, errors.New("DOC_AUTH_API_BASE is required when DOC_AUTH_PROVIDER=http")
		}
		docAuthenticityVerifier = docauthprovider.NewHTTP(cfg.DocAuthenticityAPIBase, cfg.DocAuthenticityAPIKey, cfg.DocAuthenticityTimeout)
	case "dojah":
		docAuthenticityVerifier = docauthprovider.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.DocAuthenticityTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported DOC_AUTH_PROVIDER %q", cfg.DocAuthenticityProvider)
	}
	// G10 biometric liveness for the Tier-3 EDD step. "simulated" is the
	// deterministic stand-in; "dojah" hits the live endpoint. Liveness is
	// provider-fail-open for the gate's own outage semantics: a provider
	// error surfaces to the caller rather than silently granting EDD.
	var livenessVerifier ports.LivenessVerifier
	switch strings.ToLower(cfg.LivenessProvider) {
	case "", "simulated":
		livenessVerifier = livenessprovider.NewSimulated()
	case "dojah":
		livenessVerifier = livenessprovider.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.DocAuthenticityTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported LIVENESS_PROVIDER %q", cfg.LivenessProvider)
	}
	// Outbound SMS sender. "webhook" (the default) has no async sender: replies
	// are returned synchronously from /webhooks/sms, and outbox delivery for
	// the sms channel stays a no-op. "http" sends through a generic REST
	// gateway and reports async delivery status to /webhooks/sms/status.
	var smsSender ports.SMSSender
	switch strings.ToLower(cfg.SMSProvider) {
	case "", "webhook":
	case "http":
		if cfg.SMSAPIBase == "" {
			repository.Close()
			return nil, errors.New("SMS_API_BASE is required when SMS_PROVIDER=http")
		}
		smsSender = smsprovider.NewHTTP(cfg.SMSAPIBase, cfg.SMSAPIKey, cfg.SMSSenderID, 0)
	case "infobip":
		if cfg.SMSAPIKey == "" {
			repository.Close()
			return nil, errors.New("SMS_API_KEY is required when SMS_PROVIDER=infobip")
		}
		smsSender = smsprovider.NewInfobip(cfg.SMSAPIBase, cfg.SMSAPIKey, cfg.SMSSenderID, 0)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported SMS_PROVIDER %q", cfg.SMSProvider)
	}
	var emailSender ports.EmailSender
	if cfg.SMTPHost != "" {
		emailSender = emailprovider.NewSMTP(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUsername, cfg.SMTPPassword, cfg.SMTPFrom)
	}
	// AI providers: used for image-to-text, speech-to-text, and chat.
	var imageReader ports.ImageReader
	var speechToText ports.SpeechToText
	var chatAI ports.ChatAI
	if cfg.AIEnabled {
		switch strings.ToLower(cfg.AIProvider) {
		case "", "openai":
			if cfg.AIAPIKey == "" {
				repository.Close()
				return nil, errors.New("AI_API_KEY is required when AI_PROVIDER=openai")
			}
			openai := aiprovider.NewOpenAI(cfg.AIAPIKey, "", cfg.AIAIModel, "", cfg.AITimeout)
			imageReader = openai
			speechToText = openai
			chatAI = openai
		default:
			repository.Close()
			return nil, fmt.Errorf("unsupported AI_PROVIDER %q", cfg.AIProvider)
		}
	}
	templates, err := template.New("").Funcs(template.FuncMap{
		"money":       domain.FormatNGN,
		"maskPII":     maskPII,
		"statusClass": func(status any) string { return strings.ReplaceAll(fmt.Sprint(status), "_", "-") },
		"percent":     func(value float64) string { return fmt.Sprintf("%.1f%%", value) },
		"sub":         func(a, b int64) int64 { return a - b },
		"add":         func(a, b int64) int64 { return a + b },
		"mul":         func(a, b int64) int64 { return a * b },
		"divf": func(a, b float64, c float64) float64 {
			if b == 0 {
				return 0
			}
			return a / b * c
		},
		"inc": func(i int) int { return i + 1 },
		"collectionFeeKobo": func(p store.PaymentView) int64 {
			var meta struct {
				CollectionFeeKobo int64 `json:"collection_fee_kobo"`
			}
			if len(p.Metadata) > 0 {
				_ = json.Unmarshal(p.Metadata, &meta)
			}
			return meta.CollectionFeeKobo
		},
		"join":      func(items []string, sep string) string { return strings.Join(items, sep) },
		"hasPrefix": func(s, prefix string) bool { return strings.HasPrefix(s, prefix) },
		"date": func(t any) string {
			switch v := t.(type) {
			case time.Time:
				return v.Local().Format("Jan 2, 2006 3:04 PM")
			case *time.Time:
				if v == nil {
					return ""
				}
				return v.Local().Format("Jan 2, 2006 3:04 PM")
			}
			return ""
		},
	}).ParseFS(web.Assets, "templates/*.html")
	if err != nil {
		repository.Close()
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	// A passkey ceremony is bound to this origin, so the relying party comes
	// from BASE_URL and stays off when BASE_URL is not an origin.
	var webAuthn *webauthn.WebAuthn
	if strings.TrimSpace(cfg.BaseURL) != "" {
		if origin, err := url.Parse(cfg.BaseURL); err == nil && origin.Host != "" {
			party, err := webauthn.New(&webauthn.Config{
				RPDisplayName: cfg.AppName,
				RPID:          origin.Hostname(),
				RPOrigins:     []string{strings.TrimSuffix(cfg.BaseURL, "/")},
			})
			if err != nil {
				logger.Warn("passkeys disabled: unusable WebAuthn relying party", "error", err)
			} else {
				webAuthn = party
			}
		} else {
			logger.Warn("passkeys disabled: BASE_URL is not an absolute origin", "base_url", cfg.BaseURL)
		}
	}
	var totpKey []byte
	if cfg.TOTPEnabled {
		totpKey, err = hex.DecodeString(cfg.TOTPEncryptionKey)
		if err != nil {
			repository.Close()
			return nil, fmt.Errorf("decode TOTP_ENCRYPTION_KEY: %w", err)
		}
	}
	var rateLimiter ratelimit.Limiter = ratelimit.NewMemory()
	var rateClose func() error
	if cfg.RedisURL != "" {
		redisLimiter, err := ratelimit.OpenRedis(ctx, cfg.RedisURL, "xego:rl", logger)
		if err != nil {
			logger.Warn("redis unavailable; falling back to in-memory rate limiting", "error", err)
		} else {
			rateLimiter = redisLimiter
			rateClose = redisLimiter.Close
		}
	}
	// Phase 3: the event backbone. "kafka" requires a broker; "memory" (the
	// default) is the Kafka-compatible in-memory bus used by the demo and tests.
	var eventBus ports.EventBus
	switch strings.ToLower(cfg.EventBus) {
	case "kafka":
		kafkaBus, err := kafkabus.New(cfg.KafkaBrokers, cfg.KafkaGroupID, logger)
		if err != nil {
			repository.Close()
			return nil, fmt.Errorf("open kafka event bus: %w", err)
		}
		eventBus = kafkaBus
	case "memory", "":
		eventBus = memorybus.New(cfg.EventBusPartitions, logger)
	}
	convo := service.NewConversationService(cfg, repository, paymentService, dataService, messengers, emailSender, identityVerifier, sanctionsScreener, identityProviderName)
	convo.SetMediaProviders(imageReader, speechToText, chatAI)
	convo.SetLivenessVerifier(livenessVerifier)
	convo.SetScreeningProviderName(screeningProviderName)
	convo.SetAIRateLimiter(rateLimiter, cfg.AIMaxRPM)
	// Settlement payouts and refunds ride the Interswitch NIP single transfer /
	// refund API (the only supported real rails).
	payoutProvider := ports.PayoutProvider(quicktellerClient)
	refundProvider := ports.RefundProvider(interswitchClient)
	// G2: payment-time counterparty screening for money-out rails. The
	// deterministic simulator is the default so the hold/interdiction
	// semantics run without a vendor contract; the live vendor adapter is
	// the screening purchase named in AML_VENDOR_DECISION_RECORD.md (G9).
	var paymentScreener ports.PaymentScreener
	switch strings.ToLower(cfg.PaymentScreeningProvider) {
	case "", "simulated":
		paymentScreener = paymentscreening.NewSimulated()
	case "dojah":
		paymentScreener = paymentscreening.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.ScreeningTimeout, cfg.DojahMatchThreshold, cfg.DojahListVersion)
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when PAYMENT_SCREENING_PROVIDER=interswitch")
		}
		paymentScreener = interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.ScreeningTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported PAYMENT_SCREENING_PROVIDER %q (only \"simulated\", \"dojah\" or \"interswitch\" exist)", cfg.PaymentScreeningProvider)
	}
	// G9: adverse-media screening. The deterministic simulator is the default;
	// the live Dojah lane (ADVERSE_MEDIA_PROVIDER=dojah, shared DOJAH_* keys)
	// and an explicitly configured HTTP endpoint are the vendor purchases named
	// in AML_VENDOR_DECISION_RECORD.md.
	var adverseMediaScreener ports.AdverseMediaScreener
	switch strings.ToLower(cfg.AdverseMediaProvider) {
	case "", "simulated":
		adverseMediaScreener = adversemedia.NewSimulated()
	case "dojah":
		adverseMediaScreener = adversemedia.NewDojah(cfg.DojahBaseURL, cfg.DojahAppID, cfg.DojahSecretKey, cfg.AdverseMediaTimeout, cfg.AdverseMediaMatchThreshold, cfg.DojahListVersion)
	case "http":
		if cfg.AdverseMediaAPIBase == "" || cfg.AdverseMediaAppID == "" || cfg.AdverseMediaSecretKey == "" {
			repository.Close()
			return nil, errors.New("ADVERSE_MEDIA_API_BASE, ADVERSE_MEDIA_APP_ID and ADVERSE_MEDIA_SECRET_KEY are required when ADVERSE_MEDIA_PROVIDER=http")
		}
		adverseMediaScreener = adversemedia.NewHTTP(cfg.AdverseMediaAPIBase, cfg.AdverseMediaAppID, cfg.AdverseMediaSecretKey, cfg.AdverseMediaTimeout, cfg.AdverseMediaMatchThreshold, cfg.DojahListVersion)
	case "interswitch":
		if cfg.InterswitchClientID == "" || cfg.InterswitchClientSecret == "" {
			repository.Close()
			return nil, errors.New("INTERSWITCH_CLIENT_ID and INTERSWITCH_CLIENT_SECRET are required when ADVERSE_MEDIA_PROVIDER=interswitch")
		}
		adverseMediaScreener = interswitchprovider.NewKYCClient(cfg.InterswitchBaseURL, cfg.InterswitchClientID, cfg.InterswitchClientSecret, cfg.AdverseMediaTimeout)
	default:
		repository.Close()
		return nil, fmt.Errorf("unsupported ADVERSE_MEDIA_PROVIDER %q", cfg.AdverseMediaProvider)
	}
	convo.Apply(service.WithAdverseMediaScreener(adverseMediaScreener))
	// Wallet cash-out: Interswitch NIP transfers from a customer's wallet to a
	// bank account entered per transfer. The Interswitch client also performs
	// the name enquiry shown before the customer confirms.
	walletPayoutsService := service.NewWalletPayoutService(cfg, repository, payoutProvider, quicktellerClient, logger,
		service.WithWalletPayoutScreener(paymentScreener))
	convo.SetWalletPayoutService(walletPayoutsService)
	bulkConcurrency := cfg.BulkWorkerConcurrency
	if bulkConcurrency <= 0 {
		bulkConcurrency = 4
	}
	// P1: one restricted-programme-funds service, shared by the chat
	// "Programme funds" listing and the expiry sweep, so the beneficiary sees
	// exactly the purses the sweep will eventually close.
	programPursesService := service.NewProgramPursesService(repository, logger)
	convo.SetProgramPursesService(programPursesService)
	app := &App{
		cfg: cfg, logger: logger, store: repository, interswitch: interswitchClient, quickteller: quicktellerClient, unionbank: unionBankClient,
		telegram: telegramClient, instagram: instagramClient, facebookmessenger: facebookMessengerClient, tiktok: tiktokClient, x: xClient,
		whatsapp: whatsappClient, payments: paymentService,
		data:         dataService,
		bills:        billService,
		conversation: convo,
		templates:    templates, limiter: newLoginLimiter(), totpKey: totpKey,
		rateLimiter: rateLimiter, rateClose: rateClose, sanctionsScreener: sanctionsScreener, screeningProviderName: screeningProviderName,
		livenessVerifier:     livenessVerifier,
		adverseMediaScreener: adverseMediaScreener,
		corporateRegistry:    corporateRegistry, taxIDVerifier: taxIDVerifier, locationVerifier: locationVerifier,
		docAuthenticityVerifier: docAuthenticityVerifier,
		paymentScreener:         paymentScreener,
		smsSender:               smsSender,
		eventBus:                eventBus, publisher: service.NewEventPublisher(repository, eventBus, logger),
		merchantWebhooks: service.NewMerchantWebhookDeliverer(repository, nil, logger),
		settlements:      service.NewSettlementService(repository, payoutProvider, logger, cfg.SettlementFeeBps, service.WithPayoutLimits(cfg.PayoutMinKobo, cfg.PayoutMaxKobo, cfg.PayoutDailyCapKobo, cfg.PayoutDailyCountLimit), service.WithRiskStepUp(cfg.RiskHighSingleLimitKobo), service.WithStepUpReauth(cfg.StepUpEnabled, cfg.StepUpBand), service.WithPaymentScreener(paymentScreener)),
		walletPayouts:    walletPayoutsService,
		refunds:          service.NewRefundService(repository, refundProvider, logger),
		disputes:         service.NewDisputeService(repository),
		onboardReminders: service.NewOnboardingReminderService(cfg, repository, logger),
		bulkPayments: service.NewBulkPaymentsService(repository, messengers, logger, service.BulkPaymentsConfig{
			RadiusM:        cfg.BulkRadiusM,
			MaxAccuracyM:   cfg.BulkMaxAccuracyM,
			ChunkSize:      cfg.BulkChunkSize,
			SendRatePerSec: cfg.BulkSendRatePerSec,
			MaxTargets:     cfg.BulkMaxTargets,
			Stage1Template: cfg.BulkStage1Template,
			BaseURL:        cfg.BaseURL,
			LocationTTL:    cfg.BulkLocationTTL,
		}, payoutProvider, quicktellerClient),
		programPurses:   programPursesService,
		agentRemittance: service.NewAgentRemittanceService(cfg, repository, sanctionsScreener),
		bulkSlots:       make(chan struct{}, bulkConcurrency),
		workerPools:     newWorkerPools(cfg),
		imageReader:     imageReader,
		speechToText:    speechToText,
		chatAI:          chatAI,
		email:           emailSender,
		webAuthn:        webAuthn,
	}
	convo.SetMediaDownloader(app)
	return app, nil
}

// Close releases persistent resources.
func (a *App) Close() {
	if a.rateClose != nil {
		_ = a.rateClose()
	}
	if a.eventBus != nil {
		_ = a.eventBus.Close()
	}
	a.store.Close()
}

// Download fetches the raw bytes of an inbound chat media message through the
// owning channel provider. It satisfies ports.MediaDownloader so the
// conversation service OCR/transcribes real media instead of nil payloads.
func (a *App) Download(ctx context.Context, channel, mediaID, mediaURL string) ([]byte, string, error) {
	switch channel {
	case service.ChannelTelegram:
		if a.telegram == nil {
			return nil, "", errors.New("Telegram is not configured")
		}
		return a.telegram.DownloadFile(ctx, mediaID)
	case service.ChannelInstagram:
		if a.instagram == nil {
			return nil, "", errors.New("Instagram is not configured")
		}
		return a.instagram.DownloadFile(ctx, mediaID, mediaURL)
	case service.ChannelFacebookMessenger:
		if a.facebookmessenger == nil {
			return nil, "", errors.New("Facebook Messenger is not configured")
		}
		return a.facebookmessenger.DownloadFile(ctx, mediaID, mediaURL)
	case service.ChannelTikTok:
		if a.tiktok == nil {
			return nil, "", errors.New("TikTok is not configured")
		}
		url := mediaURL
		if url == "" {
			url = mediaID
		}
		return a.tiktok.DownloadMedia(ctx, url)
	case service.ChannelX:
		if a.x == nil {
			return nil, "", errors.New("X is not configured")
		}
		return a.x.DownloadMedia(ctx, mediaID, mediaURL)
	case service.ChannelSMS, service.ChannelAPI, service.ChannelCheckout:
		return nil, "", fmt.Errorf("channel %s does not support media", channel)
	default:
		if a.whatsapp == nil {
			return nil, "", errors.New("WhatsApp is not configured")
		}
		return a.whatsapp.DownloadMedia(ctx, mediaID)
	}
}

// Migrate applies the embedded PostgreSQL schema and ensures the bootstrap
// admin account exists.
func (a *App) Migrate(ctx context.Context) error {
	if err := a.store.Migrate(ctx); err != nil {
		return err
	}
	// After migration 024 moves payload columns to text, re-encrypt any rows
	// that predate DATA_ENCRYPTION_KEY so nothing stays plaintext at rest.
	if err := a.encryptLegacyAtRest(ctx); err != nil {
		return err
	}
	if a.cfg.AdminPasswordHash != "" {
		return a.store.EnsureAdminUser(ctx, a.cfg.AdminEmail, a.cfg.AdminPasswordHash)
	}
	return nil
}

// encryptLegacyAtRest seals plaintext chat payload rows and logs the count.
func (a *App) encryptLegacyAtRest(ctx context.Context) error {
	encrypted, err := a.store.EncryptLegacyAtRest(ctx)
	if err != nil {
		return fmt.Errorf("encrypt legacy rows: %w", err)
	}
	if encrypted > 0 {
		a.logger.InfoContext(ctx, "encrypted legacy rows at rest", "count", encrypted)
	}
	return nil
}

// Health checks whether the application can reach its database.
func (a *App) Health(ctx context.Context) error {
	return a.store.Ping(ctx)
}

// RunServer starts HTTP handling and bounded background workers.
func (a *App) RunServer(ctx context.Context) error {
	if a.cfg.AdminPasswordHash != "" {
		if err := a.store.EnsureAdminUser(ctx, a.cfg.AdminEmail, a.cfg.AdminPasswordHash); err != nil {
			a.logger.WarnContext(ctx, "bootstrap admin sync skipped (run migrate first)", "error", err)
		}
	}
	// G8 (AML spec §5): make sure the current validation cycle is on the
	// clock at startup, so the attestation checklist never opens empty.
	if _, _, err := a.store.EnsureComplianceAttestation(ctx, time.Now().UTC().Year(),
		"Automated AML/CFT/CPF solution (CBN Baseline Standards)", time.Now()); err != nil {
		a.logger.WarnContext(ctx, "compliance attestation clock sync skipped", "error", err)
	}
	if err := a.encryptLegacyAtRest(ctx); err != nil {
		return fmt.Errorf("startup: %w", err)
	}
	server := a.newHTTPServer(a.routes())
	go a.runWorkers(ctx)
	go func() {
		<-ctx.Done()
		a.logger.InfoContext(context.Background(), "shutdown signal received, draining")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	a.logEmailDeliveryState(ctx)
	a.logger.InfoContext(ctx, "server listening", "addr", a.cfg.HTTPAddr, "base_url", a.cfg.BaseURL)
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		done := make(chan struct{})
		go func() {
			a.workerWg.Wait()
			close(done)
		}()
		select {
		case <-done:
			a.logger.InfoContext(context.Background(), "workers drained")
		case <-time.After(10 * time.Second):
			a.logger.WarnContext(context.Background(), "worker drain timed out after 10s")
		}
		return nil
	}
	return err
}

// logEmailDeliveryState records at startup whether transactional email can be
// delivered and through which relay. A missing host or sender used to stay
// silent until a customer could not receive a verification code; one line here
// makes the same misconfiguration visible in the boot log and in the admin
// console's SMTP probe.
func (a *App) logEmailDeliveryState(ctx context.Context) {
	provider := a.cfg.SMTPProvider
	if provider == "" {
		provider = "smtp"
	}
	transport := "starttls"
	if a.cfg.SMTPPort == smtpImplicitTLSPort {
		transport = "implicit_tls"
	}
	switch {
	case a.email == nil && a.cfg.EmailConfirmationEnabled:
		a.logger.WarnContext(ctx, "email delivery is not configured but EMAIL_CONFIRMATION_ENABLED is on; verification codes cannot be sent",
			"provider", provider,
			"hint", "set SMTP_HOST, or SMTP_PROVIDER=infobip with SMTP_USERNAME and SMTP_PASSWORD")
	case a.email == nil:
		a.logger.InfoContext(ctx, "email delivery disabled", "provider", provider, "reason", "SMTP_HOST is empty")
	case a.cfg.SMTPFrom == "":
		a.logger.WarnContext(ctx, "email relay is configured but no sender address is set; sends will fail",
			"provider", provider,
			"relay", a.smtpRelay(),
			"hint", "set SMTP_FROM or ADMIN_EMAIL")
	default:
		a.logger.InfoContext(ctx, "email delivery configured",
			"provider", provider,
			"relay", a.smtpRelay(),
			"from", a.cfg.SMTPFrom,
			"auth", a.cfg.SMTPUsername != "",
			"tls", transport,
			"email_confirmation", a.cfg.EmailConfirmationEnabled)
	}
}

// newHTTPServer builds the hardened HTTP server (C19). The timeout and size
// bounds are locked by TestServerHardening so the ISO 8.6 posture cannot
// silently regress: header read 5s, full read 15s, write 45s, idle 60s, 1MB
// max headers, and a bounded connection shutdown.
func (a *App) newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              a.cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func (a *App) routes() http.Handler {
	router := chi.NewRouter()
	router.Use(logging.RequestID)
	router.Use(middleware.RealIP)
	router.Use(middleware.Recoverer)
	router.Use(a.accessLog)
	router.Use(a.securityHeaders)
	router.Get("/health/live", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	router.Get("/health/ready", a.handleReady)
	webhookLimit := a.rateLimit("webhook", a.cfg.RateLimitWebhooksPerMinute)
	publicLimit := a.rateLimit("public", a.cfg.RateLimitPublicPerMinute)
	scanLimit := a.rateLimit("scan", a.cfg.RateLimitScanPerMinute)
	router.Get("/webhooks/whatsapp", a.verifyWhatsAppWebhook)
	router.With(webhookLimit).Post("/webhooks/whatsapp", a.receiveWhatsAppWebhook)
	router.With(webhookLimit).Post("/webhooks/telegram", a.receiveTelegramWebhook)
	router.Get("/webhooks/instagram", a.verifyInstagramWebhook)
	router.With(webhookLimit).Post("/webhooks/instagram", a.receiveInstagramWebhook)
	router.Get("/webhooks/facebookmessenger", a.verifyFacebookMessengerWebhook)
	router.With(webhookLimit).Post("/webhooks/facebookmessenger", a.receiveFacebookMessengerWebhook)
	router.With(webhookLimit).Post("/webhooks/tiktok", a.receiveTikTokWebhook)
	router.Get("/webhooks/x", a.verifyXWebhook)
	router.With(webhookLimit).Post("/webhooks/x", a.receiveXWebhook)
	router.With(webhookLimit).Post("/webhooks/sms", a.receiveSMSWebhook)
	router.With(webhookLimit).Post("/webhooks/sms/status", a.receiveSMSStatusWebhook)
	router.With(webhookLimit).Post("/webhooks/interswitch", a.receiveInterswitchWebhook)
	router.With(webhookLimit).Post("/webhooks/unionbank", a.receiveUnionBankWebhook)
	router.With(webhookLimit).Post("/webhooks/vtpass", a.receiveVTPassWebhook)
	router.With(publicLimit).Get("/payments/return", a.paymentReturn)
	router.With(publicLimit).Post("/payments/return", a.paymentReturn)
	router.With(publicLimit).Get("/checkout/{token}", a.hostedCheckout)
	router.With(publicLimit).Post("/checkout/{token}/pay", a.hostedCheckoutPay)
	router.With(publicLimit).Get("/checkout/interswitch/{reference}", a.interswitchCheckout)
	router.With(publicLimit).Get("/transfer/{reference}", a.transferInstructions)
	router.With(publicLimit).Get("/link/{token}", a.checkoutLink)
	router.With(publicLimit).Post("/link/{token}/resolve", a.checkoutLinkResolve)
	router.With(publicLimit).Get("/w/{token}", a.webFlowPage)
	router.With(publicLimit).Post("/w/{token}", a.webFlowSubmit)
	router.With(publicLimit).Post("/w/{token}/media", a.webFlowMediaUpload)
	router.With(publicLimit).Post("/w/{token}/location", a.webFlowLocation)
	router.With(publicLimit).Get("/bulk/loc", a.publicBulkLocationPage)
	router.With(publicLimit).Post("/bulk/loc", a.publicBulkLocationCapture)
	router.With(publicLimit).Get("/r/{token}", a.publicBulkIntakeForm)
	router.With(publicLimit).Post("/r/{token}", a.publicBulkIntakeSubmit)
	router.With(publicLimit).Post("/r/{token}/confirm-vin", a.publicBulkIntakeConfirmVIN)
	router.With(publicLimit).Get("/r/{merchantSlug}/{publicSlug}", a.publicBulkIntakeForm)
	router.With(publicLimit).Post("/r/{merchantSlug}/{publicSlug}", a.publicBulkIntakeSubmit)
	router.With(publicLimit).Post("/r/{merchantSlug}/{publicSlug}/confirm-vin", a.publicBulkIntakeConfirmVIN)
	router.With(publicLimit).Get("/r/{merchantSlug}/{intakeSlug}/{id}", a.publicBulkIntakeForm)
	router.With(publicLimit).Post("/r/{merchantSlug}/{intakeSlug}/{id}", a.publicBulkIntakeSubmit)
	router.With(publicLimit).Post("/r/{merchantSlug}/{intakeSlug}/{id}/confirm-vin", a.publicBulkIntakeConfirmVIN)
	router.With(publicLimit).Get("/receipts/{token}", a.receipt)
	router.With(publicLimit).Get("/receipts/{token}/scan-qr.png", a.receiptScanQR)
	router.With(publicLimit).Get("/invoices/{reference}", a.invoice)
	router.With(publicLimit).Post("/invoices/{reference}/pay", a.invoicePay)
	router.With(publicLimit).Get("/thrift/{name}", a.thriftGroup)
	router.With(publicLimit).Get("/marketplace", a.marketplaceHome)
	router.With(publicLimit).Get("/marketplace/merchants/{id}", a.marketplaceMerchant)
	router.With(publicLimit).Get("/marketplace/products/{id}", a.marketplaceProduct)
	router.With(publicLimit).Get("/scan/{token}", a.scanLanding)
	router.With(scanLimit).Post("/api/readers/scan", a.readerScan)
	router.Handle("/static/*", staticAssets(web.Assets))

	router.Route("/api/v1", func(api chi.Router) {
		api.Use(a.requireAPIKey)
		api.Post("/payments", a.apiCreatePayment)
		api.Get("/payments/{reference}", a.apiPaymentStatus)
		api.Post("/payments/{reference}/verify", a.apiVerifyPayment)
		api.Post("/invoices", a.apiCreateInvoice)
		api.Get("/invoices/{reference}", a.apiInvoiceStatus)
		api.Post("/checkouts", a.apiCreateCheckout)
		api.Get("/checkouts/{reference}", a.apiCheckoutStatus)
		api.Get("/balance", a.apiBalance)
		api.Post("/settlements", a.apiCreateSettlement)
		api.Get("/settlements/{batch_no}", a.apiSettlementStatus)
		api.Post("/settlements/{batch_no}/payout", a.apiRequestPayout)
		api.Post("/settlements/{batch_no}/payout/reverse", a.apiReversePayout)
		api.Get("/payouts/{reference}", a.apiPayoutStatus)
		api.Post("/settlement-accounts", a.apiCreateSettlementAccount)
		api.Get("/settlement-accounts", a.apiListSettlementAccounts)
		api.Post("/payments/{reference}/refund", a.apiRefundPayment)
		api.Get("/refunds/{id}", a.apiRefundStatus)
		api.Get("/disputes", a.apiListDisputes)
		api.Get("/disputes/{id}", a.apiDisputeDetail)
	})

	router.Get("/admin/login", a.loginPage)
	router.With(a.limitLogin).Post("/admin/login", a.login)
	router.Get("/admin/login/2fa", a.secondFactorPage)
	router.With(a.limitLogin).Post("/admin/login/2fa", a.secondFactorVerify)
	router.With(a.limitLogin).Post("/admin/login/2fa/passkey", a.secondFactorPasskey)
	router.Group(func(admin chi.Router) {
		admin.Use(a.requireAdmin)
		admin.Use(a.rateLimit("admin", 120))
		admin.Get("/admin", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/admin/metrics", http.StatusSeeOther)
		})
		admin.Get("/admin/metrics", a.adminMetrics)
		admin.Get("/admin/messaging", a.adminMessaging)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/email/test", a.adminSendTestEmail)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/onboarding-cost", a.adminScreeningCost)
		admin.Get("/admin/media-report", a.adminMediaReport)
		admin.Get("/admin/onboarding-reminders", a.adminOnboardingReminders)
		admin.Get("/admin/users", a.adminUsers)
		admin.Get("/admin/merchants", a.adminMerchants)
		admin.Get("/admin/bulk-metrics", a.adminBulkMetrics)
		admin.Get("/admin/bulk-tracking", a.adminBulkMetrics)
		// Marketplace
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/marketplace/products", a.adminMarketplaceProducts)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/marketplace/products/{id}", a.adminMarketplaceProductReview)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/marketplace/products/{id}/review", a.adminMarketplaceProductReviewPost)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/marketplace/merchants", a.adminMarketplaceMerchants)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/marketplace/merchants/{id}/placement", a.adminMarketplaceMerchantPlacement)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleSupport)).Get("/admin/merchants/new", a.adminMerchantCreateForm)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleSupport)).Post("/admin/merchants/create", a.adminCreateMerchantDirect)
		admin.Get("/admin/payments", a.adminPayments)
		admin.Get("/admin/data-orders", a.adminDataOrders)
		admin.Get("/admin/thrift", a.adminThrift)
		admin.Get("/admin/accepted-numbers", a.adminAcceptedNumbers)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/merchant-registrations/{id}/approve", a.adminApproveMerchantRegistration)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleSupport)).Post("/admin/merchants/{id}/password", a.adminSetMerchantPassword)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleSupport)).Post("/admin/merchants/{id}/owner-email", a.adminSetMerchantOwnerEmail)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleSupport)).Post("/admin/merchants/{id}/password-link", a.adminSendMerchantPasswordLink)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/mfa-reset", a.adminResetMerchantFactors)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/payment-terms", a.adminSetMerchantPaymentTerms)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/bulk-payments", a.adminSetMerchantBulkPayments)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/bulk-settings", a.adminSetMerchantBulkSettings)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/active", a.adminSetMerchantActive)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/delete", a.adminDeleteMerchant)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/members/invite", a.adminInviteMerchantMember)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/members/{memberID}/role", a.adminSetMerchantMemberRole)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/merchants/{id}/members/{memberID}/revoke", a.adminRevokeMerchantMember)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/thrift/payouts/{id}/complete", a.adminCompleteThriftPayout)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/accepted-numbers", a.adminUpdateAcceptedNumbers)
		admin.With(a.requireRole(store.RoleAdmin)).Get("/admin/scanning", a.adminScanning)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/scanning/services", a.adminCreateScanningService)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/scanning/readers", a.adminCreateServiceReader)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/scanning/services/{id}/whitelist", a.adminSetPhoneWhitelist)
		admin.With(a.requireRole(store.RoleAdmin)).Get("/admin/webhooks", a.adminWebhooks)
		admin.With(a.requireRole(store.RoleAdmin)).Get("/admin/dead-letter", a.adminDeadLetter)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/dead-letter/{id}/replay", a.adminDeadLetterReplay)
		admin.Get("/admin/security", a.securityPage(store.MFAScopeAdmin))
		admin.Post("/admin/security/totp", a.securityStartTOTP(store.MFAScopeAdmin))
		admin.Post("/admin/security/totp/verify", a.securityVerifyFactor(store.MFAScopeAdmin))
		admin.Post("/admin/security/email", a.securityStartEmail(store.MFAScopeAdmin))
		admin.Post("/admin/security/email/verify", a.securityVerifyFactor(store.MFAScopeAdmin))
		admin.Post("/admin/security/passkeys/begin", a.securityPasskeyBegin(store.MFAScopeAdmin))
		admin.Post("/admin/security/passkeys/finish", a.securityPasskeyFinish(store.MFAScopeAdmin))
		admin.Post("/admin/security/factors/{id}/revoke", a.securityRevokeFactor(store.MFAScopeAdmin))
		admin.Post("/admin/security/factors/{id}/rename", a.securityRenameFactor(store.MFAScopeAdmin))
		admin.Post("/admin/security/factors/revoke-all", a.securityRevokeAll(store.MFAScopeAdmin))
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/audit", a.adminAuditLog)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/audit/chain-alerts/{id}/dispose", a.adminAuditChainDispose)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/reports", a.adminReports)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/reports/{kind}/download", a.adminReportDownload)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/data-subjects", a.adminDataSubjects)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/data-subjects/export", a.adminDataSubjectExport)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/data-subjects/requests", a.adminDataSubjectRequest)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/data-subjects/requests/{id}/resolve", a.adminDataSubjectResolve)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/archive", a.adminArchive)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/legal-holds", a.adminLegalHolds)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/legal-holds", a.adminAddLegalHold)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/legal-holds/remove", a.adminRemoveLegalHold)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/ledger", a.adminLedger)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/ledger/reverse", a.adminLedgerReverse)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/reconciliation", a.adminReconciliation)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/reconciliation/run", a.adminReconciliationRun)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/chat-guard", a.adminChatGuard)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/kyc", a.adminKYC)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/fraud", a.adminFraud)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/kyc/{userID}", a.adminKYCProfile)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyc/cases/{id}/review", a.adminKYCReview)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/network", a.adminNetwork)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/programs", a.adminPrograms)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs", a.adminProgramCreate)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/sponsor", a.adminProgramSetSponsor)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/{id}/status", a.adminProgramSetStatus)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/{id}/merchants", a.adminProgramAddMerchant)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/{id}/enroll", a.adminProgramEnroll)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/{id}/merchants/{merchantID}/block", a.adminProgramBlockMerchant)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/programs/{id}/merchants/{merchantID}/remove", a.adminProgramRemoveMerchant)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/internal-watchlist", a.adminInternalWatchlist)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/internal-watchlist", a.adminInternalWatchlistAdd)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/internal-watchlist/{id}/remove", a.adminInternalWatchlistRemove)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/payment-screenings", a.adminPaymentScreenings)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/payment-screenings/{id}/dispose", a.adminPaymentScreeningDispose)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/adverse-media", a.adminAdverseMedia)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/compliance", a.adminCompliance)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/compliance/{id}/record", a.adminComplianceRecord)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/cards", a.adminCardRequests)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/cards/{id}/review", a.adminCardRequestReview)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/cards/{id}/ready", a.adminCardRequestReady)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/cards/{id}/resend", a.adminCardRequestResend)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/cards/gates/{gate}", a.adminCardGateAttest)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/network/cases/{id}/resolve", a.adminResolveNetworkCase)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/kyb", a.adminKYB)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/advance", a.adminKYBAdvance)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/advance-request/approve", a.adminKYBAdvanceRequestApprove)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/advance-request/clear", a.adminKYBAdvanceRequestClear)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/review", a.adminKYBReview)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/documents/review", a.adminKYBDocumentReview)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/documents/registry", a.adminKYBCheckRegistry)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/documents/location", a.adminKYBCheckLocation)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/kyb/{id}/documents/authenticity", a.adminKYBCheckAuthenticity)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/tier-limits/{id}", a.adminTierLimitUpdate)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Post("/admin/monitoring/alerts/{id}/resolve", a.adminResolveTransactionAlert)
		admin.With(a.requireRole(store.RoleAdmin)).Get("/admin/admins", a.adminAdmins)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/admins", a.adminCreateAdmin)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/admins/{id}/role", a.adminUpdateAdminRole)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/admins/{id}/enabled", a.adminToggleAdminEnabled)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/admins/{id}/password", a.adminResetAdminPassword)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/settlements", a.adminSettlements)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/settlements/accounts/{id}/approve", a.adminApproveSettlementAccount)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/settlements/accounts/{id}/disable", a.adminDisableSettlementAccount)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/settlements/payouts/{id}/retry", a.adminRetryPayout)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/settlements/payouts/{id}/reverse", a.adminReversePayout)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/refunds", a.adminRefunds)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/refunds/{id}/fail", a.adminRefundFail)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/refunds/{id}/approve", a.adminRefundApprove)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/refunds/{id}/reject", a.adminRefundReject)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/disputes", a.adminDisputes)
		admin.With(a.requireRole(store.RoleAdmin)).Post("/admin/disputes/{id}/resolve", a.adminResolveDispute)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/siem", a.adminSIEM)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/siem/export", a.adminSIEMExport)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/analytics", a.adminAnalytics)
		admin.With(a.requireRole(store.RoleAdmin, store.RoleCompliance)).Get("/admin/analytics/export", a.adminAnalyticsExport)
		admin.Post("/admin/logout", a.logout)
	})
	router.Get("/merchant/login", a.merchantLogin)
	router.With(a.limitLogin).Post("/merchant/login", a.merchantLoginPost)
	router.Get("/merchant/login/workspace", a.merchantWorkspacePage)
	router.With(a.limitLogin).Post("/merchant/login/workspace", a.merchantWorkspacePost)
	router.Get("/merchant/login/2fa", a.secondFactorPage)
	router.With(a.limitLogin).Post("/merchant/login/2fa", a.secondFactorVerify)
	router.With(a.limitLogin).Post("/merchant/login/2fa/passkey", a.secondFactorPasskey)
	router.Get("/merchant/set-password", a.merchantSetPasswordPage)
	router.Post("/merchant/set-password", a.merchantSetPasswordPost)
	router.Get("/merchant/invite", a.merchantInvitePage)
	router.Post("/merchant/invite", a.merchantInviteAccept)
	router.Group(func(m chi.Router) {
		m.Use(a.requireMerchant)
		m.Get("/merchant", func(w http.ResponseWriter, r *http.Request) {
			if merchantBulkEnabledFromContext(r.Context()) {
				role := merchantRoleFromContext(r.Context())
				if role == store.MerchantRoleRecords {
					http.Redirect(w, r, "/merchant/records", http.StatusSeeOther)
					return
				}
				http.Redirect(w, r, "/merchant/payables", http.StatusSeeOther)
				return
			}
			role := merchantRoleFromContext(r.Context())
			if role == store.MerchantRoleRecords {
				http.Redirect(w, r, "/merchant/records", http.StatusSeeOther)
				return
			}
			if role == store.MerchantRolePayments {
				http.Redirect(w, r, "/merchant/payables", http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, "/merchant/scanner", http.StatusSeeOther)
		})
		m.Get("/merchant/scanner", a.merchantScanner)
		m.Get("/merchant/scan", a.merchantScanPage)
		m.Post("/merchant/scan", a.merchantScanPost)
		m.Get("/merchant/invoices", a.merchantInvoices)
		m.Get("/merchant/payments", a.merchantPayments)
		m.Get("/merchant/payouts", a.merchantPayouts)
		m.Post("/merchant/payouts/{batchNo}/request", a.merchantRequestPayout)
		m.Post("/merchant/payouts/step-up", a.merchantStepUpVerify)
		m.Get("/merchant/settings", a.merchantSettings)
		m.Post("/merchant/settings", a.merchantUpdateSettings)
		m.Post("/merchant/api-keys", a.merchantCreateAPIKey)
		m.Post("/merchant/api-keys/{id}/revoke", a.merchantRevokeAPIKey)
		m.Post("/merchant/webhook", a.merchantUpdateWebhook)
		m.Get("/merchant/profile", a.merchantProfile)
		m.Post("/merchant/profile", a.merchantUpdateProfile)

		// Marketplace (owner)
		m.Get("/merchant/storefront", a.merchantStorefrontPage)
		m.Post("/merchant/storefront", a.merchantStorefrontSave)
		m.Get("/merchant/products", a.merchantProductsPage)
		m.Get("/merchant/products/new", a.merchantProductNewPage)
		m.Post("/merchant/products", a.merchantProductCreate)
		m.Get("/merchant/products/{id}", a.merchantProductEditPage)
		m.Post("/merchant/products/{id}", a.merchantProductUpdate)
		m.Post("/merchant/products/{id}/submit", a.merchantProductSubmit)
		m.Get("/merchant/services", a.merchantServicesList)
		m.Get("/merchant/services/new", a.merchantServiceNewForm)
		m.Post("/merchant/services/new", a.merchantServiceCreate)
		m.Get("/merchant/services/{id}/edit", a.merchantServiceEditForm)
		m.Post("/merchant/services/{id}/edit", a.merchantServiceUpdate)
		m.Post("/merchant/services/{id}/toggle", a.merchantServiceToggle)
		m.Get("/merchant/services/{id}/payments", a.merchantServicePayments)
		m.Get("/merchant/events", a.merchantEventsList)
		m.Get("/merchant/events/new", a.merchantEventNewForm)
		m.Post("/merchant/events/new", a.merchantEventCreate)
		m.Get("/merchant/events/{id}/edit", a.merchantEventEditForm)
		m.Post("/merchant/events/{id}/edit", a.merchantEventUpdate)
		m.Post("/merchant/events/{id}/toggle", a.merchantEventToggle)
		m.Get("/merchant/events/{id}/tickets", a.merchantEventTickets)
		m.Group(func(bg chi.Router) {
			bg.Use(a.requireBulkPayments)
			// Payment locations stay with the owner (and the platform admin).
			bg.With(a.requireMerchantOwner()).Get("/merchant/bulk/centers", a.merchantBulkCenters)
			bg.With(a.requireMerchantOwner()).Post("/merchant/bulk/centers", a.merchantBulkCenterCreate)
			bg.With(a.requireMerchantOwner()).Get("/merchant/bulk/centers/{id}", a.merchantBulkCenterDetail)
			bg.With(a.requireMerchantOwner()).Post("/merchant/bulk/centers/{id}/delete", a.merchantBulkCenterDelete)
			bg.With(a.requireMerchantOwner()).Post("/merchant/bulk/centers/{id}/recipients", a.merchantBulkRecipientAdd)
			bg.With(a.requireMerchantOwner()).Post("/merchant/bulk/centers/{id}/recipients/upload", a.merchantBulkRecipientUpload)
			bg.With(a.requireMerchantOwner()).Post("/merchant/bulk/centers/{id}/recipients/{recipientID}/delete", a.merchantBulkRecipientDelete)
			bg.With(a.requireMerchantRole(store.MerchantRoleOwner, store.MerchantRolePayments)).Get("/merchant/bulk/batches", a.merchantBulkBatches)
			bg.With(a.requireMerchantRole(store.MerchantRoleOwner, store.MerchantRolePayments)).Post("/merchant/bulk/batches", a.merchantBulkBatchCreate)
			bg.With(a.requireMerchantRole(store.MerchantRoleOwner, store.MerchantRolePayments)).Get("/merchant/bulk/batches/{id}", a.merchantBulkBatchDetail)

			// Records role: the single recipient list and its identity documents.
			records := a.requireMerchantRole(store.MerchantRoleRecords)
			bg.With(records).Get("/merchant/records", a.merchantRecords)
			bg.With(records).Get("/merchant/records/groups", a.merchantRecipientGroups)
			bg.With(records).Post("/merchant/records/groups/{id}/delete", a.merchantRecipientGroupDelete)
			bg.With(records).Post("/merchant/records/groups/invites", a.merchantGroupLeaderInviteCreate)
			bg.With(records).Post("/merchant/records/groups/invites/{id}/revoke", a.merchantGroupLeaderInviteRevoke)
			bg.With(records).Post("/merchant/records/import", a.merchantRecordImport)
			bg.With(records).Post("/merchant/records/save", a.merchantRecordSave)
			bg.With(records).Get("/merchant/records/intake-links", a.merchantIntakeLinks)
			bg.With(records).Get("/merchant/records/intake-links/export", a.merchantIntakeLinksExport)
			bg.With(records).Post("/merchant/records/intake-links", a.merchantIntakeLinkCreate)
			bg.With(records).Post("/merchant/records/intake-links/{id}/revoke", a.merchantIntakeLinkRevoke)
			bg.With(records).Get("/merchant/records/intake-submissions", a.merchantIntakeSubmissions)
			bg.With(records).Get("/merchant/records/intake-submissions/export", a.merchantIntakeSubmissionsExport)
			bg.With(records).Get("/merchant/records/intake-submissions/{id}", a.merchantIntakeSubmissionDetail)
			bg.With(records).Post("/merchant/records/intake-submissions/{id}/promote", a.merchantIntakeSubmissionPromote)
			bg.With(records).Post("/merchant/records/intake-submissions/{id}/reject", a.merchantIntakeSubmissionReject)
			bg.With(records).Post("/merchant/records/intake-submissions/{id}/archive", a.merchantIntakeSubmissionArchive)
			bg.With(records).Get("/merchant/records/{id}", a.merchantRecordDetail)
			bg.With(records).Post("/merchant/records/{id}", a.merchantRecordSave)
			bg.With(records).Post("/merchant/records/{id}/verify", a.merchantRecordVerify)
			bg.With(records).Post("/merchant/records/{id}/delete", a.merchantRecordDelete)

			// Payments role: payable list, per-recipient history and batch release.
			payments := a.requireMerchantRole(store.MerchantRolePayments)
			bg.With(payments).Get("/merchant/payables", a.merchantPayables)
			bg.With(payments).Post("/merchant/payables/batches", a.merchantPayableBatchCreate)
			bg.With(payments).Get("/merchant/payables/batches/{id}", a.merchantPayableBatchReview)
			bg.With(payments).Post("/merchant/payables/batches/{id}/submit", a.merchantPayableBatchSubmit)
			bg.With(payments).Post("/merchant/payables/batches/{id}/approve", a.merchantPayableBatchApprove)
			bg.With(payments).Post("/merchant/payables/batches/{id}/reject", a.merchantPayableBatchReject)
			bg.With(payments).Get("/merchant/payables/{id}", a.merchantPayableDetail)
		})
		m.With(a.requireMerchantOwner()).Get("/merchant/team", a.merchantTeam)
		m.With(a.requireMerchantOwner()).Post("/merchant/team/invite", a.merchantTeamInvite)
		m.With(a.requireMerchantOwner()).Post("/merchant/team/{id}/role", a.merchantTeamSetRole)
		m.With(a.requireMerchantOwner()).Post("/merchant/team/{id}/revoke", a.merchantTeamRevoke)
		m.Post("/merchant/scanner/services/{id}/whitelist", a.merchantUpdateServiceWhitelist)
		m.Get("/merchant/audit", a.merchantAudit)
		m.Get("/merchant/security", a.securityPage(store.MFAScopeMerchant))
		m.Post("/merchant/security/totp", a.securityStartTOTP(store.MFAScopeMerchant))
		m.Post("/merchant/security/totp/verify", a.securityVerifyFactor(store.MFAScopeMerchant))
		m.Post("/merchant/security/email", a.securityStartEmail(store.MFAScopeMerchant))
		m.Post("/merchant/security/email/verify", a.securityVerifyFactor(store.MFAScopeMerchant))
		m.Post("/merchant/security/passkeys/begin", a.securityPasskeyBegin(store.MFAScopeMerchant))
		m.Post("/merchant/security/passkeys/finish", a.securityPasskeyFinish(store.MFAScopeMerchant))
		m.Post("/merchant/security/factors/{id}/revoke", a.securityRevokeFactor(store.MFAScopeMerchant))
		m.Post("/merchant/security/factors/{id}/rename", a.securityRenameFactor(store.MFAScopeMerchant))
		m.Post("/merchant/security/factors/revoke-all", a.securityRevokeAll(store.MFAScopeMerchant))
		m.Get("/merchant/programs", a.merchantPrograms)
		m.Group(func(sg chi.Router) {
			sg.Use(a.requireSponsor)
			sg.Post("/merchant/programs", a.merchantProgramCreate)
			sg.Post("/merchant/programs/{id}/status", a.merchantProgramSetStatus)
			sg.Post("/merchant/programs/{id}/merchants", a.merchantProgramAddMerchant)
			sg.Post("/merchant/programs/{id}/merchants/{merchantID}/block", a.merchantProgramBlockMerchant)
			sg.Post("/merchant/programs/{id}/merchants/{merchantID}/remove", a.merchantProgramRemoveMerchant)
			sg.Post("/merchant/programs/{id}/enroll", a.merchantProgramEnroll)
			sg.Post("/merchant/programs/{id}/enrollments/{userID}/remove", a.merchantProgramRemoveEnrollment)
		})
		m.Post("/merchant/logout", a.merchantLogout)
	})

	// Agent console (POS_AGENT_NETWORK_PLAN.md §9): sign-in, cash-pickup
	// redemption, printable receipt, and the shared security page for enrolling
	// the authenticator app the per-payout step-up checks.
	router.Get("/agent/login", a.agentLoginPage)
	router.With(a.limitLogin).Post("/agent/login", a.agentLoginPost)
	router.Get("/agent/login/2fa", a.secondFactorPage)
	router.With(a.limitLogin).Post("/agent/login/2fa", a.secondFactorVerify)
	router.With(a.limitLogin).Post("/agent/login/2fa/passkey", a.secondFactorPasskey)
	router.Group(func(agent chi.Router) {
		agent.Use(a.requireAgent)
		agent.Use(a.rateLimit("agent", 120))
		agent.Get("/agent", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/agent/redeem", http.StatusSeeOther)
		})
		agent.Get("/agent/redeem", a.agentRedeemPage)
		agent.Post("/agent/redeem", a.agentRedeemPost)
		agent.Get("/agent/cards", a.agentCardRequests)
		agent.Post("/agent/cards/collect", a.agentCardCollect)
		agent.Get("/agent/receipt/{id}", a.agentReceiptPage)
		agent.Post("/agent/logout", a.agentLogout)
		agent.Get("/agent/security", a.securityPage(store.MFAScopeAgent))
		agent.Post("/agent/security/totp", a.securityStartTOTP(store.MFAScopeAgent))
		agent.Post("/agent/security/totp/verify", a.securityVerifyFactor(store.MFAScopeAgent))
		agent.Post("/agent/security/email", a.securityStartEmail(store.MFAScopeAgent))
		agent.Post("/agent/security/email/verify", a.securityVerifyFactor(store.MFAScopeAgent))
		agent.Post("/agent/security/passkeys/begin", a.securityPasskeyBegin(store.MFAScopeAgent))
		agent.Post("/agent/security/passkeys/finish", a.securityPasskeyFinish(store.MFAScopeAgent))
		agent.Post("/agent/security/factors/{id}/revoke", a.securityRevokeFactor(store.MFAScopeAgent))
		agent.Post("/agent/security/factors/{id}/rename", a.securityRenameFactor(store.MFAScopeAgent))
		agent.Post("/agent/security/factors/revoke-all", a.securityRevokeAll(store.MFAScopeAgent))
	})

	// Group-leader portal: invited leaders register their own group and view
	// only that group's recipients and payment status.
	router.Get("/group-leader/register", a.groupLeaderRegisterPage)
	router.With(a.limitLogin).Post("/group-leader/register", a.groupLeaderRegisterPost)
	router.Get("/group-leader/login", a.groupLeaderLoginPage)
	router.With(a.limitLogin).Post("/group-leader/login", a.groupLeaderLoginPost)
	router.Group(func(gl chi.Router) {
		gl.Use(a.requireGroupLeader)
		gl.Use(a.rateLimit("group-leader", 120))
		gl.Get("/group-leader", a.groupLeaderPortalPage)
		gl.Post("/group-leader/logout", a.groupLeaderLogout)
	})
	return router
}

func (a *App) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	checks := map[string]string{"database": "ok"}
	ready := true
	if err := a.store.Ping(ctx); err != nil {
		checks["database"] = err.Error()
		ready = false
	}
	if a.eventBus != nil {
		checks["event_bus"] = "ok"
	} else {
		checks["event_bus"] = "not_configured"
	}
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{"status": checks, "ready": ready})
}

type contextKey string

const csrfContextKey contextKey = "csrf"
const adminIDContextKey contextKey = "admin_id"
const adminRoleContextKey contextKey = "admin_role"
const adminEmailContextKey contextKey = "admin_email"
const merchantIDContextKey contextKey = "merchant_id"
const merchantNameContextKey contextKey = "merchant_name"
const merchantCSRFContextKey contextKey = "merchant_csrf"
const merchantBulkContextKey contextKey = "merchant_bulk_enabled"
const agentUserIDContextKey contextKey = "agent_user_id"
const agentMerchantIDContextKey contextKey = "agent_merchant_id"
const agentCSRFContextKey contextKey = "agent_csrf"
const groupLeaderIDContextKey contextKey = "group_leader_id"
const groupLeaderCSRFContextKey contextKey = "group_leader_csrf"

func (a *App) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(adminCookieName)
		if err != nil {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		adminID, role, email, csrf, err := a.store.ValidateAdminSession(r.Context(), cookie.Value)
		if err != nil {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		ctx := context.WithValue(r.Context(), csrfContextKey, csrf)
		ctx = context.WithValue(ctx, adminIDContextKey, adminID)
		ctx = context.WithValue(ctx, adminRoleContextKey, role)
		ctx = context.WithValue(ctx, adminEmailContextKey, email)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// audit records a privileged action with actor identity and IP into the
// tamper-evident chain. A failed write is logged loudly but does not abort the
// action, so a storage hiccup can never freeze payments or admin operations.
func (a *App) audit(r *http.Request, action, resourceType, resourceID string, details map[string]any) {
	ctx := r.Context()
	entry := store.AuditLog{
		ActorType:  "system",
		ActorEmail: sql.NullString{},
		Action:     action,
	}
	if id := merchantIDFromContext(ctx); id != uuid.Nil {
		entry.ActorType = "merchant"
		entry.ActorID = uuid.NullUUID{UUID: id, Valid: true}
		if memberID := merchantMemberIDFromContext(ctx); memberID != uuid.Nil {
			entry.ActorID = uuid.NullUUID{UUID: memberID, Valid: true}
		}
		if email := merchantMemberEmailFromContext(ctx); email != "" {
			entry.ActorEmail = sql.NullString{String: email, Valid: true}
		}
	} else if id := agentUserIDFromContext(ctx); id != uuid.Nil {
		entry.ActorType = "agent"
		entry.ActorID = uuid.NullUUID{UUID: id, Valid: true}
	} else if id := adminIDFromContext(ctx); id != uuid.Nil {
		entry.ActorType = "admin"
		entry.ActorID = uuid.NullUUID{UUID: id, Valid: true}
		entry.ActorEmail = sql.NullString{String: adminEmailFromContext(ctx), Valid: true}
	}
	entry.IP = sql.NullString{String: clientIP(r), Valid: true}
	entry.ResourceType = sql.NullString{String: resourceType, Valid: resourceType != ""}
	entry.ResourceID = sql.NullString{String: resourceID, Valid: resourceID != ""}
	entry.Details = details
	_, err := a.store.AppendAuditLog(ctx, entry)
	if err != nil {
		a.logger.Error("audit log write failed", "action", action, "resource_type", resourceType, "resource_id", resourceID, "error", err)
	}
}

// requireRole gates a route to admins holding any of the given roles.
func (a *App) requireRole(roles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(roles))
	for _, role := range roles {
		allowed[role] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !allowed[adminRoleFromContext(r.Context())] {
				http.Error(w, "you do not have permission to do this", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func adminIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(adminIDContextKey).(uuid.UUID)
	return id
}

func adminRoleFromContext(ctx context.Context) string {
	role, _ := ctx.Value(adminRoleContextKey).(string)
	return role
}

func adminEmailFromContext(ctx context.Context) string {
	email, _ := ctx.Value(adminEmailContextKey).(string)
	return email
}

func csrfFromContext(ctx context.Context) string {
	value, _ := ctx.Value(csrfContextKey).(string)
	return value
}

func merchantIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(merchantIDContextKey).(uuid.UUID)
	return id
}

func merchantNameFromContext(ctx context.Context) string {
	name, _ := ctx.Value(merchantNameContextKey).(string)
	return name
}

func merchantCSRFFromContext(ctx context.Context) string {
	value, _ := ctx.Value(merchantCSRFContextKey).(string)
	return value
}

func merchantBulkEnabledFromContext(ctx context.Context) bool {
	enabled, _ := ctx.Value(merchantBulkContextKey).(bool)
	return enabled
}

func agentUserIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(agentUserIDContextKey).(uuid.UUID)
	return id
}

func agentMerchantIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(agentMerchantIDContextKey).(uuid.UUID)
	return id
}

func agentCSRFFromContext(ctx context.Context) string {
	value, _ := ctx.Value(agentCSRFContextKey).(string)
	return value
}

// requireAgent gates the agent console: a valid agent session loads the console
// identity and the agent merchant it operates, both of which the handlers scope
// every read and write to.
func (a *App) requireAgent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(agentCookieName)
		if err != nil {
			http.Redirect(w, r, "/agent/login", http.StatusSeeOther)
			return
		}
		agentUserID, agentMerchantID, csrf, err := a.store.ValidateAgentSession(r.Context(), cookie.Value)
		if err != nil {
			http.Redirect(w, r, "/agent/login", http.StatusSeeOther)
			return
		}
		ctx := context.WithValue(r.Context(), agentUserIDContextKey, agentUserID)
		ctx = context.WithValue(ctx, agentMerchantIDContextKey, agentMerchantID)
		ctx = context.WithValue(ctx, agentCSRFContextKey, csrf)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// renderAgent renders an agent-console page with the shared chrome and the
// session's CSRF token.
func (a *App) renderAgent(w http.ResponseWriter, name string, r *http.Request, title string, data map[string]any) {
	a.renderAgentStatus(w, name, r, title, data, http.StatusOK)
}

// renderAgentStatus renders an agent-console page with an explicit status code.
func (a *App) renderAgentStatus(w http.ResponseWriter, name string, r *http.Request, title string, data map[string]any, status int) {
	data["AppName"] = a.cfg.AppName
	data["Title"] = title
	data["CSRF"] = agentCSRFFromContext(r.Context())
	data["AgentMerchantID"] = agentMerchantIDFromContext(r.Context())
	a.renderStatus(w, name, data, status)
}

// requireGroupLeader gates the group-leader portal: a valid session binds the
// request to one leader, whose single group scopes every read.
func (a *App) requireGroupLeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(groupLeaderCookieName)
		if err != nil {
			http.Redirect(w, r, "/group-leader/login", http.StatusSeeOther)
			return
		}
		leaderID, csrf, err := a.store.ValidateGroupLeaderSession(r.Context(), cookie.Value)
		if err != nil {
			http.Redirect(w, r, "/group-leader/login", http.StatusSeeOther)
			return
		}
		leader, err := a.store.GroupLeaderByID(r.Context(), leaderID)
		if err != nil || leader.Status != store.GroupLeaderStatusActive {
			_ = a.store.DeleteGroupLeaderSession(r.Context(), cookie.Value)
			http.SetCookie(w, &http.Cookie{Name: groupLeaderCookieName, Path: "/group-leader", MaxAge: -1, HttpOnly: true, Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/group-leader/login", http.StatusSeeOther)
			return
		}
		ctx := context.WithValue(r.Context(), groupLeaderIDContextKey, leaderID)
		ctx = context.WithValue(ctx, groupLeaderCSRFContextKey, csrf)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// renderGroupLeader renders a group-leader portal page with the session CSRF.
func (a *App) renderGroupLeader(w http.ResponseWriter, name string, r *http.Request, title string, data map[string]any) {
	data["AppName"] = a.cfg.AppName
	data["Title"] = title
	data["CSRF"] = groupLeaderCSRFFromContext(r.Context())
	data["Path"] = r.URL.Path
	a.render(w, name, data)
}

func (a *App) requireMerchant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(merchantCookieName)
		if err != nil {
			http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
			return
		}
		identity, err := a.store.MerchantSessionFromToken(r.Context(), cookie.Value)
		if err != nil {
			http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
			return
		}
		merchantID := identity.MerchantID
		ctx := context.WithValue(r.Context(), merchantIDContextKey, merchantID)
		ctx = context.WithValue(ctx, merchantCSRFContextKey, identity.CSRF)
		ctx = context.WithValue(ctx, merchantRoleContextKey, identity.Role)
		ctx = context.WithValue(ctx, merchantMemberEmailContextKey, identity.Email)
		if identity.MemberID != nil {
			ctx = context.WithValue(ctx, merchantMemberIDContextKey, *identity.MemberID)
		}
		active, bulkEnabled, err := a.store.MerchantAccess(ctx, merchantID)
		if err != nil {
			http.Error(w, "account unavailable", http.StatusInternalServerError)
			return
		}
		if !active {
			_ = a.store.DeleteMerchantSession(r.Context(), cookie.Value)
			http.SetCookie(w, &http.Cookie{Name: merchantCookieName, Path: "/merchant", MaxAge: -1, HttpOnly: true, Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/merchant/login?disabled=1", http.StatusSeeOther)
			return
		}
		ctx = context.WithValue(ctx, merchantBulkContextKey, bulkEnabled)
		name, err := a.store.MerchantNameByID(ctx, merchantID)
		if err != nil {
			a.logger.ErrorContext(ctx, "load merchant name", "error", err)
			http.Error(w, "account unavailable", http.StatusInternalServerError)
			return
		}
		ctx = context.WithValue(ctx, merchantNameContextKey, name)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) requireBulkPayments(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !merchantBulkEnabledFromContext(r.Context()) {
			http.Error(w, "bulk payments are not enabled for this account", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) requireSponsor(next http.Handler) http.Handler {
	return a.requireMerchant(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok, err := a.store.IsSponsor(r.Context(), merchantIDFromContext(r.Context()))
		if err != nil {
			http.Error(w, "account unavailable", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "sponsor tools are not enabled for this account", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (a *App) renderMerchant(w http.ResponseWriter, name string, r *http.Request, title string, data map[string]any) {
	data["AppName"] = a.cfg.AppName
	data["Title"] = title
	data["CSRF"] = merchantCSRFFromContext(r.Context())
	data["MerchantID"] = merchantIDFromContext(r.Context())
	data["MerchantName"] = merchantNameFromContext(r.Context())
	data["BulkEnabled"] = merchantBulkEnabledFromContext(r.Context())
	data["Role"] = merchantRoleFromContext(r.Context())
	data["MemberEmail"] = merchantMemberEmailFromContext(r.Context())
	data["Path"] = r.URL.Path
	a.render(w, name, data)
}

func extractDataSize(name string) string {
	match := regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?\s*(?:MB|GB|TB))`).FindString(name)
	if strings.TrimSpace(match) == "" {
		return "Data bundle"
	}
	return strings.ToUpper(strings.ReplaceAll(match, " ", ""))
}

func extractValidity(name string) string {
	match := regexp.MustCompile(`(?i)([0-9]+\s*(?:day|days|week|weeks|month|months|hour|hours))`).FindString(name)
	if strings.TrimSpace(match) == "" {
		return "Validity varies"
	}
	return strings.TrimSpace(match)
}

func (a *App) limitLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if retryAfter := a.limiter.retryAfter(clientIP(r)); retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
			http.Error(w, "too many login attempts", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateLimit enforces a fixed-window cap per client IP. The key names the
// route class (webhook, public, scan) so limits are isolated per class.
func (a *App) rateLimit(class string, limit int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a.rateLimiter == nil || limit <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			key := class + ":" + clientIP(r)
			allowed, retryAfter := a.rateLimiter.Allow(r.Context(), key, limit, time.Minute)
			if !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (a *App) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		path := r.URL.Path
		if strings.HasPrefix(path, "/r/") {
			path = "/r/:token"
		}
		a.logger.InfoContext(r.Context(), "request",
			"method", r.Method,
			"path", path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
		)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.status = code
	sw.ResponseWriter.WriteHeader(code)
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data: blob:; font-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'")
		if a.cfg.Environment == "production" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) renderAdmin(w http.ResponseWriter, name string, r *http.Request, title string, data map[string]any) {
	data["AppName"] = a.cfg.AppName
	data["Title"] = title
	data["CSRF"] = csrfFromContext(r.Context())
	data["AdminRole"] = adminRoleFromContext(r.Context())
	data["AdminEmail"] = adminEmailFromContext(r.Context())
	data["Path"] = r.URL.Path
	if r.Header.Get("HX-Request") == "true" {
		a.renderAdminFragment(w, name, data)
		return
	}
	a.render(w, name, data)
}

func (a *App) render(w http.ResponseWriter, name string, data any) {
	a.renderStatus(w, name, data, http.StatusOK)
}

func (a *App) renderStatus(w http.ResponseWriter, name string, data any, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.templates.ExecuteTemplate(w, name, data); err != nil {
		a.logger.Error("render template", "template", name, "error", err)
	}
}

func readBody(r *http.Request, limit int64) ([]byte, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("request body is too large")
	}
	return body, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// logWebhookBody dumps the exact raw bytes of an inbound provider webhook at
// INFO level. Gated behind WEBHOOK_BODY_LOG_ENABLED; used to inspect the true
// payload a provider sends (Meta's webhook tester uses a different shape than
// the production delivery) before signature validation.
func (a *App) logWebhookBody(provider string, body []byte) {
	if !a.cfg.WebhookBodyLogEnabled {
		return
	}
	a.logger.InfoContext(context.Background(), "webhook body", "provider", provider, "body", string(body))
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote := net.ParseIP(host)
	if remote == nil || !trustedProxyIP(remote) {
		return host
	}
	// Behind a trusted reverse proxy (Caddy in compose), prefer the
	// client identity forwarded by the proxy. Never trust these headers
	// when the direct peer is not a trusted proxy.
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if ip := net.ParseIP(xri); ip != nil {
			return ip.String()
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// Leftmost is the original client; proxies append to the right.
		for _, part := range strings.Split(xff, ",") {
			part = strings.TrimSpace(part)
			if ip := net.ParseIP(part); ip != nil {
				return ip.String()
			}
		}
	}
	return host
}

// trustedProxyIP reports whether an immediate peer is a proxy we trust to
// supply forwarded client IP headers. In this deployment Caddy runs on the same
// private/docker network; public clients never connect to the app directly.
func trustedProxyIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

func maskPII(value string) string {
	if strings.Contains(value, "@") {
		parts := strings.SplitN(value, "@", 2)
		if len(parts[0]) <= 2 {
			return "**@" + parts[1]
		}
		return parts[0][:2] + "***@" + parts[1]
	}
	if len(value) > 7 {
		return value[:4] + "****" + value[len(value)-3:]
	}
	return "****"
}
