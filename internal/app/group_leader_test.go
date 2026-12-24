package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/ratelimit"
	"whatsapp-payment-demo/internal/store"
)

func TestValidGroupLeaderEmail(t *testing.T) {
	for _, tc := range []struct {
		email string
		want  bool
	}{
		{"leader@example.com", true},
		{"ward4_leader-1", false},
		{"ab@example.com", true},
		{"not an email", false},
		{"a@b", false},
		{strings.Repeat("a", 65), false},
		{"", false},
	} {
		if got := validGroupLeaderEmail(tc.email); got != tc.want {
			t.Errorf("validGroupLeaderEmail(%q) = %v, want %v", tc.email, got, tc.want)
		}
	}
}

func TestGroupLeaderTemplatesRender(t *testing.T) {
	templates := bulkMerchantTemplates(t)

	var reg bytes.Buffer
	if err := templates.ExecuteTemplate(&reg, "group_leader_register.html", map[string]any{
		"AppName": "Xego", "Invite": "token-123", "Error": "Passwords do not match.",
		"Values": map[string]string{"name": "Ada", "group_name": "Ward 4", "email": "ada@example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`name="invite"`, `name="name"`, `name="group_name"`, `type="email"`, `name="email"`, `name="password"`, `name="confirm_password"`, "Passwords do not match.", "Ada", "Ward 4"} {
		if !strings.Contains(reg.String(), want) {
			t.Errorf("register template missing %q", want)
		}
	}

	var login bytes.Buffer
	if err := templates.ExecuteTemplate(&login, "group_leader_login.html", map[string]any{
		"AppName": "Xego", "Error": "Invalid email or password.",
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(login.String(), `action="/group-leader/login"`) || !strings.Contains(login.String(), `name="email"`) || !strings.Contains(login.String(), "Invalid email or password.") {
		t.Errorf("login template missing form or error: %s", login.String())
	}

	var portal bytes.Buffer
	if err := templates.ExecuteTemplate(&portal, "group_leader_portal.html", map[string]any{
		"AppName": "Xego", "Title": "My group", "CSRF": "csrf",
		"Leader":       store.GroupLeader{Name: "Ada", Login: "ada@example.test"},
		"MerchantName": "Merchant",
		"Group":        store.RecipientGroup{Title: "Ward 4"},
		"Summary":      store.GroupLeaderSummary{Total: 2, Verified: 1, Paid: 1, Pending: 1, TotalPaidKobo: 250_000},
		"Rows": []store.GroupLeaderRecipient{
			{DisplayName: "Recipient A", PhoneE164: "+2348012345678", PaymentStatus: "paid", PaidKobo: 250_000},
			{DisplayName: "Recipient B", PhoneE164: "+2348012345679", PaymentStatus: "not_paid"},
		},
		"Page": 1, "HasNext": false,
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Ward 4", "Ada", "Recipient A", "Recipient B", "Payment status", "paid", "not_paid", "/group-leader/logout"} {
		if !strings.Contains(portal.String(), want) {
			t.Errorf("portal template missing %q", want)
		}
	}
}

// TestGroupLeaderPortalFlow walks merchant invite issuance, leader registration,
// scoped recipient/payment views, and leader sign-in/out through the real router.
func TestGroupLeaderPortalFlow(t *testing.T) {
	ctx := context.Background()
	repository, err := store.Open(ctx, bulkTestDBURL(t, os.Getenv("TEST_DATABASE_URL")))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repository.Seed(ctx); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		AppName: "Xego", BaseURL: "https://xego.test", BulkRadiusM: 50,
		Environment: "test", RateLimitPublicPerMinute: 6000,
		AuthSessionTTL: 12 * time.Hour, SessionTTL: 30 * time.Minute,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &App{
		cfg: cfg, logger: logger, store: repository, templates: bulkMerchantTemplates(t),
		rateLimiter: ratelimit.NewMemory(), limiter: newLoginLimiter(),
	}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	merchant, err := repository.MerchantBySlug(ctx, "lagos-lunchbox")
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SetMerchantBulkPayments(ctx, merchant.ID, true); err != nil {
		t.Fatal(err)
	}
	ownerID, err := repository.MerchantOwnerID(ctx, merchant.ID)
	if err != nil {
		t.Fatal(err)
	}
	merchantClient, _, csrf := bulkMerchantClient(t, srv.URL, repository, merchant, ownerID)

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	request := func(client *http.Client, method, path string, form url.Values) *http.Response {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	body := func(resp *http.Response) string {
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	// Merchant-side group creation routes are gone: the old POST path falls
	// through to the /merchant/records/{id} handler, which cannot create a group.
	removed := request(merchantClient, http.MethodPost, "/merchant/records/groups", url.Values{
		"csrf_token": {csrf}, "title": {"Direct group"},
	})
	removed.Body.Close()
	groups, err := repository.ListRecipientGroups(ctx, merchant.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g.Title == "Direct group" {
			t.Fatal("merchant POST /merchant/records/groups still created a group")
		}
	}

	// Invite creation requires CSRF and emits a one-time registration URL.
	badCSRF := request(merchantClient, http.MethodPost, "/merchant/records/groups/invites", url.Values{
		"csrf_token": {"wrong"}, "label": {"Ward 4"},
	})
	if badCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("invite bad CSRF status = %d, want 403", badCSRF.StatusCode)
	}
	badCSRF.Body.Close()

	uniq := uuid.NewString()
	created := request(merchantClient, http.MethodPost, "/merchant/records/groups/invites", url.Values{
		"csrf_token": {csrf}, "label": {"Ward 4"},
	})
	created.Body.Close()
	if created.StatusCode != http.StatusSeeOther || !strings.Contains(created.Header.Get("Location"), "created=1") {
		t.Fatalf("invite create status=%d location=%q", created.StatusCode, created.Header.Get("Location"))
	}
	var inviteURL string
	for _, c := range created.Cookies() {
		if c.Name == "group_leader_invite_url" {
			raw, err := base64.RawURLEncoding.DecodeString(c.Value)
			if err != nil {
				t.Fatal(err)
			}
			inviteURL = string(raw)
		}
	}
	if !strings.Contains(inviteURL, "/group-leader/register?invite=") {
		t.Fatalf("missing one-time invite URL cookie: %q", inviteURL)
	}
	inviteToken := inviteURL[strings.Index(inviteURL, "invite=")+len("invite="):]

	groupsPage := request(merchantClient, http.MethodGet, "/merchant/records/groups", nil)
	groupsBody := body(groupsPage)
	if groupsPage.StatusCode != http.StatusOK || !strings.Contains(groupsBody, inviteToken) {
		t.Fatalf("groups page missing invite URL: status=%d", groupsPage.StatusCode)
	}
	if strings.Contains(groupsBody, "/rename") || strings.Contains(groupsBody, "/delete") {
		t.Fatal("groups page still exposes group mutations")
	}

	// Registration is invite-gated and validates every field.
	noInvite := request(noRedirect, http.MethodGet, "/group-leader/register", nil)
	if msg := body(noInvite); !strings.Contains(msg, "need a group leader invite link") {
		t.Fatalf("register without invite: %s", msg)
	}
	registerPage := request(noRedirect, http.MethodGet, "/group-leader/register?invite="+url.QueryEscape(inviteToken), nil)
	if msg := body(registerPage); !strings.Contains(msg, `name="group_name"`) {
		t.Fatalf("register form missing group_name: %s", msg)
	}
	form := url.Values{
		"invite": {inviteToken}, "name": {"Ada Leader"},
		"group_name": {"Ward 4 " + uniq[:8]}, "email": {"ada-" + uniq[:8] + "@example.test"},
		"password": {"short"}, "confirm_password": {"short"},
	}
	shortPass := request(noRedirect, http.MethodPost, "/group-leader/register", form)
	if msg := body(shortPass); shortPass.StatusCode != http.StatusBadRequest || !strings.Contains(msg, "8 to 72") {
		t.Fatalf("short password: status=%d body=%s", shortPass.StatusCode, msg)
	}
	form.Set("password", "correct-horse-battery")
	form.Set("confirm_password", "mismatch")
	mismatch := request(noRedirect, http.MethodPost, "/group-leader/register", form)
	if msg := body(mismatch); mismatch.StatusCode != http.StatusBadRequest || !strings.Contains(msg, "do not match") {
		t.Fatalf("mismatch: status=%d body=%s", mismatch.StatusCode, msg)
	}
	// A failed attempt must not consume the invite.
	if _, err := repository.GroupLeaderInviteByToken(ctx, inviteToken); err != nil {
		t.Fatalf("failed registration consumed invite: %v", err)
	}

	form.Set("confirm_password", "correct-horse-battery")
	registered := request(noRedirect, http.MethodPost, "/group-leader/register", form)
	registered.Body.Close()
	if registered.StatusCode != http.StatusSeeOther || registered.Header.Get("Location") != "/group-leader" {
		t.Fatalf("register status=%d location=%q", registered.StatusCode, registered.Header.Get("Location"))
	}
	leaderJar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaderClient := &http.Client{Jar: leaderJar, CheckRedirect: noRedirect.CheckRedirect}
	var sessionToken string
	for _, c := range registered.Cookies() {
		if c.Name == groupLeaderCookieName {
			sessionToken = c.Value
			leaderJar.SetCookies(parsed, []*http.Cookie{c})
		}
	}
	if sessionToken == "" {
		t.Fatal("registration did not set leader session cookie")
	}
	leaderID, leaderCSRF, err := repository.ValidateGroupLeaderSession(ctx, sessionToken)
	if err != nil {
		t.Fatal(err)
	}
	leaderGroup, err := repository.GroupLeaderGroup(ctx, leaderID)
	if err != nil || leaderGroup.Title != form.Get("group_name") {
		t.Fatalf("leader group = %+v, %v", leaderGroup, err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, inviteToken); !errors.Is(err, store.ErrGroupLeaderInviteInvalid) {
		t.Fatalf("invite not single-use: %v", err)
	}

	// Seed one recipient in the leader's group and one in another group.
	otherGroup, err := repository.CreateRecipientGroup(ctx, merchant.ID, "Other "+uniq[:8])
	if err != nil {
		t.Fatal(err)
	}
	center, err := repository.CreateMerchantCenter(ctx, merchant.ID, "Center "+uniq[:8], 6.5244, 3.3792, 50)
	if err != nil {
		t.Fatal(err)
	}
	addRecipient := func(name, phone string, groupID uuid.UUID) store.BulkRecipient {
		t.Helper()
		recipient, err := repository.UpsertBulkRecipient(ctx, merchant.ID, store.BulkRecipientInput{
			PhoneE164: phone, DisplayName: name, CenterID: &center.ID, GroupID: &groupID, Source: "manual",
		})
		if err != nil {
			t.Fatal(err)
		}
		return recipient
	}
	leaderRecipient := addRecipient("Ada Paid Recipient", "+23480"+uniq[:10], leaderGroup.ID)
	otherRecipient := addRecipient("Other Group Recipient", "+23481"+uniq[:10], otherGroup.ID)
	batch, err := repository.CreateBulkBatch(ctx, store.NewBulkBatch{
		MerchantID: merchant.ID, CenterID: center.ID, AmountKobo: 250_000, Currency: "NGN", TTLSeconds: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := repository.ListBulkBatchItems(ctx, batch.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.CenterUserID != nil && (*item.CenterUserID == leaderRecipient.ID || *item.CenterUserID == otherRecipient.ID) {
			if err := repository.SetBulkItemStatus(ctx, item.ID, "paid", "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}

	portal := request(leaderClient, http.MethodGet, "/group-leader", nil)
	portalBody := body(portal)
	if portal.StatusCode != http.StatusOK {
		t.Fatalf("portal status = %d: %s", portal.StatusCode, portalBody)
	}
	for _, want := range []string{leaderGroup.Title, "Ada Leader", "Ada Paid Recipient", "paid", "Payment status summary"} {
		if !strings.Contains(portalBody, want) {
			t.Errorf("portal missing %q", want)
		}
	}
	if strings.Contains(portalBody, "Other Group Recipient") {
		t.Fatal("portal leaked recipient from another group")
	}

	// Anonymous access to the leader portal redirects to sign-in.
	anonPortal := request(noRedirect, http.MethodGet, "/group-leader", nil)
	anonPortal.Body.Close()
	if anonPortal.StatusCode != http.StatusSeeOther || anonPortal.Header.Get("Location") != "/group-leader/login" {
		t.Fatalf("anonymous portal status=%d location=%q", anonPortal.StatusCode, anonPortal.Header.Get("Location"))
	}

	// Logout requires CSRF, deletes the session, and blocks further portal reads.
	badLogout := request(leaderClient, http.MethodPost, "/group-leader/logout", url.Values{"csrf_token": {"wrong"}})
	if badLogout.StatusCode != http.StatusForbidden {
		t.Fatalf("logout bad CSRF status = %d, want 403", badLogout.StatusCode)
	}
	badLogout.Body.Close()
	logout := request(leaderClient, http.MethodPost, "/group-leader/logout", url.Values{"csrf_token": {leaderCSRF}})
	logout.Body.Close()
	if logout.StatusCode != http.StatusSeeOther || logout.Header.Get("Location") != "/group-leader/login" {
		t.Fatalf("logout status=%d location=%q", logout.StatusCode, logout.Header.Get("Location"))
	}
	if _, _, err := repository.ValidateGroupLeaderSession(ctx, sessionToken); err == nil {
		t.Fatal("logout left session alive")
	}

	// Sign-in rejects bad passwords and issues a fresh session on success.
	badLogin := request(noRedirect, http.MethodPost, "/group-leader/login", url.Values{
		"email": {form.Get("email")}, "password": {"wrong-password"},
	})
	if msg := body(badLogin); badLogin.StatusCode != http.StatusUnauthorized || !strings.Contains(msg, "Invalid email or password.") {
		t.Fatalf("bad login: status=%d body=%s", badLogin.StatusCode, msg)
	}
	usernameLogin := request(noRedirect, http.MethodPost, "/group-leader/login", url.Values{
		"email": {"ward4_leader"}, "password": {"correct-horse-battery"},
	})
	if msg := body(usernameLogin); usernameLogin.StatusCode != http.StatusUnauthorized || !strings.Contains(msg, "Invalid email or password.") {
		t.Fatalf("username login: status=%d body=%s", usernameLogin.StatusCode, msg)
	}
	goodLogin := request(noRedirect, http.MethodPost, "/group-leader/login", url.Values{
		"email": {form.Get("email")}, "password": {"correct-horse-battery"},
	})
	goodLogin.Body.Close()
	if goodLogin.StatusCode != http.StatusSeeOther || goodLogin.Header.Get("Location") != "/group-leader" {
		t.Fatalf("login status=%d location=%q", goodLogin.StatusCode, goodLogin.Header.Get("Location"))
	}
	var newToken string
	for _, c := range goodLogin.Cookies() {
		if c.Name == groupLeaderCookieName {
			newToken = c.Value
		}
	}
	if newToken == "" || newToken == sessionToken {
		t.Fatal("login did not issue a fresh session")
	}
	leaderJar.SetCookies(parsed, []*http.Cookie{{Name: groupLeaderCookieName, Value: newToken}})
	afterLogin := request(leaderClient, http.MethodGet, "/group-leader", nil)
	afterLogin.Body.Close()
	if afterLogin.StatusCode != http.StatusOK {
		t.Fatalf("portal after login status = %d", afterLogin.StatusCode)
	}
}
