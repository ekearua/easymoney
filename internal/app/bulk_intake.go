package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/logging"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

// Intake bot-protection and size limits.
const (
	intakeBodyLimit         = 16 << 10
	intakeTokenLength       = 43
	intakeDefaultIPLimit    = 30
	intakeDefaultTokenLimit = 10
)

// intakePublicBaseURL returns the base URL used to build intake links.
func (a *App) intakePublicBaseURL(r *http.Request) string {
	base := strings.TrimRight(strings.TrimSpace(a.cfg.BaseURL), "/")
	if base != "" {
		return base
	}
	scheme := "http"
	if r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	if r != nil && strings.TrimSpace(r.Host) != "" {
		return scheme + "://" + r.Host
	}
	return ""
}

// validIntakeToken checks the token is the 32-byte base64url form.
func validIntakeToken(token string) bool {
	if len(token) != intakeTokenLength {
		return false
	}
	for _, c := range token {
		switch {
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// intakeFormSecret derives the HMAC secret used to sign form start timestamps.
func (a *App) intakeFormSecret() []byte {
	if len(a.cfg.DataEncryptionKey) > 0 {
		sum := sha256.Sum256(append([]byte("bulk-intake-form:"), a.cfg.DataEncryptionKey...))
		return sum[:]
	}
	sum := sha256.Sum256([]byte("bulk-intake-form-dev:" + a.cfg.AppName + ":" + a.cfg.Environment))
	return sum[:]
}

func (a *App) intakeFormSignature(started int64, tokenHash string) string {
	mac := hmac.New(sha256.New, a.intakeFormSecret())
	fmt.Fprintf(mac, "%d|%s", started, tokenHash)
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *App) intakeFormSigValid(started int64, tokenHash, sig string) bool {
	if started <= 0 {
		return false
	}
	expected := a.intakeFormSignature(started, tokenHash)
	if len(sig) != len(expected) {
		return false
	}
	return hmac.Equal([]byte(sig), []byte(expected))
}

func (a *App) intakeClientHash(kind, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	mac := hmac.New(sha256.New, a.intakeFormSecret())
	mac.Write([]byte(kind + ":" + value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *App) intakeLimitAllows(w http.ResponseWriter, r *http.Request, tokenHash string) bool {
	if a.rateLimiter == nil {
		return true
	}
	ipLimit := a.cfg.BulkIntakeRateLimitIPPerMinute
	if ipLimit <= 0 {
		ipLimit = intakeDefaultIPLimit
	}
	if allowed, retry := a.rateLimiter.Allow(r.Context(), "intake:ip:"+a.intakeClientHash("ip", clientIP(r)), ipLimit, time.Minute); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return false
	}
	tokenLimit := a.cfg.BulkIntakeRateLimitTokenPerMinute
	if tokenLimit <= 0 {
		tokenLimit = intakeDefaultTokenLimit
	}
	if allowed, retry := a.rateLimiter.Allow(r.Context(), "intake:token:"+tokenHash, tokenLimit, time.Minute); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return false
	}
	return true
}

func setIntakePublicHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'")
}

func (a *App) intakeServerError(w http.ResponseWriter, r *http.Request, op string, err error) {
	reqID := logging.RequestIDFromContext(r.Context())
	a.logger.ErrorContext(r.Context(), "bulk intake request failed", "op", op, "request_id", reqID, "error", err)
	setIntakePublicHeaders(w)
	http.Error(w, "Something went wrong. Please try again later. Request ID: "+reqID, http.StatusInternalServerError)
}

func (a *App) renderIntakeForm(w http.ResponseWriter, r *http.Request, actionURL, linkKey string, merchantName string, values map[string]string, fieldErrors map[string]string, banks []store.Bank, groups []store.RecipientGroup, states []string, lgasByState map[string][]string, status int) {
	setIntakePublicHeaders(w)
	if values == nil {
		values = map[string]string{}
	}
	if fieldErrors == nil {
		fieldErrors = map[string]string{}
	}
	if strings.TrimSpace(values["state"]) == "" && len(states) > 0 {
		values["state"] = states[0]
	}
	if strings.TrimSpace(values["lga"]) == "" {
		if lgas, ok := lgasByState[values["state"]]; ok && len(lgas) > 0 {
			values["lga"] = lgas[0]
		}
	}
	retentionDays := 30
	if a.cfg.BulkIntakeRetention > 0 {
		retentionDays = int(a.cfg.BulkIntakeRetention / (24 * time.Hour))
		if retentionDays < 1 {
			retentionDays = 1
		}
	}
	started := time.Now().UTC().Unix()
	data := map[string]any{
		"AppName":         a.cfg.AppName,
		"Title":           merchantName + " - Association/Cooperative/Group details",
		"MerchantName":    merchantName,
		"ActionURL":       actionURL,
		"Values":          values,
		"Errors":          fieldErrors,
		"Banks":           banks,
		"Groups":          groups,
		"States":          states,
		"LGAsByState":     lgasByState,
		"LGAsByStateJSON": template.JS(mustMarshalJSON(lgasByState)),
		"FormStarted":     started,
		"FormSig":         a.intakeFormSignature(started, linkKey),
		"Consent":         strings.EqualFold(strings.TrimSpace(values["consent"]), "1") || strings.EqualFold(strings.TrimSpace(values["consent"]), "on") || strings.EqualFold(strings.TrimSpace(values["consent"]), "yes"),
		"RetentionDays":   retentionDays,
	}
	a.renderStatus(w, "bulk_intake_form.html", data, status)
}

func (a *App) renderIntakeVINConfirmation(w http.ResponseWriter, r *http.Request, actionURL, linkKey, merchantName string, pendingID uuid.UUID, errorMessage string, status int) {
	setIntakePublicHeaders(w)
	data := map[string]any{
		"AppName":       a.cfg.AppName,
		"Title":         merchantName + " - Confirm VIN",
		"MerchantName":  merchantName,
		"ActionURL":     actionURL + "/confirm-vin",
		"PendingID":     pendingID.String(),
		"FormStarted":   time.Now().UTC().Unix(),
		"FormSig":       a.intakeFormSignature(time.Now().UTC().Unix(), linkKey),
		"Error":         errorMessage,
		"RetentionDays": 30,
	}
	a.renderStatus(w, "bulk_intake_vin_confirmation.html", data, status)
}

func (a *App) publicBulkIntakeConfirmVIN(w http.ResponseWriter, r *http.Request) {
	setIntakePublicHeaders(w)
	reference, ok := intakeLinkReferenceFromRequest(r)
	a.logger.InfoContext(r.Context(), "DEBUG confirm-vin", "ok", ok, "merchantSlug", chi.URLParam(r, "merchantSlug"), "publicSlug", chi.URLParam(r, "publicSlug"), "intakeSlug", chi.URLParam(r, "intakeSlug"), "id", chi.URLParam(r, "id"), "token", chi.URLParam(r, "token"), "actionURL", reference.ActionURL)
	if !ok {
		a.renderIntakeUnavailable(w, r)
		return
	}
	if !a.intakeLimitAllows(w, r, reference.KeyHash) {
		return
	}
	ctx := r.Context()
	pendingID, err := uuid.Parse(strings.TrimSpace(r.FormValue("pending_id")))
	if err != nil {
		a.renderIntakeUnavailable(w, r)
		return
	}
	pending, _, err := a.store.GetPendingIntakeConfirmation(ctx, pendingID)
	if err != nil {
		if errors.Is(err, store.ErrIntakeConfirmationNotFound) {
			a.renderIntakeUnavailable(w, r)
			return
		}
		a.intakeServerError(w, r, "load pending intake confirmation", err)
		return
	}
	if pending.LinkID != reference.ID && pending.LinkID != uuid.Nil && reference.ID == uuid.Nil {
		// Legacy token route: verify the pending link belongs to the resolved link.
	}
	link, merchant, ok, err := a.resolveIntakeLink(ctx, r, reference)
	a.logger.InfoContext(ctx, "DEBUG resolve", "ok", ok, "err", err, "linkID", link.ID, "pendingLinkID", pending.LinkID, "linkMerchantID", link.MerchantID, "pendingMerchantID", pending.MerchantID)
	if err != nil {
		a.intakeServerError(w, r, "resolve intake link", err)
		return
	}
	if !ok || pending.LinkID != link.ID || pending.MerchantID != link.MerchantID {
		a.renderIntakeUnavailable(w, r)
		return
	}
	submittedVIN := strings.TrimSpace(r.FormValue("vin_confirm"))
	if submittedVIN == "" {
		a.renderIntakeVINConfirmation(w, r, reference.ActionURL, reference.KeyHash, merchant.Name, pendingID, "Please re-enter your VIN.", http.StatusUnprocessableEntity)
		return
	}
	sub, err := a.store.ConfirmPendingIntakeVIN(ctx, pendingID, submittedVIN)
	if errors.Is(err, store.ErrIntakeConfirmationMismatch) {
		a.renderIntakeVINConfirmation(w, r, reference.ActionURL, reference.KeyHash, merchant.Name, pendingID, "The re-entered VIN did not match. Please try again.", http.StatusUnprocessableEntity)
		return
	}
	if errors.Is(err, store.ErrIntakeConfirmationNotFound) || errors.Is(err, store.ErrIntakeConfirmationAttemptsExhausted) {
		a.renderIntakeUnavailable(w, r)
		return
	}
	if errors.Is(err, store.ErrIntakeDuplicateSubmission) {
		a.renderIntakeConfirmation(w, r)
		return
	}
	if errors.Is(err, store.ErrIntakeLinkUnavailable) {
		a.renderIntakeUnavailable(w, r)
		return
	}
	if err != nil {
		a.intakeServerError(w, r, "confirm intake VIN", err)
		return
	}
	if sub.CleaningStatus == store.IntakeStatusClean {
		recipient, promoteErr := a.store.PromoteBulkIntakeSubmission(
			r.Context(), link.MerchantID, sub.ID, uuid.Nil, "", sub.BankCode, false,
		)
		if promoteErr != nil {
			a.logger.ErrorContext(ctx, "clean public intake promotion failed", "submission_id", sub.ID, "error", promoteErr)
		} else {
			recipientID := recipient.ID
			sub.CleaningStatus = store.IntakeStatusPromoted
			sub.PromotedRecipient = &recipientID
		}
	}
	a.auditIntakeSubmission(r, link, sub)
	a.renderIntakeConfirmation(w, r)
}

func (a *App) renderIntakeConfirmation(w http.ResponseWriter, r *http.Request) {
	setIntakePublicHeaders(w)
	data := map[string]any{
		"AppName": a.cfg.AppName,
		"Title":   "Details received",
	}
	a.renderStatus(w, "bulk_intake_confirmation.html", data, http.StatusOK)
}

func (a *App) renderIntakeUnavailable(w http.ResponseWriter, r *http.Request) {
	setIntakePublicHeaders(w)
	data := map[string]any{
		"AppName": a.cfg.AppName,
		"Title":   "Link unavailable",
	}
	a.renderStatus(w, "bulk_intake_unavailable.html", data, http.StatusGone)
}

type intakeLinkReference struct {
	ID           uuid.UUID
	MerchantSlug string
	PublicSlug   string
	KeyHash      string
	ActionURL    string
}

func intakeLinkReferenceFromRequest(r *http.Request) (intakeLinkReference, bool) {
	if token := strings.TrimSpace(chi.URLParam(r, "token")); token != "" {
		if !validIntakeToken(token) {
			return intakeLinkReference{}, false
		}
		return intakeLinkReference{
			KeyHash:   store.HashBulkIntakeToken(token),
			ActionURL: "/r/" + token,
		}, true
	}
	if rawID := strings.TrimSpace(chi.URLParam(r, "id")); rawID != "" {
		id, err := uuid.Parse(rawID)
		if err != nil {
			return intakeLinkReference{}, false
		}
		return intakeLinkReference{
			ID:           id,
			MerchantSlug: strings.TrimSpace(chi.URLParam(r, "merchantSlug")),
			PublicSlug:   strings.TrimSpace(chi.URLParam(r, "intakeSlug")),
			KeyHash:      store.HashBulkIntakeToken(id.String()),
			ActionURL:    r.URL.EscapedPath(),
		}, true
	}
	merchantSlug := strings.TrimSpace(chi.URLParam(r, "merchantSlug"))
	publicSlug := strings.TrimSpace(chi.URLParam(r, "publicSlug"))
	if merchantSlug == "" || publicSlug == "" {
		return intakeLinkReference{}, false
	}
	return intakeLinkReference{
		MerchantSlug: merchantSlug,
		PublicSlug:   publicSlug,
		KeyHash:      store.HashBulkIntakeToken(merchantSlug + "/" + publicSlug),
		ActionURL:    r.URL.EscapedPath(),
	}, true
}

func intakeSlug(value string) string {
	var slug strings.Builder
	lastWasDash := true
	for _, char := range strings.ToLower(strings.TrimSpace(value)) {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			slug.WriteRune(char)
			lastWasDash = false
			continue
		}
		if !lastWasDash {
			slug.WriteByte('-')
			lastWasDash = true
		}
	}
	return strings.Trim(slug.String(), "-")
}

func intakeTitleSlug(label string) string {
	slug := intakeSlug(label)
	if slug == "" {
		return "intake"
	}
	return slug
}

func intakePublicLinkPath(merchantSlug, publicSlug string) string {
	return "/r/" + url.PathEscape(merchantSlug) + "/" + url.PathEscape(publicSlug)
}

func (a *App) resolveIntakeLink(ctx context.Context, r *http.Request, reference intakeLinkReference) (store.BulkIntakeLink, store.Merchant, bool, error) {
	var link store.BulkIntakeLink
	var ok bool
	var err error
	switch {
	case reference.ID != uuid.Nil:
		link, ok, err = a.store.BulkIntakeLinkByID(ctx, reference.ID)
	case reference.PublicSlug != "":
		link, ok, err = a.store.BulkIntakeLinkByPublicSlug(ctx, reference.MerchantSlug, reference.PublicSlug)
	default:
		link, ok, err = a.store.BulkIntakeLinkByTokenHash(ctx, reference.KeyHash)
	}
	if err != nil || !ok {
		return store.BulkIntakeLink{}, store.Merchant{}, ok, err
	}
	merchant, err := a.store.MerchantByID(ctx, link.MerchantID)
	if err != nil {
		return store.BulkIntakeLink{}, store.Merchant{}, false, err
	}
	if reference.ID != uuid.Nil && (reference.MerchantSlug != merchant.Slug ||
		chi.URLParam(r, "intakeSlug") != intakeTitleSlug(link.Label)) {
		return store.BulkIntakeLink{}, store.Merchant{}, false, nil
	}
	return link, merchant, true, nil
}

func (a *App) intakeOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))
	// A browser reporting a same-origin or no-site request is trusted even
	// when the Origin header is absent or opaque.
	if sfs == "same-origin" || sfs == "none" {
		return true
	}
	if origin == "" {
		return true
	}
	if origin == "null" {
		return sfs == "" // opaque origin with no fetch metadata is ambiguous; allow only if no metadata
	}
	u, err := url.Parse(origin)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return false
	}
	if strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) {
		return true
	}
	if base, err := url.Parse(strings.TrimSpace(a.cfg.BaseURL)); err == nil && base.Host != "" {
		if strings.EqualFold(u.Host, base.Host) {
			return true
		}
	}
	return false
}

