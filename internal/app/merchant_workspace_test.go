package app

import (
	"context"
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
	"golang.org/x/crypto/bcrypt"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/ratelimit"
	"whatsapp-payment-demo/internal/store"
)

// TestMerchantWorkspaceSelectionIsolatesIntakeLinks reproduces the reported
// collision: one email owns a bulk merchant and is also active staff on another
// merchant, while a second email owns a different bulk merchant. Sign-in must
// bind each session to the explicitly chosen workspace, keeping intake links,
// public link titles, and the visible workspace name isolated.
func TestMerchantWorkspaceSelectionIsolatesIntakeLinks(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set TEST_DATABASE_URL to run the workspace selection test against PostgreSQL")
	}
	ctx := context.Background()
	repository, err := store.Open(ctx, bulkTestDBURL(t, base))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repository.Seed(ctx); err != nil {
		t.Fatal(err)
	}

	const sharedPassword = "workspace-shared-pass"
	createMerchant := func(name, slug, ownerEmail string) store.Merchant {
		t.Helper()
		merchant, _, err := repository.CreateMerchantDirect(ctx, store.CreateMerchantDirectParams{
			Name:                name,
			Slug:                slug,
			Category:            "Bulk",
			Active:              true,
			OwnerEmail:          ownerEmail,
			OwnerPassword:       sharedPassword,
			SendResetToken:      false,
			BulkPaymentsEnabled: true,
		})
		if err != nil {
			t.Fatalf("create merchant %s: %v", name, err)
		}
		return merchant
	}
	alpha := createMerchant("Alpha Bulk", "ws-alpha-bulk", "alpha@example.test")
	beta := createMerchant("Beta Bulk", "ws-beta-bulk", "beta@example.test")
	gamma := createMerchant("Gamma Staff", "ws-gamma-staff", "gamma-owner@example.test")

	hash, err := bcrypt.GenerateFromPassword([]byte(sharedPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	member, err := repository.CreateMerchantMember(ctx, gamma.ID, "alpha@example.test",
		store.MerchantRoleRecords, "", time.Now().Add(time.Hour), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ActivateMerchantMember(ctx, member.ID, string(hash)); err != nil {
		t.Fatal(err)
	}

	createLink := func(merchantID uuid.UUID, label string) (store.BulkIntakeLink, string) {
		t.Helper()
		token, err := randomToken(32)
		if err != nil {
			t.Fatal(err)
		}
		link, err := repository.CreateBulkIntakeLink(ctx, merchantID, uuid.Nil,
			label+"-"+uuid.NewString()[:8], store.HashBulkIntakeToken(token), token[:8], time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		return link, token
	}
	linkAlpha, tokenAlpha := createLink(alpha.ID, "alpha-intake")
	linkBeta, tokenBeta := createLink(beta.ID, "beta-intake")
	linkGamma, _ := createLink(gamma.ID, "gamma-intake")

	a := &App{
		cfg: config.Config{
			AppName: "Test", BaseURL: "https://example.test", Environment: "test",
			DataEncryptionKey:        []byte("workspace-test-encryption-key"),
			RateLimitPublicPerMinute: 6000,
		},
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		store:       repository,
		templates:   bulkMerchantTemplates(t),
		limiter:     newLoginLimiter(),
		rateLimiter: ratelimit.NewMemory(),
	}
	server := httptest.NewServer(a.routes())
	t.Cleanup(server.Close)

	newClient := func() *http.Client {
		t.Helper()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	post := func(client *http.Client, path string, values url.Values) (*http.Response, string) {
		t.Helper()
		resp, err := client.PostForm(server.URL+path, values)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(body)
	}
	get := func(client *http.Client, path string) (int, string) {
		t.Helper()
		resp, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	workspaceCookie := func(resp *http.Response) string {
		t.Helper()
		for _, cookie := range resp.Cookies() {
			if cookie.Name == merchantWorkspaceCookieName {
				return cookie.Value
			}
		}
		t.Fatal("missing signed workspace ticket cookie")
		return ""
	}
	loginInto := func(email, merchantID string) *http.Client {
		t.Helper()
		client := newClient()
		resp, body := post(client, "/merchant/login", url.Values{"email": {email}, "password": {sharedPassword}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("login status = %d, want 303 (%s)", resp.StatusCode, body)
		}
		if resp.Header.Get("Location") != "/merchant/login/workspace" {
			t.Fatalf("login redirect = %q, want /merchant/login/workspace", resp.Header.Get("Location"))
		}
		ticket := workspaceCookie(resp)
		pageStatus, pageBody := get(client, "/merchant/login/workspace")
		if pageStatus != http.StatusOK || !strings.Contains(pageBody, alpha.Name) || !strings.Contains(pageBody, gamma.Name) {
			t.Fatalf("chooser must list both workspaces: status=%d", pageStatus)
		}
		resp, body = post(client, "/merchant/login/workspace", url.Values{
			"ticket": {ticket}, "merchant_id": {merchantID},
		})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("workspace choice status = %d, want 303 (%s)", resp.StatusCode, body)
		}
		return client
	}

	// The single-workspace owner goes straight to their own console.
	betaClient := newClient()
	resp, body := post(betaClient, "/merchant/login", url.Values{"email": {"beta@example.test"}, "password": {sharedPassword}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/merchant/payables" {
		t.Fatalf("beta login = %d %q, want 303 /merchant/payables (%s)", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	status, body := get(betaClient, "/merchant/records/intake-links")
	if status != http.StatusOK || !strings.Contains(body, linkBeta.Label) || strings.Contains(body, linkAlpha.Label) || strings.Contains(body, linkGamma.Label) {
		t.Fatalf("beta saw the wrong intake links: status=%d", status)
	}
	status, body = get(betaClient, "/r/"+tokenBeta)
	if status != http.StatusOK || !strings.Contains(body, beta.Name) || strings.Contains(body, alpha.Name) {
		t.Fatalf("beta public link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(betaClient, "/r/"+beta.Slug+"/"+linkBeta.Label+"/"+linkBeta.ID.String())
	if status != http.StatusOK || !strings.Contains(body, beta.Name) || strings.Contains(body, alpha.Name) {
		t.Fatalf("beta slugged public link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(betaClient, "/r/"+beta.Slug+"/"+linkBeta.PublicSlug)
	if status != http.StatusOK || !strings.Contains(body, beta.Name) || strings.Contains(body, alpha.Name) {
		t.Fatalf("beta open campaign link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(betaClient, "/merchant/records/intake-links")
	if status != http.StatusOK {
		t.Fatalf("beta intake-link management page: status=%d", status)
	}
	csrfMarker := `name="csrf_token" value="`
	csrfStart := strings.Index(body, csrfMarker)
	if csrfStart < 0 {
		t.Fatal("intake-link management page is missing its CSRF token")
	}
	csrfStart += len(csrfMarker)
	csrfEnd := strings.Index(body[csrfStart:], `"`)
	if csrfEnd < 0 {
		t.Fatal("intake-link management page has a malformed CSRF token field")
	}
	csrf := body[csrfStart : csrfStart+csrfEnd]
	createLinkResponse, createLinkBody := post(betaClient, "/merchant/records/intake-links", url.Values{
		"csrf_token": {csrf}, "label": {"Spring Campaign"},
		"ttl_hours": {"24"},
	})
	if createLinkResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("create intake link = %d (%s), want redirect", createLinkResponse.StatusCode, createLinkBody)
	}
	createdLinks, err := repository.ListBulkIntakeLinks(ctx, beta.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var createdLink store.BulkIntakeLink
	for _, candidate := range createdLinks {
		if candidate.Label == "Spring Campaign" {
			createdLink = candidate
			break
		}
	}
	if createdLink.ID == uuid.Nil {
		t.Fatal("merchant link creation did not persist its labeled link")
	}
	if createdLink.MaxSubmissions != 0 {
		t.Fatalf("open campaign default uses = %d, want unlimited (0)", createdLink.MaxSubmissions)
	}
	status, body = get(betaClient, "/merchant/records/intake-links")
	wantPublicURL := "https://example.test" + intakePublicLinkPath(beta.Slug, createdLink.PublicSlug)
	if status != http.StatusOK || !strings.Contains(body, wantPublicURL) || createdLink.TokenPrefix != "" {
		t.Fatalf("created link URL = %q, page status=%d; want slugged ID URL and no token prefix", wantPublicURL, status)
	}
	status, body = get(betaClient, intakePublicLinkPath(beta.Slug, createdLink.PublicSlug))
	if status != http.StatusOK || !strings.Contains(body, beta.Name) {
		t.Fatalf("newly-created open campaign URL did not load: status=%d", status)
	}
	collisionToken, err := randomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	collisionLink, err := repository.CreateBulkIntakeLink(ctx, beta.ID, uuid.Nil,
		"Spring-Campaign", store.HashBulkIntakeToken(collisionToken), collisionToken[:8], time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if collisionLink.PublicSlug == createdLink.PublicSlug {
		t.Fatalf("colliding campaign titles received the same public slug %q", createdLink.PublicSlug)
	}
	status, body = get(betaClient, intakePublicLinkPath(beta.Slug, collisionLink.PublicSlug))
	if status != http.StatusOK || !strings.Contains(body, beta.Name) {
		t.Fatalf("collision-resolved open campaign link failed: status=%d", status)
	}

	// The overlapping email explicitly chooses its owner workspace.
	alphaClient := loginInto("alpha@example.test", alpha.ID.String())
	status, body = get(alphaClient, "/merchant/records/intake-links")
	if status != http.StatusOK || !strings.Contains(body, linkAlpha.Label) || strings.Contains(body, linkBeta.Label) || strings.Contains(body, linkGamma.Label) {
		t.Fatalf("alpha owner workspace leaked another merchant's links: status=%d", status)
	}
	status, body = get(alphaClient, "/r/"+tokenAlpha)
	if status != http.StatusOK || !strings.Contains(body, alpha.Name) || strings.Contains(body, beta.Name) {
		t.Fatalf("alpha public link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(alphaClient, "/r/"+alpha.Slug+"/"+linkAlpha.Label+"/"+linkAlpha.ID.String())
	if status != http.StatusOK || !strings.Contains(body, alpha.Name) || strings.Contains(body, beta.Name) {
		t.Fatalf("alpha slugged public link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(alphaClient, "/r/"+alpha.Slug+"/"+linkAlpha.PublicSlug)
	if status != http.StatusOK || !strings.Contains(body, alpha.Name) || strings.Contains(body, beta.Name) {
		t.Fatalf("alpha open campaign link rendered the wrong merchant title: status=%d", status)
	}
	status, body = get(alphaClient, "/merchant/payables")
	if status != http.StatusOK || !strings.Contains(body, "Workspace:") || !strings.Contains(body, alpha.Name) {
		t.Fatalf("nav must display the active workspace name %q: status=%d", alpha.Name, status)
	}

	// The same email can also choose its staff seat on a different merchant.
	gammaClient := loginInto("alpha@example.test", gamma.ID.String())
	status, body = get(gammaClient, "/merchant/records/intake-links")
	if status != http.StatusOK || !strings.Contains(body, linkGamma.Label) || strings.Contains(body, linkAlpha.Label) || strings.Contains(body, linkBeta.Label) {
		t.Fatalf("gamma staff workspace leaked another merchant's links: status=%d", status)
	}
	status, body = get(gammaClient, "/merchant/records")
	if status != http.StatusOK || !strings.Contains(body, "Workspace:") || !strings.Contains(body, gamma.Name) {
		t.Fatalf("nav must display the staff workspace name %q: status=%d", gamma.Name, status)
	}

	// A tampered ticket or a foreign merchant id must never issue a session.
	loginResp, _ := post(newClient(), "/merchant/login", url.Values{"email": {"alpha@example.test"}, "password": {sharedPassword}})
	ticket := workspaceCookie(loginResp)
	tampered := ticket[:len(ticket)-1] + "A"
	if tampered == ticket {
		tampered = ticket[:len(ticket)-1] + "B"
	}
	forgedClient := newClient()
	resp, _ = post(forgedClient, "/merchant/login/workspace", url.Values{"ticket": {tampered}, "merchant_id": {alpha.ID.String()}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/merchant/login" {
		t.Fatalf("tampered ticket = %d %q, want redirect to login", resp.StatusCode, resp.Header.Get("Location"))
	}
	foreignClient := newClient()
	resp, _ = post(foreignClient, "/merchant/login/workspace", url.Values{"ticket": {ticket}, "merchant_id": {beta.ID.String()}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign workspace selection = %d, want 403", resp.StatusCode)
	}
	status, _ = get(foreignClient, "/merchant/records/intake-links")
	if status != http.StatusSeeOther {
		t.Fatalf("foreign workspace selection issued a session: status=%d", status)
	}
}
