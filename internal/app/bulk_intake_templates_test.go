package app

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/store"
)

func TestPublicIntakeTemplateAllowsReportedGroupWithoutConfiguredGroups(t *testing.T) {
	group := store.RecipientGroup{ID: uuid.New(), Title: "Ward 4"}
	for _, tc := range []struct {
		name   string
		groups []store.RecipientGroup
		want   string
	}{
		{name: "with groups", groups: []store.RecipientGroup{group}, want: group.ID.String()},
		{name: "without groups", want: `name="group_name"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]any{
				"Title": "Association/Cooperative/Group details", "AppName": "Test", "ActionURL": "/r/token",
				"MerchantName": "Test Merchant",
				"Values":       map[string]string{}, "Errors": map[string]string{},
				"Banks": []store.Bank{}, "Groups": tc.groups,
				"States": []string{}, "LGAsByState": map[string][]string{},
				"LGAsByStateJSON": template.JS("{}"), "FormStarted": int64(1), "FormSig": "signature",
			}
			var output bytes.Buffer
			if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "bulk_intake_form.html", data); err != nil {
				t.Fatalf("render public intake template: %v", err)
			}
			body := output.String()
			if !strings.Contains(body, tc.want) {
				t.Fatalf("rendered form missing %q", tc.want)
			}
			for _, required := range []string{
				`name="group_id"`, `name="group_name"`,
				`class="public-head public-intake-head"`, `class="public-intake-head-row"`,
				`/static/brand/faya-by-xego-logo.svg`, `<h1 class="public-title">Test Merchant</h1>`,
				"Enter the details exactly as they appear on your ID and bank records. Complete every required field.",
				"Enter an Association/Cooperative/Group name if it's not listed", "intake-group-name-field",
			} {
				if !strings.Contains(body, required) {
					t.Fatalf("rendered form missing %q", required)
				}
			}
			if strings.Contains(body, "isn't listed") || strings.Contains(body, `value="other"`) {
				t.Fatal("public intake form still has a separate not-listed dropdown option")
			}
			if strings.Contains(strings.ToLower(body), "recipient") {
				t.Fatal("public intake form still uses the word recipient")
			}
			if len(tc.groups) > 0 && !strings.Contains(body, "Association/Cooperative/Group") {
				t.Fatal("configured association selector label is missing")
			}
		})
	}
}

func TestParseIntakeGroupChoiceValidatesListedAndReportedNames(t *testing.T) {
	listedID := uuid.New()
	for _, tc := range []struct {
		name             string
		selection        string
		reportedName     string
		wantGroupID      uuid.UUID
		wantReportedName string
		wantErrorField   string
	}{
		{name: "requires a group source", wantErrorField: "group_id"},
		{name: "accepts write-in with empty selection", reportedName: "  Community Union  ", wantReportedName: "Community Union"},
		{name: "accepts legacy not-listed value", selection: "other", reportedName: "Community Union", wantReportedName: "Community Union"},
		{name: "rejects long reported name", reportedName: strings.Repeat("界", store.IntakeMaxReportedGroupNameLen+1), wantErrorField: "group_name"},
		{name: "accepts listed group", selection: listedID.String(), wantGroupID: listedID},
		{name: "rejects malformed group id", selection: "not-a-uuid", wantErrorField: "group_id"},
		{name: "rejects both choices", selection: listedID.String(), reportedName: "Community Union", wantGroupID: listedID, wantReportedName: "Community Union", wantErrorField: "group_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseIntakeGroupChoice(tc.selection, tc.reportedName)
			if got.GroupID != tc.wantGroupID || got.ReportedName != tc.wantReportedName || got.ErrorField != tc.wantErrorField {
				t.Fatalf("parseIntakeGroupChoice() = %+v, want group=%s reported=%q errorField=%q", got, tc.wantGroupID, tc.wantReportedName, tc.wantErrorField)
			}
			if tc.wantErrorField == "" && got.ErrorMessage != "" {
				t.Fatalf("valid choice returned error %q", got.ErrorMessage)
			}
			if tc.wantErrorField != "" && got.ErrorMessage == "" {
				t.Fatal("invalid choice did not return a user-facing error")
			}
		})
	}
}

func TestMerchantIntakeReviewDisplaysCreatedGroupName(t *testing.T) {
	submission := store.BulkIntakeSubmission{
		ID: uuid.New(), GroupTitle: "Community Union",
		CleaningStatus: store.IntakeStatusNeedsReview, CreatedAt: time.Now(),
	}
	data := map[string]any{
		"Title": "Review submission", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/intake-submissions/" + submission.ID.String(),
		"Submission": submission, "Banks": []store.Bank{},
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_intake_review.html", data); err != nil {
		t.Fatalf("render intake review: %v", err)
	}
	body := output.String()
	for _, want := range []string{"Association/Cooperative/Group", "Community Union", store.IntakeStatusNeedsReview} {
		if !strings.Contains(body, want) {
			t.Errorf("intake review missing %q", want)
		}
	}
	submission.CleaningStatus = store.IntakeStatusPromoted
	data["Submission"] = submission
	output.Reset()
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_intake_review.html", data); err != nil {
		t.Fatalf("render promoted intake review: %v", err)
	}
	body = output.String()
	if !strings.Contains(body, "remains unverified until the records team verifies it") {
		t.Fatal("promoted intake did not explain that verification is still required")
	}
	if strings.Contains(body, "/promote") || strings.Contains(body, "/reject") {
		t.Fatal("closed intake submission still exposes review actions")
	}
}

func TestMerchantRecipientGroupsTemplateOffersRemovalOnlyForUnownedGroups(t *testing.T) {
	group := store.RecipientGroup{ID: uuid.New(), Title: "Ward 4", LeaderName: "Ada"}
	unownedGroup := store.RecipientGroup{ID: uuid.New(), Title: "Ward 5"}
	invite := store.GroupLeaderInvite{ID: uuid.New(), Label: "Ward 4 leader", ExpiresAt: time.Now().Add(time.Hour)}
	data := map[string]any{
		"Title": "Association/Cooperative/Group leaders", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/groups",
		"Groups": []store.RecipientGroup{group, unownedGroup}, "Invites": []store.GroupLeaderInvite{invite},
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_recipient_groups.html", data); err != nil {
		t.Fatalf("render group leaders page: %v", err)
	}
	body := output.String()
	for _, want := range []string{group.Title, group.LeaderName, unownedGroup.Title, invite.Label, "Association/Cooperative/Group leaders", "/merchant/records/groups/invites", "/merchant/records/groups/" + unownedGroup.ID.String() + "/delete"} {
		if !strings.Contains(body, want) {
			t.Errorf("group leaders page missing %q", want)
		}
	}
	for _, unwanted := range []string{"/rename", "/" + group.ID.String() + "/delete", `action="/merchant/records/groups"`, ">Group leaders<", "recipient intake forms"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("group leaders page must not offer group mutation %q", unwanted)
		}
	}
}

func TestMerchantIntakeReviewTemplateOffersArchiveForOpenSubmissions(t *testing.T) {
	submission := store.BulkIntakeSubmission{
		ID: uuid.New(), PhoneE164: "+2348012345678", CleaningStatus: store.IntakeStatusNeedsReview,
		CreatedAt: time.Now(),
	}
	data := map[string]any{
		"Title": "Intake submissions", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/intake-submissions",
		"Submissions": []store.BulkIntakeSubmission{submission}, "Links": []store.BulkIntakeLink{},
		"ExportURL": "/merchant/records/intake-submissions/export",
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_intake_review.html", data); err != nil {
		t.Fatalf("render intake submissions: %v", err)
	}
	body := output.String()
	for _, want := range []string{"Archiving removes an open submission", "/merchant/records/intake-submissions/" + submission.ID.String() + "/archive", "Archive", `name="csrf_token"`} {
		if !strings.Contains(body, want) {
			t.Errorf("intake submissions page missing %q", want)
		}
	}
}