func (a *App) auditIntakeSubmission(r *http.Request, link store.BulkIntakeLink, sub store.BulkIntakeSubmission) {
	ctx := r.Context()
	entry := store.AuditLog{
		ActorType:    "system",
		Action:       "merchant.records.intake_submitted",
		ResourceType: sqlNull("bulk_intake_submission"),
		ResourceID:   sqlNull(sub.ID.String()),
		Details: map[string]any{
			"merchant_id":     link.MerchantID.String(),
			"link_id":         link.ID.String(),
			"token_prefix":    link.TokenPrefix,
			"submission_id":   sub.ID.String(),
			"cleaning_status": sub.CleaningStatus,
		},
	}
	entry.IP = sqlNull(a.intakeClientHash("ip", clientIP(r)))
	_, _ = a.store.AppendAuditLog(ctx, entry)
}

func sqlNull(value string) sql.NullString {
	if strings.TrimSpace(value) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: value, Valid: true}
}

// publicBulkIntakeForm renders the form for an active link.
func (a *App) publicBulkIntakeForm(w http.ResponseWriter, r *http.Request) {
	setIntakePublicHeaders(w)
	reference, ok := intakeLinkReferenceFromRequest(r)
	if !ok {
		a.renderIntakeUnavailable(w, r)
		return
	}
	if !a.intakeLimitAllows(w, r, reference.KeyHash) {
		return
	}
	ctx := r.Context()
	link, merchant, ok, err := a.resolveIntakeLink(ctx, r, reference)
	if err != nil {
		a.intakeServerError(w, r, "resolve intake link", err)
		return
	}
	if !ok {
		a.renderIntakeUnavailable(w, r)
		return
	}
	banks, err := a.store.SearchBanks(ctx, "", 100)
	if err != nil {
		a.intakeServerError(w, r, "load bank directory", err)
		return
	}
	groups, err := a.store.ListRecipientGroups(ctx, link.MerchantID)
	if err != nil {
		a.intakeServerError(w, r, "load Association/Cooperative/Group names", err)
		return
	}
	states := service.NigeriaStates
	lgasByState := service.NigeriaLGAsByState
	a.renderIntakeForm(w, r, reference.ActionURL, reference.KeyHash, merchant.Name,
		map[string]string{}, map[string]string{}, banks, groups, states, lgasByState, http.StatusOK)
}

