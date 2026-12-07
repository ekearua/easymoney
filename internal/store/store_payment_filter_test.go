package store

import (
	"strings"
	"testing"
)

// paymentFilterClause maps a dashboard tab to a WHERE fragment. The
// "failed" tab deliberately covers every unsuccessful terminal outcome so an
// operator sees abandoned and expired attempts beside literal failures, while
// an unknown or empty filter must stay unfiltered rather than hide every row.
func TestPaymentFilterClause(t *testing.T) {
	t.Parallel()
	cases := []struct {
		filter string
		want   []string
		reject []string
	}{
		{"succeeded", []string{"p.status='succeeded'"}, []string{"abandoned", "expired"}},
		{"pending", []string{"draft", "awaiting_confirmation", "initialized", "pending"}, []string{"succeeded"}},
		{"failed", []string{"failed", "abandoned", "expired"}, []string{"succeeded", "pending"}},
		{"", nil, []string{"WHERE"}},
		{"all", nil, []string{"WHERE"}},
		{"bogus", nil, []string{"WHERE"}},
		{"succeeded' OR 1=1--", nil, []string{"WHERE", "1=1"}},
	}
	for _, c := range cases {
		clause := paymentFilterClause(c.filter)
		for _, want := range c.want {
			if !strings.Contains(clause, want) {
				t.Errorf("paymentFilterClause(%q) = %q, missing %q", c.filter, clause, want)
			}
		}
		for _, reject := range c.reject {
			if strings.Contains(clause, reject) {
				t.Errorf("paymentFilterClause(%q) = %q, must not contain %q", c.filter, clause, reject)
			}
		}
		if len(c.want) == 0 && strings.TrimSpace(clause) != "" {
			t.Errorf("paymentFilterClause(%q) = %q, want empty", c.filter, clause)
		}
	}
}
