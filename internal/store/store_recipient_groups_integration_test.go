package store

import (
	"context"
	"errors"
	"os"
	"strings"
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

	reportedToken := "reported-group-link-" + uuid.NewString()
	reportedHash := HashBulkIntakeToken(reportedToken)
	if _, err := repository.CreateBulkIntakeLink(ctx, merchantA.ID, uuid.Nil, "reported group link", reportedHash, "reported", time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	invalidChoices := []BulkIntakeSubmissionInput{
		{PhoneE164: "+2348012345680"},
		{GroupID: groupA.ID, ReportedGroupName: "Community Union", PhoneE164: "+2348012345680"},
		{ReportedGroupName: strings.Repeat("界", IntakeMaxReportedGroupNameLen+1), PhoneE164: "+2348012345680"},
	}
	for _, input := range invalidChoices {
		if _, err := repository.ConsumeBulkIntakeLink(ctx, reportedHash, input); !errors.Is(err, ErrRecipientGroupInvalid) {
			t.Fatalf("invalid group choice error = %v, want invalid group", err)
		}
	}
	stillActive, ok, err = repository.BulkIntakeLinkByTokenHash(ctx, reportedHash)
	if err != nil || !ok || stillActive.SubmissionCount != 0 {
		t.Fatalf("invalid group choices consumed link: link=%+v active=%v err=%v", stillActive, ok, err)
	}
	reported, err := repository.ConsumeBulkIntakeLink(ctx, reportedHash, BulkIntakeSubmissionInput{
		ReportedGroupName: "  Community Union  ", PhoneE164: "+2348012345680",
	})
	if err != nil {
		t.Fatal(err)
	}
	reportedStaged, err := repository.BulkIntakeSubmissionByID(ctx, merchantA.ID, reported.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reportedStaged.GroupID == nil || reportedStaged.GroupTitle != "Community Union" ||
		reportedStaged.ReportedGroupName != "Community Union" || reportedStaged.CleaningStatus != IntakeStatusClean {
		t.Fatalf("write-in group was not created and assigned: row=%+v", reportedStaged)
	}
	groupsAfterReportedName, err := repository.ListRecipientGroups(ctx, merchantA.ID)
	if err != nil || len(groupsAfterReportedName) != 2 {
		t.Fatalf("write-in group was not added to merchant groups: groups=%+v err=%v", groupsAfterReportedName, err)
	}
	var reportedGroupID uuid.UUID
	for _, group := range groupsAfterReportedName {
		if group.Title == "Community Union" {
			reportedGroupID = group.ID
		}
	}
	if reportedGroupID == uuid.Nil || reportedStaged.GroupID == nil || *reportedStaged.GroupID != reportedGroupID {
		t.Fatalf("staged recipient group ID=%v, created group ID=%s", reportedStaged.GroupID, reportedGroupID)
	}

	reuseToken := "reported-group-reuse-" + uuid.NewString()
	reuseHash := HashBulkIntakeToken(reuseToken)
	if _, err := repository.CreateBulkIntakeLink(ctx, merchantA.ID, uuid.Nil, "reported group reuse", reuseHash, "reuse", time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	reused, err := repository.ConsumeBulkIntakeLink(ctx, reuseHash, BulkIntakeSubmissionInput{
		ReportedGroupName: "community union", PhoneE164: "+2348012345681",
	})
	if err != nil || reused.GroupID == nil || *reused.GroupID != reportedGroupID || reused.ReportedGroupName != "community union" {
		t.Fatalf("case-insensitive write-in did not reuse the existing group: row=%+v err=%v", reused, err)
	}
	groupsAfterReuse, err := repository.ListRecipientGroups(ctx, merchantA.ID)
	if err != nil || len(groupsAfterReuse) != 2 {
		t.Fatalf("repeated write-in created a duplicate group: groups=%+v err=%v", groupsAfterReuse, err)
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

	if err := repository.DeleteRecipientGroup(ctx, merchantA.ID, groupA.ID); !errors.Is(err, ErrRecipientGroupNotEmpty) {
		t.Fatalf("removing group with recipient and submission error = %v, want not-empty error", err)
	}
	updated, err = repository.BulkRecipientByID(ctx, merchantA.ID, recipient.ID)
	if err != nil || updated.GroupID == nil || *updated.GroupID != groupA.ID || updated.GroupTitle != groupA.Title {
		t.Fatalf("blocked group removal changed recipient reference: row=%+v err=%v", updated, err)
	}
	staged, err = repository.BulkIntakeSubmissionByID(ctx, merchantA.ID, submission.ID)
	if err != nil || staged.GroupID == nil || *staged.GroupID != groupA.ID || staged.GroupTitle != groupA.Title {
		t.Fatalf("blocked group removal changed staged reference: row=%+v err=%v", staged, err)
	}
	if err := repository.DeleteRecipientGroup(ctx, merchantA.ID, reportedGroupID); !errors.Is(err, ErrRecipientGroupNotEmpty) {
		t.Fatalf("removing group with only intake submissions error = %v, want not-empty error", err)
	}
	emptyGroup, err := repository.CreateRecipientGroup(ctx, merchantA.ID, "Empty group")
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteRecipientGroup(ctx, merchantA.ID, emptyGroup.ID); err != nil {
		t.Fatalf("remove empty unowned group: %v", err)
	}
	if err := repository.DeleteRecipientGroup(ctx, merchantA.ID, emptyGroup.ID); !errors.Is(err, ErrRecipientGroupNotFound) {
		t.Fatalf("remove missing group error = %v, want not-found", err)
	}
}