// publicBulkIntakeSubmit consumes the link and stages the submission on success.
func (a *App) publicBulkIntakeSubmit(w http.ResponseWriter, r *http.Request) {
	setIntakePublicHeaders(w)
	reference, ok := intakeLinkReferenceFromRequest(r)
	if !ok {
		a.renderIntakeUnavailable(w, r)
		return
	}
	if !a.intakeLimitAllows(w, r, reference.KeyHash) {
		return
	}
	ctx := r.Context()
	link, merchant, ok, err := a.resolveIntakeLink(ctx, r, reference)
	if err != nil {
		a.intakeServerError(w, r, "resolve intake link", err)
		return
	}
	if !ok {
		a.renderIntakeUnavailable(w, r)
		return
	}

	if strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))) != "" {
		mediaType := strings.TrimSpace(r.Header.Get("Content-Type"))
		if i := strings.Index(mediaType, ";"); i >= 0 {
			mediaType = mediaType[:i]
		}
		if strings.ToLower(strings.TrimSpace(mediaType)) != "application/x-www-form-urlencoded" {
			http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, intakeBodyLimit)
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body is too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !a.intakeOriginAllowed(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// Reject unknown fields outright.
	allowedFields := map[string]bool{
		"phone": true, "name": true, "bvn": true, "nin": true, "vin": true,
		"group_id": true, "group_name": true,
		"account_number": true, "bank_name": true, "account_name": true,
		"state": true, "lga": true, "ward": true, "polling_unit": true,
		"consent": true, "website": true, "form_started": true, "form_sig": true,
	}
	for key := range r.PostForm {
		if !allowedFields[key] {
			http.Error(w, "unknown field", http.StatusBadRequest)
			return
		}
	}

	rawValues := map[string]string{}
	for key := range allowedFields {
		if key != "website" && key != "form_started" && key != "form_sig" {
			rawValues[key] = strings.TrimSpace(r.PostForm.Get(key))
		}
	}
	rawValues["consent"] = strings.TrimSpace(r.PostForm.Get("consent"))

	// Honeypot: any filled value is a bot; render a neutral confirmation.
	if strings.TrimSpace(r.PostForm.Get("website")) != "" {
		a.logger.WarnContext(ctx, "intake honeypot triggered", "request_id", logging.RequestIDFromContext(ctx), "link_prefix", link.TokenPrefix)
		a.renderIntakeConfirmation(w, r)
		return
	}

	// Bot/fill-time checks (skipped when MinFill is zero).
	if a.cfg.BulkIntakeMinFill > 0 {
		startedRaw := strings.TrimSpace(r.PostForm.Get("form_started"))
		sig := strings.TrimSpace(r.PostForm.Get("form_sig"))
		started, err := strconv.ParseInt(startedRaw, 10, 64)
		if err != nil || !a.intakeFormSigValid(started, reference.KeyHash, sig) {
			a.logger.WarnContext(ctx, "intake form signature invalid", "request_id", logging.RequestIDFromContext(ctx), "link_prefix", link.TokenPrefix)
			a.renderIntakeConfirmation(w, r)
			return
		}
		if time.Since(time.Unix(started, 0)) < a.cfg.BulkIntakeMinFill {
			a.logger.WarnContext(ctx, "intake fill-time too short", "request_id", logging.RequestIDFromContext(ctx), "link_prefix", link.TokenPrefix)
			a.renderIntakeConfirmation(w, r)
			return
		}
	}

	// Validation.
	groupChoice := parseIntakeGroupChoice(rawValues["group_id"], rawValues["group_name"])
	input := store.BulkIntakeSubmissionInput{
		PhoneE164:         rawValues["phone"],
		GroupID:           groupChoice.GroupID,
		ReportedGroupName: groupChoice.ReportedName,
		DisplayName:       rawValues["name"],
		BVN:               rawValues["bvn"],
		NIN:               rawValues["nin"],
		VIN:               rawValues["vin"],
		AccountNumber:     rawValues["account_number"],
		BankName:          rawValues["bank_name"],
		AccountName:       rawValues["account_name"],
		State:             rawValues["state"],
		LGA:               rawValues["lga"],
		Ward:              rawValues["ward"],
		PollingUnit:       rawValues["polling_unit"],
		Source:            "public_form",
		SubmittedIPHash:   a.intakeClientHash("ip", clientIP(r)),
		SubmittedUAHash:   a.intakeClientHash("ua", r.UserAgent()),
	}
	validation := service.ValidateIntakeSubmission(input)
	fieldErrors := validation.FieldErrors
	if fieldErrors == nil {
		fieldErrors = map[string]string{}
	}
	consentRaw := rawValues["consent"]
	consentOK := strings.EqualFold(consentRaw, "1") || strings.EqualFold(consentRaw, "on") || strings.EqualFold(consentRaw, "yes")
	if !consentOK {
		fieldErrors["consent"] = "You must agree to the privacy notice to continue."
	}
	if groupChoice.ErrorField != "" {
		fieldErrors[groupChoice.ErrorField] = groupChoice.ErrorMessage
	}

	if len(fieldErrors) > 0 {
		banks, _ := a.store.SearchBanks(ctx, "", 100)
		groups, _ := a.store.ListRecipientGroups(ctx, link.MerchantID)
		states := service.NigeriaStates
		lgasByState := service.NigeriaLGAsByState
		values := map[string]string{}
		for k, v := range rawValues {
			values[k] = v
		}
		values["consent"] = consentRaw
		a.renderIntakeForm(w, r, reference.ActionURL, reference.KeyHash, merchant.Name,
			values, fieldErrors, banks, groups, states, lgasByState, http.StatusUnprocessableEntity)
		return
	}

	input = validation.Input
	input.SubmittedIPHash = a.intakeClientHash("ip", clientIP(r))
	input.SubmittedUAHash = a.intakeClientHash("ua", r.UserAgent())
	bankNotes, err := service.CleanIntakeBank(ctx, a.store, &input)
	if err != nil {
		a.intakeServerError(w, r, "clean intake bank", err)
		return
	}
	input.CleaningErrors = bankNotes

	input.VIN = service.NormalizeIntakeVIN(input.VIN)
	pendingID, err := a.store.CreatePendingIntakeConfirmation(ctx, link.ID, link.MerchantID, input)
	if err != nil {
		a.intakeServerError(w, r, "create pending intake confirmation", err)
		return
	}
	a.renderIntakeVINConfirmation(w, r, reference.ActionURL, reference.KeyHash, merchant.Name, pendingID, "", http.StatusOK)
}

const maxIntakeLinkTTL = 28 * 24 * time.Hour

// intakeLinkCustomTTL parses an optional custom UTC expiry date/time from the
// form. When blank, ok is false and the caller uses the preset TTL instead.
func intakeLinkCustomTTL(expiresAt string, now time.Time) (time.Duration, bool, error) {
	expiresAt = strings.TrimSpace(expiresAt)
	if expiresAt == "" {
		return 0, false, nil
	}
	expiry, err := time.Parse("2006-01-02T15:04", expiresAt)
	if err != nil {
		return 0, false, errors.New("Enter a valid custom expiry date and time (UTC).")
	}
	if !expiry.After(now) {
		return 0, false, errors.New("Custom expiry must be in the future (UTC).")
	}
	if expiry.After(now.Add(maxIntakeLinkTTL)) {
		return 0, false, errors.New("Custom expiry cannot be more than 4 weeks ahead.")
	}
	return expiry.Sub(now), true, nil
}

// intakeLinkTTL parses a per-link TTL from form input, defaulting and clamping.
func (a *App) intakeLinkTTL(ttl, ttlHours string) time.Duration {
	dur := a.cfg.BulkIntakeLinkTTL
	if dur <= 0 {
		dur = 24 * time.Hour
	}
	if dur > maxIntakeLinkTTL {
		dur = maxIntakeLinkTTL
	}
	if h := strings.TrimSpace(ttlHours); h != "" {
		if hours, err := strconv.Atoi(h); err == nil && hours > 0 {
			dur = time.Duration(hours) * time.Hour
			if dur > maxIntakeLinkTTL {
				dur = maxIntakeLinkTTL
			}
			if dur <= 0 {
				dur = 24 * time.Hour
			}
			return dur
		}
	}
	ttl = strings.TrimSpace(ttl)
	if ttl == "" {
		return dur
	}
	if d, err := time.ParseDuration(ttl); err == nil && d > 0 {
		if d > maxIntakeLinkTTL {
			d = maxIntakeLinkTTL
		}
		return d
	}
	if hours, err := strconv.Atoi(ttl); err == nil && hours > 0 {
		d := time.Duration(hours) * time.Hour
		if d > maxIntakeLinkTTL {
			d = maxIntakeLinkTTL
		}
		return d
	}
	return dur
}

// merchantIntakeLinks lists links and optionally shows a freshly created URL.
func (a *App) merchantIntakeLinks(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	links, err := a.store.ListBulkIntakeLinks(r.Context(), merchantID, 100)
	if err != nil {
		http.Error(w, "intake links unavailable", http.StatusInternalServerError)
		return
	}
	createdURL := ""
	if cookie, err := r.Cookie("intake_created_url"); err == nil && cookie.Value != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(cookie.Value); err == nil {
			createdURL = string(raw)
		}
		// Clear the one-time cookie.
		http.SetCookie(w, &http.Cookie{Name: "intake_created_url", Value: "", Path: "/merchant/records/intake-links", MaxAge: -1, HttpOnly: true, Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode})
	}
	now := time.Now().UTC()
	a.renderMerchant(w, "merchant_intake_links.html", r, "Recipient intake links", map[string]any{
		"GeneratedAtLabel": now.Format("2 Jan 2006 15:04 UTC"),
		"ExpiryMin":        now.Add(time.Minute).Format("2006-01-02T15:04"),
		"ExpiryMax":        now.Add(maxIntakeLinkTTL).Format("2006-01-02T15:04"),
		"ExpiryMinYear":    now.Year(),
		"ExpiryMaxYear":    now.Add(maxIntakeLinkTTL).Year(),
		"Links":            links,
		"CreatedURL":       createdURL,
		"Revoked":          r.URL.Query().Get("revoked") == "1",
		"Error":            r.URL.Query().Get("error"),
	})
}

