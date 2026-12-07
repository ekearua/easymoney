package app

import "testing"

func TestParseInterswitchVTUServiceIDs(t *testing.T) {
	t.Parallel()
	serviceIDs, err := parseInterswitchVTUServiceIDs("mtn=4444, AIRTEL=1234")
	if err != nil {
		t.Fatal(err)
	}
	if len(serviceIDs) != 2 || serviceIDs["MTN"] != 4444 || serviceIDs["AIRTEL"] != 1234 {
		t.Fatalf("unexpected service mappings: %#v", serviceIDs)
	}
}

func TestParseInterswitchVTUServiceIDsRejectsInvalidMappings(t *testing.T) {
	t.Parallel()
	cases := []string{
		"MTN",
		"UNKNOWN=42",
		"MTN=0",
		"MTN=1,MTN=2",
	}
	for _, value := range cases {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			if _, err := parseInterswitchVTUServiceIDs(value); err == nil {
				t.Fatalf("expected mapping %q to be rejected", value)
			}
		})
	}
}

func TestInterswitchDataPlanCodeUsesStableNetworkAndPaymentCode(t *testing.T) {
	t.Parallel()
	if got := interswitchDataPlanCode("MTN", "4444009"); got != "ISW_MTN_4444009" {
		t.Fatalf("plan code = %q, want ISW_MTN_4444009", got)
	}
}

func TestParseInterswitchCatalogAmountRequiresExplicitUnit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		unit string
		want int64
		fail bool
	}{
		{name: "minor", raw: "90000", unit: "minor", want: 90000},
		{name: "major", raw: "900.5", unit: "major", want: 90050},
		{name: "unknown unit", raw: "900", fail: true},
		{name: "major precision overflow", raw: "900.001", unit: "major", fail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseInterswitchCatalogAmount(tc.raw, tc.unit)
			if tc.fail {
				if err == nil {
					t.Fatal("expected amount to be rejected")
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("amount = %d, err=%v; want %d", got, err, tc.want)
			}
		})
	}
}
