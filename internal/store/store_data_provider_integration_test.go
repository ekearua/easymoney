package store

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestNextInterswitchDataReferenceUsesUniqueSixteenCharValues(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	repository, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	first, err := repository.NextInterswitchDataReference(ctx, "1453")
	if err != nil {
		t.Fatal(err)
	}
	second, err := repository.NextInterswitchDataReference(ctx, "1453")
	if err != nil {
		t.Fatal(err)
	}
	for _, reference := range []string{first, second} {
		if len(reference) != 16 || !strings.HasPrefix(reference, "1453") {
			t.Fatalf("invalid provider reference %q", reference)
		}
		for _, r := range reference {
			if (r < '0' || r > '9') && (r < 'A' || r > 'Z') {
				t.Fatalf("provider reference is not uppercase alphanumeric: %q", reference)
			}
		}
	}
	if first == second {
		t.Fatalf("provider reference sequence repeated %q", first)
	}
	if _, err := repository.NextInterswitchDataReference(ctx, "14A!"); err == nil {
		t.Fatal("expected invalid prefix to be rejected")
	}
}