// merchantIntakeLinkCreate mints a public campaign link with a merchant-unique slug.
func (a *App) merchantIntakeLinkCreate(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	memberID := merchantMemberIDFromContext(r.Context())
	merchant, err := a.store.MerchantByID(r.Context(), merchantID)
	if err != nil {
		a.logger.ErrorContext(r.Context(), "load merchant for intake link failed", "merchant_id", merchantID, "error", err)
		http.Error(w, "could not create link", http.StatusInternalServerError)
		return
	}
	label := strings.TrimSpace(r.FormValue("label"))
	ttl := a.intakeLinkTTL(r.FormValue("ttl"), r.FormValue("ttl_hours"))
	if customTTL, ok, err := intakeLinkCustomTTL(r.FormValue("expires_at"), time.Now().UTC()); err != nil {
		http.Redirect(w, r, "/merchant/records/intake-links?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	} else if ok {
		ttl = customTTL
	}
	maxSubmissions := 0
	if raw := strings.TrimSpace(r.FormValue("max_submissions")); raw != "" {
		if strings.EqualFold(raw, "unlimited") {
			maxSubmissions = 0
		} else if n, err := strconv.Atoi(raw); err == nil {
			maxSubmissions = n
		}
	}
	if maxSubmissions < 0 {
		maxSubmissions = 0
	}

	// Prohibit duplicate titles per merchant.
	if label != "" {
		links, _ := a.store.ListBulkIntakeLinks(r.Context(), merchantID, 500)
		for _, existing := range links {
			if strings.EqualFold(strings.TrimSpace(existing.Label), label) {
				http.Redirect(w, r, "/merchant/records/intake-links?error=An+intake+link+with+that+title+already+exists", http.StatusSeeOther)
				return
			}
		}
	}

	link, err := a.store.CreateBulkIntakeLink(r.Context(), merchantID, memberID, label, "", "", ttl, maxSubmissions)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			http.Redirect(w, r, "/merchant/records/intake-links?error=An+intake+link+with+that+title+already+exists", http.StatusSeeOther)
			return
		}
		http.Error(w, "could not create link", http.StatusInternalServerError)
		return
	}
	base := a.intakePublicBaseURL(r)
	createdURL := base + intakePublicLinkPath(merchant.Slug, link.PublicSlug)
	a.audit(r, "merchant.records.intake_link_created", "bulk_intake_link", link.ID.String(), map[string]any{
		"label":      label,
		"expires_at": link.ExpiresAt.UTC().Format(time.RFC3339),
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "intake_created_url",
		Value:    base64.RawURLEncoding.EncodeToString([]byte(createdURL)),
		Path:     "/merchant/records/intake-links",
		MaxAge:   60,
		HttpOnly: true,
		Secure:   a.cfg.Environment == "production",
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/merchant/records/intake-links?created=1", http.StatusSeeOther)
}

// merchantIntakeLinkRevoke disables an active link.
func (a *App) merchantIntakeLinkRevoke(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	memberID := merchantMemberIDFromContext(r.Context())
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid link", http.StatusBadRequest)
		return
	}
	if err := a.store.RevokeBulkIntakeLink(r.Context(), merchantID, id, memberID); err != nil {
		if errors.Is(err, store.ErrIntakeLinkNotActive) {
			http.Redirect(w, r, "/merchant/records/intake-links?error=Link+is+no+longer+active", http.StatusSeeOther)
			return
		}
		http.Error(w, "could not revoke link", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.intake_link_revoked", "bulk_intake_link", id.String(), nil)
	http.Redirect(w, r, "/merchant/records/intake-links?revoked=1", http.StatusSeeOther)
}

// merchantIntakeSubmissions lists the staging queue.
func (a *App) merchantIntakeSubmissions(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	linkID := uuid.Nil
	if raw := strings.TrimSpace(r.URL.Query().Get("link")); raw != "" {
		if parsed, err := uuid.Parse(raw); err == nil {
			linkID = parsed
		}
	}
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	if page < 1 {
		page = 1
	}
	const pageSize = 100
	subs, err := a.store.ListBulkIntakeSubmissions(r.Context(), merchantID, status, linkID, pageSize, (page-1)*pageSize)
	if err != nil {
		http.Error(w, "intake submissions unavailable", http.StatusInternalServerError)
		return
	}
	links, _ := a.store.ListBulkIntakeLinks(r.Context(), merchantID, 100)
	linkLabels := map[uuid.UUID]string{}
	for _, l := range links {
		linkLabels[l.ID] = l.Label
	}
	for i := range subs {
		if subs[i].LinkID != nil {
			subs[i].LinkLabel = linkLabels[*subs[i].LinkID]
		}
	}
	a.renderMerchant(w, "merchant_intake_review.html", r, "Intake submissions", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Submissions":      subs,
		"StatusFilter":     status,
		"LinkFilter":       linkID.String(),
		"ExportURL":        intakeSubmissionsExportURL(status, linkID),
		"Links":            links,
		"Promoted":         r.URL.Query().Get("promoted") == "1",
		"Rejected":         r.URL.Query().Get("rejected") == "1",
		"Archived":         r.URL.Query().Get("archived") == "1",
		"Error":            r.URL.Query().Get("error"),
	})
}

// merchantIntakeSubmissionDetail shows one staged submission for review.
func (a *App) merchantIntakeSubmissionDetail(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid submission", http.StatusBadRequest)
		return
	}
	sub, err := a.store.BulkIntakeSubmissionByID(r.Context(), merchantID, id)
	if errors.Is(err, store.ErrIntakeSubmissionNotFound) {
		http.Error(w, "submission not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "submission unavailable", http.StatusInternalServerError)
		return
	}
	banks, err := a.store.SearchBanks(r.Context(), "", 100)
	if err != nil {
		http.Error(w, "bank directory unavailable", http.StatusInternalServerError)
		return
	}
	a.renderMerchant(w, "merchant_intake_review.html", r, "Review submission", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Submission":       sub,
		"Banks":            banks,
		"Promoted":         r.URL.Query().Get("promoted") == "1",
		"Rejected":         r.URL.Query().Get("rejected") == "1",
		"Error":            r.URL.Query().Get("error"),
	})
}

