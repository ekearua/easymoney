package store

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestNextInterswitchDataReferenceUsesUniqueTwelveDigitValues(t *testing.T) {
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
		if len(reference) != 12 || !strings.HasPrefix(reference, "1453") {
			t.Fatalf("invalid provider reference %q", reference)
		}
		for _, digit := range reference {
			if digit < '0' || digit > '9' {
				t.Fatalf("provider reference is not numeric: %q", reference)
			}
		}
	}
	if first == second {
		t.Fatalf("provider reference sequence repeated %q", first)
	}
	if _, err := repository.NextInterswitchDataReference(ctx, "14A3"); err == nil {
		t.Fatal("expected non-numeric prefix to be rejected")
	}
}
