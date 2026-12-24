package app

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"whatsapp-payment-demo/internal/store"
)

func groupLeaderIDFromContext(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(groupLeaderIDContextKey).(uuid.UUID)
	return id
}

func groupLeaderCSRFFromContext(ctx context.Context) string {
	value, _ := ctx.Value(groupLeaderCSRFContextKey).(string)
	return value
}

// validGroupLeaderEmail accepts a complete email address, not a username.
func validGroupLeaderEmail(email string) bool {
	if len(email) < 3 || len(email) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return false
	}
	_, domain, ok := strings.Cut(addr.Address, "@")
	return ok && strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

// groupLeaderRegisterPage renders the invite-gated registration form.
func (a *App) groupLeaderRegisterPage(w http.ResponseWriter, r *http.Request) {
	invite := strings.TrimSpace(r.URL.Query().Get("invite"))
	var errMsg string
	if invite == "" {
		errMsg = "You need a group leader invite link from your merchant to register."
	} else if _, err := a.store.GroupLeaderInviteByToken(r.Context(), invite); err != nil {
		errMsg = "This invite link is invalid, expired, or has already been used. Ask your merchant for a new one."
	}
	a.renderStatus(w, "group_leader_register.html", map[string]any{
		"AppName": a.cfg.AppName,
		"Invite":  invite,
		"Error":   errMsg,
		"Values":  map[string]string{},
	}, http.StatusOK)
}

// groupLeaderRegisterPost validates the form, consumes the invite, creates one
// merchant-scoped group owned by the new leader, and signs them in.
func (a *App) groupLeaderRegisterPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	values := map[string]string{
		"name": r.FormValue("name"), "group_name": r.FormValue("group_name"),
		"email": r.FormValue("email"), "invite": r.FormValue("invite"),
	}
	render := func(msg string, status int) {
		a.limiter.fail(clientIP(r))
		a.renderStatus(w, "group_leader_register.html", map[string]any{
			"AppName": a.cfg.AppName, "Error": msg, "Invite": values["invite"], "Values": values,
		}, status)
	}
	name := strings.TrimSpace(values["name"])
	groupName := strings.TrimSpace(values["group_name"])
	email := strings.TrimSpace(values["email"])
	password := r.FormValue("password")

	switch {
	case strings.TrimSpace(values["invite"]) == "":
		render("You need a group leader invite link from your merchant to register.", http.StatusBadRequest)
		return
	case name == "" || utf8.RuneCountInString(name) > 120:
		render("Enter your name (1 to 120 characters).", http.StatusBadRequest)
		return
	case groupName == "" || utf8.RuneCountInString(groupName) > 120:
		render("Enter a group name (1 to 120 characters).", http.StatusBadRequest)
		return
	case !validGroupLeaderEmail(email):
		render("Enter a valid email address.", http.StatusBadRequest)
		return
	case len(password) < 8 || len(password) > 72:
		render("Choose a password of 8 to 72 characters.", http.StatusBadRequest)
		return
	case password != r.FormValue("confirm_password"):
		render("Passwords do not match.", http.StatusBadRequest)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		http.Error(w, "could not secure password", http.StatusInternalServerError)
		return
	}
	leader, _, err := a.store.RegisterGroupLeader(r.Context(), values["invite"], name, groupName, email, string(hash))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrGroupLeaderInviteInvalid):
			render("This invite link is invalid, expired, or has already been used. Ask your merchant for a new one.", http.StatusBadRequest)
		case errors.Is(err, store.ErrGroupLeaderExists):
			render("An account with that email already exists.", http.StatusConflict)
		case errors.Is(err, store.ErrGroupLeaderGroupExists):
			render("A group with that name already exists for this merchant.", http.StatusConflict)
		default:
			http.Error(w, "could not complete registration", http.StatusInternalServerError)
		}
		return
	}
	a.completeGroupLeaderLogin(w, r, leader.ID)
}

