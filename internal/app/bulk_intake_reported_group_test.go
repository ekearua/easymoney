package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/ratelimit"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

func TestPublicIntakeWriteInCreatesGroupAndAcceptsCleanRecipient(t *testing.T) {
	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	repository, err := store.Open(ctx, bulkTestDBURL(t, baseURL))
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
	merchant, err := repository.MerchantBySlug(ctx, "lagos-lunchbox")
	if err != nil {
		t.Fatal(err)
	}

	link, err := repository.CreateBulkIntakeLink(ctx, merchant.ID, uuid.Nil, "reported group", "", "", time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		AppName: "Xego", BaseURL: "https://xego.test", Environment: "test",
		RateLimitPublicPerMinute: 6000,
	}
	a := &App{
		cfg: cfg, logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		store: repository, templates: bulkMerchantTemplates(t), rateLimiter: ratelimit.NewMemory(),
	}
	server := httptest.NewServer(a.routes())
	t.Cleanup(server.Close)
	client := server.Client()

	formPath := "/r/" + merchant.Slug + "/" + link.PublicSlug
	formPage, err := client.Get(server.URL + formPath)
	if err != nil {
		t.Fatal(err)
	}
	formPageBody := readResponseBody(t, formPage)
	if formPage.StatusCode != http.StatusOK ||
		!strings.Contains(formPageBody, `name="group_name"`) ||
		!strings.Contains(formPageBody, "Enter an Association/Cooperative/Group name if it's not listed") ||
		strings.Contains(formPageBody, `value="other"`) {
		t.Fatalf("write-in field missing or obsolete dropdown option present: status=%d body=%s", formPage.StatusCode, formPageBody)
	}

	banks, err := repository.SearchBanks(ctx, "", 1)
	if err != nil || len(banks) == 0 {
		t.Fatalf("seeded bank directory unavailable: banks=%v err=%v", banks, err)
	}
	state := service.NigeriaStates[0]
	lgas := service.NigeriaLGAsByState[state]
	if len(lgas) == 0 {
		t.Fatalf("no seeded LGA for state %q", state)
	}
	form := url.Values{
		"group_id": {""}, "name": {"Jane Example"},
		"phone": {"+2348012345680"}, "bvn": {"12345678901"}, "nin": {"12345678902"},
		"vin": {"ABCDEFGH123456789"}, "account_number": {"1234567890"},
		"bank_name": {banks[0].Name}, "account_name": {"Jane Example"},
		"state": {state}, "lga": {lgas[0]}, "ward": {"Ward 4"},
		"polling_unit": {"Polling Unit 1"}, "consent": {"1"},
	}
	post := func(formPath string, values url.Values) (*http.Response, string) {
		t.Helper()
		resp, err := client.PostForm(server.URL+formPath, values)
		if err != nil {
			t.Fatal(err)
		}
		return resp, readResponseBody(t, resp)
	}

	missingNameForm := cloneValues(form)
	missingName, missingNameBody := post(formPath, missingNameForm)
	if missingName.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(missingNameBody, "Select an existing Association/Cooperative/Group or enter a name.") {
		t.Fatalf("missing write-in name: status=%d body=%s", missingName.StatusCode, missingNameBody)
	}
	stillActive, active, err := repository.BulkIntakeLinkByID(ctx, link.ID)
	if err != nil || !active || stillActive.SubmissionCount != 0 {
		t.Fatalf("invalid write-in consumed link: link=%+v active=%v err=%v", stillActive, active, err)
	}
	groupsAfterInvalidName, err := repository.ListRecipientGroups(ctx, merchant.ID)
	if err != nil || len(groupsAfterInvalidName) != 0 {
		t.Fatalf("invalid write-in created a group: groups=%+v err=%v", groupsAfterInvalidName, err)
	}

	form.Set("group_name", " Community Union ")
	accepted, acceptedBody := post(formPath, form)
	if accepted.StatusCode != http.StatusOK || !strings.Contains(acceptedBody, "Please re-enter your VIN") {
		t.Fatalf("valid write-in submission should ask for VIN confirmation: status=%d body=%s", accepted.StatusCode, acceptedBody)
	}
	pendingID := extractHiddenValue(t, acceptedBody, "pending_id")
	confirmForm := url.Values{"pending_id": {pendingID}, "vin_confirm": {"ABCDEFGH 1234 56789"}, "form_started": {"1"}, "form_sig": {"x"}}
	confirmed, confirmedBody := post(formPath+"/confirm-vin", confirmForm)
	if confirmed.StatusCode != http.StatusOK || !strings.Contains(confirmedBody, "Details received") {
		t.Fatalf("valid VIN confirmation: status=%d body=%s", confirmed.StatusCode, confirmedBody)
	}

	submissions, err := repository.ListBulkIntakeSubmissions(ctx, merchant.ID, "", link.ID, 10, 0)
	if err != nil || len(submissions) != 1 {
		t.Fatalf("staged write-in submissions=%d err=%v", len(submissions), err)
	}
	submission := submissions[0]
	if submission.GroupID == nil || submission.GroupTitle != "Community Union" || submission.ReportedGroupName != "Community Union" ||
		submission.CleaningStatus != store.IntakeStatusPromoted || submission.PromotedRecipient == nil {
		t.Fatalf("clean write-in was not accepted into its new group: %+v", submission)
	}
	recipient, err := repository.BulkRecipientByID(ctx, merchant.ID, *submission.PromotedRecipient)
	if err != nil {
		t.Fatal(err)
	}
	if recipient.GroupID == nil || *recipient.GroupID != *submission.GroupID || recipient.VerificationStatus != store.RecipientUnverified {
		t.Fatalf("promoted recipient is not assigned to the group and awaiting verification: %+v", recipient)
	}
	groups, err := repository.ListRecipientGroups(ctx, merchant.ID)
	if err != nil || len(groups) != 1 || groups[0].ID != *submission.GroupID || groups[0].Title != "Community Union" {
		t.Fatalf("public write-in group was not added to the dropdown source: groups=%+v err=%v", groups, err)
	}

	nextToken, err := randomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	nextLink, err := repository.CreateBulkIntakeLink(ctx, merchant.ID, uuid.Nil, "next intake", store.HashBulkIntakeToken(nextToken), "next", time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy capability URLs stay usable for links distributed before the
	// readable slug-and-ID format was introduced.
	nextFormPath := "/r/" + nextToken
	nextForm, err := client.Get(server.URL + nextFormPath)
	if err != nil {
		t.Fatal(err)
	}
	nextFormBody := readResponseBody(t, nextForm)
	if nextForm.StatusCode != http.StatusOK || !strings.Contains(nextFormBody, "Community Union") {
		t.Fatalf("new group missing from next intake dropdown: status=%d body=%s", nextForm.StatusCode, nextFormBody)
	}

	issueForm := cloneValues(form)
	issueForm.Set("group_name", "Community Union Two")
	issueForm.Set("phone", "+2348012345682")
	issueForm.Set("nin", "12345678903")
	issueForm.Set("vin", "ZZZZZZZZ123456789")
	issueForm.Set("account_number", "1234567891")
	issue, issueBody := post(nextFormPath, issueForm)
	if issue.StatusCode != http.StatusOK || !strings.Contains(issueBody, "Please re-enter your VIN") {
		t.Fatalf("issue-bearing intake submission should ask for VIN confirmation: status=%d body=%s", issue.StatusCode, issueBody)
	}
	issuePendingID := extractHiddenValue(t, issueBody, "pending_id")
	issueConfirmForm := url.Values{"pending_id": {issuePendingID}, "vin_confirm": {"ZZZZ ZZZZ 1234 56789"}, "form_started": {"1"}, "form_sig": {"x"}}
	issueConfirmed, issueConfirmedBody := post(nextFormPath+"/confirm-vin", issueConfirmForm)
	if issueConfirmed.StatusCode != http.StatusOK || !strings.Contains(issueConfirmedBody, "Details received") {
		t.Fatalf("issue-bearing VIN confirmation: status=%d body=%s", issueConfirmed.StatusCode, issueConfirmedBody)
	}
	issueSubmissions, err := repository.ListBulkIntakeSubmissions(ctx, merchant.ID, "", nextLink.ID, 10, 0)
	if err != nil || len(issueSubmissions) != 1 {
		t.Fatalf("issue-bearing submissions=%d err=%v", len(issueSubmissions), err)
	}
	issueSubmission := issueSubmissions[0]
	if issueSubmission.CleaningStatus != store.IntakeStatusNeedsReview || issueSubmission.DuplicateOf == nil ||
		issueSubmission.PromotedRecipient != nil || issueSubmission.GroupID == nil || issueSubmission.GroupTitle != "Community Union Two" {
		t.Fatalf("issue-bearing submission should stay unpromoted for records review: %+v", issueSubmission)
	}
	groups, err = repository.ListRecipientGroups(ctx, merchant.ID)
	if err != nil || len(groups) != 2 {
		t.Fatalf("second write-in did not add its group: groups=%+v err=%v", groups, err)
	}
}

func extractHiddenValue(t *testing.T, body, name string) string {
	t.Helper()
	marker := `name="` + name + `" value="`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("hidden field %q not found in body", name)
	}
	start += len(marker)
	end := strings.Index(body[start:], `"`)
	if end < 0 {
		t.Fatalf("hidden field %q has no closing quote", name)
	}
	return body[start : start+end]
}

func readResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func cloneValues(values url.Values) url.Values {
	cloned := make(url.Values, len(values))
	for key, entries := range values {
		cloned[key] = append([]string(nil), entries...)
	}
	return cloned
}