// merchantIntakeSubmissionPromote moves a staged submission into center_users.
func (a *App) merchantIntakeSubmissionPromote(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	memberID := merchantMemberIDFromContext(r.Context())
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid submission", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	bankCode := strings.TrimSpace(r.FormValue("bank_code"))
	confirmOverwrite := formBool(r.FormValue("confirm_overwrite"))

	recipient, err := a.store.PromoteBulkIntakeSubmission(r.Context(), merchantID, id, memberID, note, bankCode, confirmOverwrite)
	if errors.Is(err, store.ErrIntakeSubmissionNotFound) {
		http.Error(w, "submission not found", http.StatusNotFound)
		return
	}
	if errors.Is(err, store.ErrIntakeSubmissionClosed) {
		http.Error(w, "submission already reviewed", http.StatusConflict)
		return
	}
	if errors.Is(err, store.ErrIntakeDuplicateNeedsConfirm) {
		http.Error(w, "phone number already exists; check confirm overwrite to merge", http.StatusConflict)
		return
	}
	if errors.Is(err, store.ErrIntakeBankRequired) || errors.Is(err, store.ErrIntakeSubmissionInvalid) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		a.logger.ErrorContext(r.Context(), "promote intake submission failed", "error", err)
		http.Error(w, "could not promote submission", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.intake_promoted", "bulk_intake_submission", id.String(), map[string]any{
		"recipient_id": recipient.ID.String(),
		"status":       recipient.VerificationStatus,
	})
	http.Redirect(w, r, "/merchant/records/intake-submissions/"+id.String()+"?promoted=1", http.StatusSeeOther)
}