// groupLeaderLoginPage renders the sign-in form for registered leaders.
func (a *App) groupLeaderLoginPage(w http.ResponseWriter, r *http.Request) {
	a.renderStatus(w, "group_leader_login.html", map[string]any{"AppName": a.cfg.AppName}, http.StatusOK)
}

// groupLeaderLoginPost authenticates a leader by email and password.
func (a *App) groupLeaderLoginPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	leader, err := a.store.GroupLeaderByLogin(r.Context(), email)
	if !validGroupLeaderEmail(email) || err != nil || leader.Status != store.GroupLeaderStatusActive ||
		bcrypt.CompareHashAndPassword([]byte(leader.PasswordHash), []byte(password)) != nil {
		a.limiter.fail(clientIP(r))
		a.renderStatus(w, "group_leader_login.html", map[string]any{
			"AppName": a.cfg.AppName, "Error": "Invalid email or password.",
		}, http.StatusUnauthorized)
		return
	}
	a.completeGroupLeaderLogin(w, r, leader.ID)
}

// completeGroupLeaderLogin issues the leader's session cookie and lands on
// their group dashboard.
func (a *App) completeGroupLeaderLogin(w http.ResponseWriter, r *http.Request, leaderID uuid.UUID) {
	ttl := a.cfg.AuthSessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	token, err := randomToken(32)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	csrf, err := randomToken(24)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	if err := a.store.CreateGroupLeaderSession(r.Context(), leaderID, token, csrf, time.Now().Add(ttl)); err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: groupLeaderCookieName, Value: token, Path: "/group-leader", HttpOnly: true,
		Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode,
		MaxAge: int(ttl.Seconds()),
	})
	a.limiter.success(clientIP(r))
	http.Redirect(w, r, "/group-leader", http.StatusSeeOther)
}

// groupLeaderLogout invalidates the session and clears its cookie.
func (a *App) groupLeaderLogout(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != groupLeaderCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(groupLeaderCookieName); err == nil {
		_ = a.store.DeleteGroupLeaderSession(r.Context(), cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: groupLeaderCookieName, Path: "/group-leader", MaxAge: -1, HttpOnly: true,
		Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/group-leader/login", http.StatusSeeOther)
}

// groupLeaderPortalPage shows one leader's group with per-recipient details,
// verification and payment status, and group-level payment totals.
func (a *App) groupLeaderPortalPage(w http.ResponseWriter, r *http.Request) {
	leaderID := groupLeaderIDFromContext(r.Context())
	leader, err := a.store.GroupLeaderByID(r.Context(), leaderID)
	if err != nil {
		http.Redirect(w, r, "/group-leader/login", http.StatusSeeOther)
		return
	}
	data := map[string]any{
		"Leader": leader, "Rows": []store.GroupLeaderRecipient{},
		"Summary": store.GroupLeaderSummary{}, "Page": 1, "HasNext": false,
	}
	if merchant, err := a.store.MerchantByID(r.Context(), leader.MerchantID); err == nil {
		data["MerchantName"] = merchant.Name
	}
	group, err := a.store.GroupLeaderGroup(r.Context(), leaderID)
	if err != nil && !errors.Is(err, store.ErrRecipientGroupNotFound) {
		http.Error(w, "group unavailable", http.StatusInternalServerError)
		return
	}
	if err == nil {
		page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
		if page < 1 {
			page = 1
		}
		const pageSize = 100
		rows, err := a.store.ListGroupLeaderRecipients(r.Context(), group.MerchantID, group.ID, pageSize, (page-1)*pageSize)
		if err != nil {
			http.Error(w, "recipients unavailable", http.StatusInternalServerError)
			return
		}
		summary, err := a.store.GroupLeaderRecipientSummary(r.Context(), group.MerchantID, group.ID)
		if err != nil {
			http.Error(w, "payment summary unavailable", http.StatusInternalServerError)
			return
		}
		data["Group"] = group
		data["Rows"] = rows
		data["Summary"] = summary
		data["Page"] = page
		data["HasNext"] = page*pageSize < summary.Total
	}
	a.renderGroupLeader(w, "group_leader_portal.html", r, "My group", data)
}
