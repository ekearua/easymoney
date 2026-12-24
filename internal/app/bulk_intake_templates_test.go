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
		{name: "without groups", want: `value="other"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]any{
				"Title": "Association/Cooperative/Group details", "AppName": "Test", "ActionURL": "/r/token",
				"Values": map[string]string{}, "Errors": map[string]string{},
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
			for _, required := range []string{`name="group_id"`, `name="group_name"`, "My Association/Cooperative/Group isn't listed", "intake-group-name-field"} {
				if !strings.Contains(body, required) {
					t.Fatalf("rendered form missing %q", required)
				}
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
		{name: "requires a selection", wantErrorField: "group_id"},
		{name: "requires a name for not listed", selection: "other", wantErrorField: "group_name"},
		{name: "trims reported name", selection: "other", reportedName: "  Community Union  ", wantReportedName: "Community Union"},
		{name: "rejects long reported name", selection: "other", reportedName: strings.Repeat("界", store.IntakeMaxReportedGroupNameLen+1), wantErrorField: "group_name"},
		{name: "accepts listed group", selection: listedID.String(), wantGroupID: listedID},
		{name: "rejects malformed group id", selection: "not-a-uuid", wantErrorField: "group_id"},
		{name: "rejects both choices", selection: listedID.String(), reportedName: "Community Union", wantGroupID: listedID, wantReportedName: "Community Union", wantErrorField: "group_id"},
		{name: "requires not-listed choice for name", reportedName: "Community Union", wantErrorField: "group_id"},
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

func TestMerchantIntakeReviewDisplaysReportedGroupName(t *testing.T) {
	submission := store.BulkIntakeSubmission{
		ID: uuid.New(), ReportedGroupName: "Community Union",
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
	for _, want := range []string{"Reported Association/Cooperative/Group", "Community Union", "not in merchant list; review before promotion"} {
		if !strings.Contains(body, want) {
			t.Errorf("intake review missing %q", want)
		}
	}
}

func TestMerchantRecipientGroupsTemplateRendersInvitesOnly(t *testing.T) {
	group := store.RecipientGroup{ID: uuid.New(), Title: "Ward 4", LeaderName: "Ada"}
	invite := store.GroupLeaderInvite{ID: uuid.New(), Label: "Ward 4 leader", ExpiresAt: time.Now().Add(time.Hour)}
	data := map[string]any{
		"Title": "Association/Cooperative/Group leaders", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/groups",
		"Groups": []store.RecipientGroup{group}, "Invites": []store.GroupLeaderInvite{invite},
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_recipient_groups.html", data); err != nil {
		t.Fatalf("render group leaders page: %v", err)
	}
	body := output.String()
	for _, want := range []string{group.Title, group.LeaderName, invite.Label, "Association/Cooperative/Group leaders", "/merchant/records/groups/invites"} {
		if !strings.Contains(body, want) {
			t.Errorf("group leaders page missing %q", want)
		}
	}
	for _, unwanted := range []string{"/rename", "/delete", `action="/merchant/records/groups"`, ">Group leaders<", "recipient intake forms"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("group leaders page must not offer group mutation %q", unwanted)
		}
	}
}
