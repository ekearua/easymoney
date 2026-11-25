package service

import (
	"testing"

	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

func TestMenuRowsStayWithinWhatsAppLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		rows []ports.InteractiveRow
	}{
		{name: "main menu (complete profile)", rows: mainMenuRows()},
		{name: "main menu (profile incomplete)", rows: menuRowsFor(store.User{}, false)},
		{name: "main menu (active programme enrollment)", rows: menuRowsFor(store.User{}, true)},
		{name: "merchant services", rows: merchantServicesRows()},
		{name: "thrift menu", rows: thriftMenuRows()},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if len(test.rows) > 10 {
				t.Fatalf("%s has %d rows, WhatsApp allows at most 10", test.name, len(test.rows))
			}
		})
	}
}

func TestMenuProfileRowShownOnlyWhenProfileIncomplete(t *testing.T) {
	t.Parallel()
	incomplete := store.User{}
	rows := menuRowsFor(incomplete, false)
	if !containsRowID(t, rows, "menu_profile") {
		t.Fatalf("expected 'Complete profile' row when name/email missing, got %#v", rows)
	}
	if containsRowID(t, rows, "menu_my_details") {
		t.Fatalf("'My details' must yield its slot to 'Complete profile' when the profile is incomplete")
	}

	complete := store.User{DisplayName: "Ada", Email: "ada@example.com"}
	rows = menuRowsFor(complete, false)
	if !containsRowID(t, rows, "menu_my_details") {
		t.Fatalf("expected 'My details' row when the profile is complete, got %#v", rows)
	}
	if containsRowID(t, rows, "menu_profile") {
		t.Fatalf("'Complete profile' must not displace 'My details' for a complete profile")
	}
}

func TestProgrammeFundsMenuRowRequiresActiveEnrollment(t *testing.T) {
	t.Parallel()
	user := store.User{DisplayName: "Ada", Email: "ada@example.com"}

	rows := menuRowsFor(user, false)
	if containsRowID(t, rows, "menu_programs") {
		t.Fatal("programme funds must be hidden when the user has no active enrollment")
	}

	rows = menuRowsFor(user, true)
	if !containsRowID(t, rows, "menu_programs") {
		t.Fatal("programme funds should be available to an actively enrolled user")
	}
	if len(rows) > 10 {
		t.Fatalf("enrolled main menu has %d rows; WhatsApp allows at most 10", len(rows))
	}
}

func containsRowID(t *testing.T, rows []ports.InteractiveRow, id string) bool {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return true
		}
	}
	return false
}

func TestNestedMenuRowsExposeExpectedActions(t *testing.T) {
	t.Parallel()
	assertRowsContain(t, mainMenuRows(), "menu_merchant_services", "menu_thrift_services", "menu_pay_individual", "menu_fund_wallet", "menu_my_details", "menu_help")
	assertRowsContain(t, merchantServicesRows(), "menu_register_merchant", "menu_generate_invoice", "menu_merchant_dashboard", "menu_main")
	assertRowsContain(t, thriftMenuRows(), "menu_become_individual", "menu_create_thrift", "menu_join_thrift", "menu_thrift_dashboard", "menu_main")
}

func assertRowsContain(t *testing.T, rows []ports.InteractiveRow, ids ...string) {
	t.Helper()
	present := map[string]bool{}
	for _, row := range rows {
		present[row.ID] = true
	}
	for _, id := range ids {
		if !present[id] {
			t.Fatalf("expected row %q in %#v", id, rows)
		}
	}
}

// TestMenuRowIDsCoveredByDispatch guards the returning-user double-menu bug.
// The AI classifier (simulated provider) matches every menu_* row id as intent
// "menu" because it does substring matching, so the classifier must be gated
// to free text only and every real row id must be matched by an explicit case
// in handleMenu. A row id leaking to handleMenu's default branch re-sends the
// menu and produces the duplicate "Open menu" a user sees after their session
// has gone idle.
func TestMenuRowIDsCoveredByDispatch(t *testing.T) {
	t.Parallel()
	var all []ports.InteractiveRow
	all = append(all, mainMenuRows()...)
	all = append(all, menuRowsFor(store.User{}, false)...)
	all = append(all, menuRowsFor(store.User{}, true)...)
	all = append(all, merchantServicesRows()...)
	all = append(all, thriftMenuRows()...)

	seen := map[string]bool{}
	for _, row := range all {
		seen[row.ID] = true
	}
	if len(seen) == 0 {
		t.Fatal("no menu rows collected")
	}

	// Every dispatched row id must be one handleMenu switches on. The
	// compact if-chain collates all explicit alternates per case so a row id
	// missing from every case fails loudly instead of silently re-sending
	// the menu.
	for id := range seen {
		if !menuRowCovers(id) {
			t.Errorf("row id %q is missing from handleMenu dispatch; it would fall to default and re-send the menu", id)
		}
	}
}

func TestVisibleMenuLabelsAreRoutableAsText(t *testing.T) {
	t.Parallel()
	rows := append([]ports.InteractiveRow{}, mainMenuRows()...)
	rows = append(rows, menuRowsFor(store.User{}, false)...)
	rows = append(rows, menuRowsFor(store.User{}, true)...)
	rows = append(rows, merchantServicesRows()...)
	rows = append(rows, thriftMenuRows()...)

	for _, row := range rows {
		if intent, _ := serviceSwitchIntent(row.Title); intent == "" {
			t.Errorf("menu label %q does not route when typed", row.Title)
		}
	}
}

// TestInteractiveSelectionsWouldBeMisclassifiedByAI regresses the root cause
// of the double menu: a naive substring classifier (the retired simulated AI)
// matches every menu_* row id as a concrete intent. The interactive gate
// (message.Interactive == "") is what stops these reaching the classifier, so
// this documents that removing it would re-introduce the double menu and
// misrouting of row taps.
func TestInteractiveSelectionsWouldBeMisclassifiedByAI(t *testing.T) {
	t.Parallel()
	sim := stubChatAI{}
	var all []ports.InteractiveRow
	all = append(all, mainMenuRows()...)
	all = append(all, menuRowsFor(store.User{}, true)...)
	all = append(all, merchantServicesRows()...)
	all = append(all, thriftMenuRows()...)
	for _, row := range all {
		intent, err := sim.ClassifyIntent(t.Context(), row.ID, nil)
		if err != nil {
			t.Fatalf("classify %q: %v", row.ID, err)
		}
		if intent.Intent == "none" {
			t.Fatalf("row id %q unexpectedly has no AI intent", row.ID)
		}
	}
}
