package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRecipientGroupsScopePreservationAndIntakeValidation(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	repository, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	merchantA, err := createTestMerchant(ctx, repository, "groups-a-"+uuid.NewString(), "Groups A")
	if err != nil {
		t.Fatal(err)
	}
	merchantB, err := createTestMerchant(ctx, repository, "groups-b-"+uuid.NewString(), "Groups B")
	if err != nil {
		t.Fatal(err)
	}
	groupA, err := repository.CreateRecipientGroup(ctx, merchantA.ID, " Ward 1 ")
	if err != nil {
		t.Fatal(err)
	}
	groupB, err := repository.CreateRecipientGroup(ctx, merchantB.ID, "Ward 1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CreateRecipientGroup(ctx, merchantA.ID, "ward 1"); err == nil {
		t.Fatal("case-insensitive duplicate group title succeeded")
	}

	token := "group-link-" + uuid.NewString()
	tokenHash := HashBulkIntakeToken(token)
	link, err := repository.CreateBulkIntakeLink(ctx, merchantA.ID, uuid.Nil, "group link", tokenHash, "prefix", time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.ConsumeBulkIntakeLink(ctx, tokenHash, BulkIntakeSubmissionInput{
		GroupID: groupB.ID, PhoneE164: "+2348012345678",
	})
	if !errors.Is(err, ErrRecipientGroupInvalid) {
		t.Fatalf("foreign group consume error = %v, want invalid group", err)
	}
	stillActive, ok, err := repository.BulkIntakeLinkByTokenHash(ctx, tokenHash)
	if err != nil || !ok || stillActive.SubmissionCount != 0 || stillActive.ID != link.ID {
		t.Fatalf("invalid group consumed link: link=%+v active=%v err=%v", stillActive, ok, err)
	}

	submission, err := repository.ConsumeBulkIntakeLink(ctx, tokenHash, BulkIntakeSubmissionInput{
		GroupID: groupA.ID, PhoneE164: "+2348012345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	staged, err := repository.BulkIntakeSubmissionByID(ctx, merchantA.ID, submission.ID)
	if err != nil || staged.GroupID == nil || *staged.GroupID != groupA.ID || staged.GroupTitle != groupA.Title {
		t.Fatalf("staged group not preserved: row=%+v err=%v", staged, err)
	}

	recipient, err := repository.UpsertBulkRecipient(ctx, merchantA.ID, BulkRecipientInput{
		PhoneE164: "+2348012345679", GroupID: &groupA.ID, DisplayName: "Recipient",
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := repository.UpsertBulkRecipient(ctx, merchantA.ID, BulkRecipientInput{
		PhoneE164: "+2348012345679", DisplayName: "Edited manually",
	})
	if err != nil || updated.GroupID == nil || *updated.GroupID != groupA.ID || updated.GroupTitle != groupA.Title {
		t.Fatalf("manual edit cleared group: row=%+v err=%v", updated, err)
	}

	if err := repository.DeleteRecipientGroup(ctx, merchantA.ID, groupA.ID); err != nil {
		t.Fatal(err)
	}
	updated, err = repository.BulkRecipientByID(ctx, merchantA.ID, recipient.ID)
	if err != nil || updated.GroupID != nil || updated.GroupTitle != "" {
		t.Fatalf("group deletion did not null recipient reference: row=%+v err=%v", updated, err)
	}
	staged, err = repository.BulkIntakeSubmissionByID(ctx, merchantA.ID, submission.ID)
	if err != nil || staged.GroupID != nil || staged.GroupTitle != "" {
		t.Fatalf("group deletion did not null staged reference: row=%+v err=%v", staged, err)
	}
}
