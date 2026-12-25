package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/store"
)

const merchantWorkspaceCookieName = "wpd_merchant_workspace"
const merchantWorkspaceStepTTL = 5 * time.Minute
const merchantWorkspaceTicketDomain = "merchant-workspace-ticket:v1:"

// merchantWorkspaceChoice is one signed, selectable workspace on the
// post-password step. Proof binds the choice to the password hash that was
// verified when the ticket was issued, so a credential changed mid-step cannot
// be used through a stale ticket.
type merchantWorkspaceChoice struct {
	MerchantID   string `json:"merchant_id"`
	MerchantName string `json:"merchant_name"`
	AccessKind   string `json:"access_kind"`
	MemberID     string `json:"member_id,omitempty"`
	Role         string `json:"role"`
	Proof        string `json:"proof"`
}

type merchantWorkspaceTicket struct {
	Email      string                    `json:"email"`
	ExpiresAt  int64                     `json:"expires_at"`
	Candidates []merchantWorkspaceChoice `json:"candidates"`
}

// merchantWorkspaceKey derives the ticket signing key from the deployment's
// existing secrets with a domain prefix, avoiding a new environment variable.
func (a *App) merchantWorkspaceKey() []byte {
	sum := sha256.Sum256([]byte(merchantWorkspaceTicketDomain + hex.EncodeToString(a.cfg.DataEncryptionKey) + ":" + hex.EncodeToString(a.totpKey)))
	return sum[:]
}

func (a *App) merchantWorkspaceProof(passwordHash string) string {
	mac := hmac.New(sha256.New, a.merchantWorkspaceKey())
	_, _ = mac.Write([]byte("candidate:" + passwordHash))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (a *App) signMerchantWorkspaceTicket(ticket merchantWorkspaceTicket) (string, error) {
	payload, err := json.Marshal(ticket)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.merchantWorkspaceKey())
	_, _ = mac.Write([]byte(merchantWorkspaceTicketDomain + encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (a *App) verifyMerchantWorkspaceTicket(raw string) (merchantWorkspaceTicket, bool) {
	var ticket merchantWorkspaceTicket
	encoded, signature, ok := strings.Cut(raw, ".")
	if !ok || encoded == "" || signature == "" {
		return ticket, false
	}
	mac := hmac.New(sha256.New, a.merchantWorkspaceKey())
	_, _ = mac.Write([]byte(merchantWorkspaceTicketDomain + encoded))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(signature), []byte(want)) != 1 {
		return ticket, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || json.Unmarshal(payload, &ticket) != nil {
		return merchantWorkspaceTicket{}, false
	}
	if ticket.Email == "" || ticket.ExpiresAt <= time.Now().Unix() ||
		len(ticket.Candidates) == 0 || len(ticket.Candidates) > 50 {
		return merchantWorkspaceTicket{}, false
	}
	return ticket, true
}

func (a *App) setMerchantWorkspaceCookie(w http.ResponseWriter, ticket string) {
	http.SetCookie(w, &http.Cookie{
		Name:     merchantWorkspaceCookieName,
		Value:    ticket,
		Path:     "/merchant",
		HttpOnly: true,
		Secure:   a.cfg.Environment == "production",
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(merchantWorkspaceStepTTL.Seconds()),
	})
}

func (a *App) clearMerchantWorkspaceCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     merchantWorkspaceCookieName,
		Path:     "/merchant",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cfg.Environment == "production",
		SameSite: http.SameSiteStrictMode,
	})
}

func (a *App) workspaceTicketFromRequest(r *http.Request) string {
	if value := strings.TrimSpace(r.FormValue("ticket")); value != "" {
		return value
	}
	if cookie, err := r.Cookie(merchantWorkspaceCookieName); err == nil {
		return cookie.Value
	}
	return ""
}

// merchantWorkspacePage renders the explicit workspace chooser after a password
// has matched more than one owner or staff seat for the same email address.
func (a *App) merchantWorkspacePage(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(merchantWorkspaceCookieName)
	if err != nil {
		http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
		return
	}
	ticket, ok := a.verifyMerchantWorkspaceTicket(cookie.Value)
	if !ok {
		a.clearMerchantWorkspaceCookie(w)
		http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
		return
	}
	a.renderStatus(w, "merchant_workspace.html", map[string]any{
		"AppName": a.cfg.AppName,
		"Email":   ticket.Email,
		"Ticket":  cookie.Value,
		"Choices": ticket.Candidates,
	}, http.StatusOK)
}

