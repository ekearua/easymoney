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

func TestPublicIntakeTemplateRequiresConfiguredGroup(t *testing.T) {
	group := store.RecipientGroup{ID: uuid.New(), Title: "Ward 4"}
	for _, tc := range []struct {
		name     string
		groups   []store.RecipientGroup
		want     string
		dontWant string
	}{
		{name: "with groups", groups: []store.RecipientGroup{group}, want: `name="group_id"`, dontWant: "not ready yet"},
		{name: "without groups", want: "not ready yet", dontWant: `name="group_id"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := map[string]any{
				"Title": "Recipient details", "AppName": "Test", "ActionURL": "/r/token",
				"Values": map[string]string{}, "Errors": map[string]string{},
				"Banks": []store.Bank{}, "Groups": tc.groups, "HasGroups": len(tc.groups) > 0,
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
			if strings.Contains(body, tc.dontWant) {
				t.Fatalf("rendered form unexpectedly contains %q", tc.dontWant)
			}
			if len(tc.groups) > 0 && !strings.Contains(body, group.ID.String()) {
				t.Fatal("group option id is not present")
			}
		})
	}
}

func TestMerchantRecipientGroupsTemplateRendersInvitesOnly(t *testing.T) {
	group := store.RecipientGroup{ID: uuid.New(), Title: "Ward 4", LeaderName: "Ada"}
	invite := store.GroupLeaderInvite{ID: uuid.New(), Label: "Ward 4 leader", ExpiresAt: time.Now().Add(time.Hour)}
	data := map[string]any{
		"Title": "Group leaders", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/groups",
		"Groups": []store.RecipientGroup{group}, "Invites": []store.GroupLeaderInvite{invite},
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_recipient_groups.html", data); err != nil {
		t.Fatalf("render group leaders page: %v", err)
	}
	body := output.String()
	for _, want := range []string{group.Title, group.LeaderName, invite.Label, "/merchant/records/groups/invites"} {
		if !strings.Contains(body, want) {
			t.Errorf("group leaders page missing %q", want)
		}
	}
	for _, unwanted := range []string{"/rename", "/delete", `action="/merchant/records/groups"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("group leaders page must not offer group mutation %q", unwanted)
		}
	}
}