// merchantIntakeSubmissionReject closes a staged submission without promoting.
func (a *App) merchantIntakeSubmissionReject(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	memberID := merchantMemberIDFromContext(r.Context())
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid submission", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	if err := a.store.RejectBulkIntakeSubmission(r.Context(), merchantID, id, memberID, note); err != nil {
		if errors.Is(err, store.ErrIntakeSubmissionClosed) {
			http.Error(w, "submission already reviewed", http.StatusConflict)
			return
		}
		a.logger.ErrorContext(r.Context(), "reject intake submission failed", "error", err)
		http.Error(w, "could not reject submission", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.intake_rejected", "bulk_intake_submission", id.String(), nil)
	http.Redirect(w, r, "/merchant/records/intake-submissions/"+id.String()+"?rejected=1", http.StatusSeeOther)
}

// merchantIntakeSubmissionArchive removes an open submission from the active queue while retaining its record.
func (a *App) merchantIntakeSubmissionArchive(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	memberID := merchantMemberIDFromContext(r.Context())
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid submission", http.StatusBadRequest)
		return
	}
	if err := a.store.RejectBulkIntakeSubmission(r.Context(), merchantID, id, memberID, "Archived by merchant"); err != nil {
		if errors.Is(err, store.ErrIntakeSubmissionClosed) {
			http.Redirect(w, r, "/merchant/records/intake-submissions?error=Submission+is+already+closed", http.StatusSeeOther)
			return
		}
		a.logger.ErrorContext(r.Context(), "archive intake submission failed", "error", err)
		http.Error(w, "could not archive submission", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.intake_archived", "bulk_intake_submission", id.String(), nil)
	http.Redirect(w, r, "/merchant/records/intake-submissions?archived=1", http.StatusSeeOther)
}

func formBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// intakeGroupChoice is the validated either-listed-or-reported group choice.
type intakeGroupChoice struct {
	GroupID      uuid.UUID
	ReportedName string
	ErrorField   string
	ErrorMessage string
}

// parseIntakeGroupChoice validates one submitted dropdown choice and write-in.
func parseIntakeGroupChoice(selection, reportedName string) intakeGroupChoice {
	selection = strings.TrimSpace(selection)
	reportedName = strings.TrimSpace(reportedName)
	switch selection {
	case "other":
		// Accept the old option value from a form that was already open when
		// this version deployed.
		if reportedName == "" {
			return intakeGroupChoice{ErrorField: "group_name", ErrorMessage: "Enter your Association/Cooperative/Group name."}
		}
		if utf8.RuneCountInString(reportedName) > store.IntakeMaxReportedGroupNameLen {
			return intakeGroupChoice{ErrorField: "group_name", ErrorMessage: "Association/Cooperative/Group name must be 120 characters or fewer."}
		}
		return intakeGroupChoice{ReportedName: reportedName}
	case "":
		if reportedName == "" {
			return intakeGroupChoice{ErrorField: "group_id", ErrorMessage: "Select an existing Association/Cooperative/Group or enter a name."}
		}
		if utf8.RuneCountInString(reportedName) > store.IntakeMaxReportedGroupNameLen {
			return intakeGroupChoice{ErrorField: "group_name", ErrorMessage: "Association/Cooperative/Group name must be 120 characters or fewer."}
		}
		return intakeGroupChoice{ReportedName: reportedName}
	default:
		groupID, err := uuid.Parse(selection)
		if err != nil {
			return intakeGroupChoice{ErrorField: "group_id", ErrorMessage: "Select a valid existing Association/Cooperative/Group."}
		}
		if reportedName != "" {
			return intakeGroupChoice{
				GroupID: groupID, ReportedName: reportedName,
				ErrorField: "group_id", ErrorMessage: "Select an existing Association/Cooperative/Group or leave it blank to enter a name.",
			}
		}
		return intakeGroupChoice{GroupID: groupID}
	}
}

func mustMarshalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}