// merchantWorkspacePost verifies the signed ticket against the current account
// seats and issues a session for exactly the chosen merchant workspace.
func (a *App) merchantWorkspacePost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	ticket, ok := a.verifyMerchantWorkspaceTicket(a.workspaceTicketFromRequest(r))
	if !ok {
		a.clearMerchantWorkspaceCookie(w)
		http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
		return
	}
	renderInvalid := func(status int, message string) {
		a.renderStatus(w, "merchant_workspace.html", map[string]any{
			"AppName": a.cfg.AppName,
			"Email":   ticket.Email,
			"Ticket":  a.workspaceTicketFromRequest(r),
			"Choices": ticket.Candidates,
			"Error":   message,
		}, status)
	}
	merchantID, err := uuid.Parse(strings.TrimSpace(r.FormValue("merchant_id")))
	if err != nil {
		renderInvalid(http.StatusBadRequest, "Choose one of the workspaces for this account.")
		return
	}
	var selected *merchantWorkspaceChoice
	for i := range ticket.Candidates {
		candidate := &ticket.Candidates[i]
		if candidate.MerchantID == merchantID.String() {
			selected = candidate
			break
		}
	}
	if selected == nil {
		renderInvalid(http.StatusForbidden, "That workspace is not available for this sign-in.")
		return
	}
	accesses, err := a.store.MerchantPortalAccessByEmail(r.Context(), ticket.Email)
	if err != nil {
		a.logger.ErrorContext(r.Context(), "load merchant workspaces", "error", err)
		http.Error(w, "sign-in failed", http.StatusInternalServerError)
		return
	}
	var fresh *store.MerchantPortalAccess
	for i := range accesses {
		access := &accesses[i]
		if access.MerchantID.String() != selected.MerchantID || access.AccessKind != selected.AccessKind {
			continue
		}
		memberID := ""
		if access.MemberID != nil {
			memberID = access.MemberID.String()
		}
		if memberID != selected.MemberID {
			continue
		}
		fresh = access
		break
	}
	if fresh == nil || subtle.ConstantTimeCompare([]byte(a.merchantWorkspaceProof(fresh.PasswordHash)), []byte(selected.Proof)) != 1 {
		renderInvalid(http.StatusForbidden, "That workspace is no longer available for this sign-in.")
		return
	}
	if active, _, err := a.store.MerchantAccess(r.Context(), fresh.MerchantID); err != nil {
		http.Error(w, "sign-in failed", http.StatusInternalServerError)
		return
	} else if !active {
		renderInvalid(http.StatusForbidden, "This merchant account has been disabled. Contact support.")
		return
	}
	a.clearMerchantWorkspaceCookie(w)
	if fresh.AccessKind == "member" {
		if fresh.MemberID == nil {
			http.Error(w, "sign-in failed", http.StatusInternalServerError)
			return
		}
		member, err := a.store.MerchantMemberByID(r.Context(), fresh.MerchantID, *fresh.MemberID)
		if err != nil || member.Status != store.MemberStatusActive {
			a.limiter.fail(clientIP(r))
			a.clearMerchantWorkspaceCookie(w)
			http.Redirect(w, r, "/merchant/login", http.StatusSeeOther)
			return
		}
		a.limiter.success(clientIP(r))
		a.completeMerchantMemberLogin(w, r, member)
		return
	}
	if a.secondFactorRequired(r.Context(), store.MFAScopeMerchant, fresh.MerchantID) {
		a.beginSecondFactor(w, r, store.MFAScopeMerchant, fresh.MerchantID, ticket.Email)
		return
	}
	a.completeMerchantLogin(w, r, fresh.MerchantID)
}

// merchantWorkspaceSelection builds the signed choices for the password-matched
// active workspaces of one email.
func (a *App) merchantWorkspaceSelection(email string, accesses []store.MerchantPortalAccess) (merchantWorkspaceTicket, string, error) {
	choices := make([]merchantWorkspaceChoice, 0, len(accesses))
	for _, access := range accesses {
		choice := merchantWorkspaceChoice{
			MerchantID:   access.MerchantID.String(),
			MerchantName: access.MerchantName,
			AccessKind:   access.AccessKind,
			Role:         access.Role,
			Proof:        a.merchantWorkspaceProof(access.PasswordHash),
		}
		if access.MemberID != nil {
			choice.MemberID = access.MemberID.String()
		}
		choices = append(choices, choice)
	}
	ticket := merchantWorkspaceTicket{
		Email:      email,
		ExpiresAt:  time.Now().Add(merchantWorkspaceStepTTL).Unix(),
		Candidates: choices,
	}
	signed, err := a.signMerchantWorkspaceTicket(ticket)
	if err != nil {
		return merchantWorkspaceTicket{}, "", fmt.Errorf("sign merchant workspace ticket: %w", err)
	}
	return ticket, signed, nil
}
