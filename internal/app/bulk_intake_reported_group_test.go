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

func TestPublicIntakeReportedGroupNameIsStagedForReview(t *testing.T) {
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

	token, err := randomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	tokenHash := store.HashBulkIntakeToken(token)
	link, err := repository.CreateBulkIntakeLink(ctx, merchant.ID, uuid.Nil, "reported group", tokenHash, "reported", time.Hour, 1)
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

	formPage, err := client.Get(server.URL + "/r/" + token)
	if err != nil {
		t.Fatal(err)
	}
	formPageBody := readResponseBody(t, formPage)
	if formPage.StatusCode != http.StatusOK || !strings.Contains(formPageBody, `value="other"`) {
		t.Fatalf("write-in choice missing without configured groups: status=%d body=%s", formPage.StatusCode, formPageBody)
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
		"group_id": {"other"}, "name": {"Jane Example"},
		"phone": {"+2348012345680"}, "bvn": {"12345678901"}, "nin": {"12345678902"},
		"vin": {"ABCDEFGH123456789"}, "account_number": {"1234567890"},
		"bank_name": {banks[0].Name}, "account_name": {"Jane Example"},
		"state": {state}, "lga": {lgas[0]}, "ward": {"Ward 4"},
		"polling_unit": {"Polling Unit 1"}, "consent": {"1"},
	}
	post := func(values url.Values) (*http.Response, string) {
		t.Helper()
		resp, err := client.PostForm(server.URL+"/r/"+token, values)
		if err != nil {
			t.Fatal(err)
		}
		return resp, readResponseBody(t, resp)
	}

	missingNameForm := cloneValues(form)
	missingName, missingNameBody := post(missingNameForm)
	if missingName.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(missingNameBody, "Enter your Association/Cooperative/Group name.") {
		t.Fatalf("missing write-in name: status=%d body=%s", missingName.StatusCode, missingNameBody)
	}
	stillActive, active, err := repository.BulkIntakeLinkByTokenHash(ctx, tokenHash)
	if err != nil || !active || stillActive.SubmissionCount != 0 {
		t.Fatalf("invalid write-in consumed link: link=%+v active=%v err=%v", stillActive, active, err)
	}

	form.Set("group_name", " Community Union ")
	accepted, acceptedBody := post(form)
	if accepted.StatusCode != http.StatusOK || !strings.Contains(acceptedBody, "Details received") {
		t.Fatalf("valid write-in submission: status=%d body=%s", accepted.StatusCode, acceptedBody)
	}

	submissions, err := repository.ListBulkIntakeSubmissions(ctx, merchant.ID, "", link.ID, 10, 0)
	if err != nil || len(submissions) != 1 {
		t.Fatalf("staged write-in submissions=%d err=%v", len(submissions), err)
	}
	submission := submissions[0]
	if submission.GroupID != nil || submission.GroupTitle != "" || submission.ReportedGroupName != "Community Union" || submission.CleaningStatus != store.IntakeStatusNeedsReview {
		t.Fatalf("write-in was not preserved as unassigned review data: %+v", submission)
	}
	groups, err := repository.ListRecipientGroups(ctx, merchant.ID)
	if err != nil || len(groups) != 0 {
		t.Fatalf("public write-in unexpectedly created groups: groups=%+v err=%v", groups, err)
	}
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
