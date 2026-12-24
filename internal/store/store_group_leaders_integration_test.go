package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestGroupLeaderInvitesRegistrationAndSessions(t *testing.T) {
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
	repository.SetDataKey(bytes.Repeat([]byte{0x42}, 32))
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	merchantA, err := createTestMerchant(ctx, repository, "gl-invites-a-"+uuid.NewString(), "Invites A")
	if err != nil {
		t.Fatal(err)
	}
	merchantB, err := createTestMerchant(ctx, repository, "gl-invites-b-"+uuid.NewString(), "Invites B")
	if err != nil {
		t.Fatal(err)
	}
	uniq := uuid.NewString()
	login := "leader-" + uniq + "@example.test"
	groupTitle := "Group " + uniq[:12]

	invite, token, err := repository.CreateGroupLeaderInvite(ctx, merchantA.ID, nil, "Ward 4 leader", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if invite.Status() != "active" || invite.UsedAt != nil || invite.RevokedAt != nil {
		t.Fatalf("new invite status = %q, used=%v revoked=%v", invite.Status(), invite.UsedAt, invite.RevokedAt)
	}
	resolved, err := repository.GroupLeaderInviteByToken(ctx, token)
	if err != nil || resolved.ID != invite.ID || resolved.MerchantID != merchantA.ID {
		t.Fatalf("GroupLeaderInviteByToken = %+v, %v", resolved, err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, "wrong-"+token); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("unknown token err = %v, want invalid", err)
	}

	// A long TTL is capped at four weeks.
	capped, _, err := repository.CreateGroupLeaderInvite(ctx, merchantA.ID, nil, "", 100*7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if capped.ExpiresAt.After(time.Now().Add(GroupLeaderInviteMaxTTL + time.Minute)) {
		t.Fatalf("invite TTL exceeded cap: %v", capped.ExpiresAt)
	}

	// Create an existing leader under a different invite so duplicate checks
	// can be tested against an active invite without consuming it.
	_, existingToken, err := repository.CreateGroupLeaderInvite(ctx, merchantA.ID, nil, "existing", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = repository.RegisterGroupLeader(ctx, existingToken, "First", groupTitle, login, "hash")
	if err != nil {
		t.Fatal(err)
	}

	// A duplicate login fails without consuming the invite.
	_, _, err = repository.RegisterGroupLeader(ctx, token, "Second", "Other "+uniq[:8], login, "hash")
	if !errors.Is(err, ErrGroupLeaderExists) {
		t.Fatalf("duplicate login err = %v, want exists", err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, token); err != nil {
		t.Fatalf("failed registration consumed invite: %v", err)
	}

	// A group already owned by a leader cannot be claimed by another account.
	_, _, err = repository.RegisterGroupLeader(ctx, token, "Second", groupTitle, "other-"+uniq+"@example.test", "hash")
	if !errors.Is(err, ErrGroupLeaderGroupExists) {
		t.Fatalf("duplicate group err = %v, want group exists", err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, token); err != nil {
		t.Fatalf("failed group creation consumed invite: %v", err)
	}

	// An existing unowned group from public intake can be claimed by the invited
	// leader instead of being duplicated or blocking registration.
	claimTitle := "Different " + uniq[:8]
	unownedGroup, err := repository.CreateRecipientGroup(ctx, merchantA.ID, claimTitle)
	if err != nil {
		t.Fatal(err)
	}
	leader, group, err := repository.RegisterGroupLeader(ctx, token, "Ada Leader", claimTitle, "alt-"+uniq+"@example.test", "hashed-password")
	if err != nil {
		t.Fatal(err)
	}
	if leader.MerchantID != merchantA.ID || leader.InviteID == nil || *leader.InviteID != invite.ID || leader.Status != GroupLeaderStatusActive {
		t.Fatalf("unexpected leader: %+v", leader)
	}
	if group.ID != unownedGroup.ID || group.MerchantID != merchantA.ID || group.LeaderName != "Ada Leader" {
		t.Fatalf("unexpected group: %+v", group)
	}
	owned, err := repository.GroupLeaderGroup(ctx, leader.ID)
	if err != nil || owned.ID != group.ID {
		t.Fatalf("GroupLeaderGroup = %+v, %v", owned, err)
	}
	if _, err := repository.GroupLeaderByLogin(ctx, "ALT-"+uniq+"@example.test"); err != nil {
		t.Fatalf("case-insensitive login lookup failed: %v", err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, token); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("used invite still resolvable: %v", err)
	}
	if _, _, err := repository.RegisterGroupLeader(ctx, token, "Again", "Again "+uniq[:8], "again-"+uniq+"@example.test", "hash"); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("single-use invite reused: %v", err)
	}
	invites, err := repository.ListGroupLeaderInvites(ctx, merchantA.ID)
	if err != nil || len(invites) < 2 {
		t.Fatalf("ListGroupLeaderInvites = %d, %v", len(invites), err)
	}
	for _, inv := range invites {
		if inv.ID == invite.ID {
			if inv.UsedAt == nil || inv.Status() != "used" {
				t.Fatalf("used invite not marked: %+v", inv)
			}
			break
		}
	}

	// Revocation and expiry disable an invite.
	revoked, _, err := repository.CreateGroupLeaderInvite(ctx, merchantB.ID, nil, "revoked", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.RevokeGroupLeaderInvite(ctx, merchantA.ID, revoked.ID); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("merchant A revoked merchant B invite: %v", err)
	}
	if err := repository.RevokeGroupLeaderInvite(ctx, merchantB.ID, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if err := repository.RevokeGroupLeaderInvite(ctx, merchantB.ID, revoked.ID); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("double revoke succeeded: %v", err)
	}
	listedB, err := repository.ListGroupLeaderInvites(ctx, merchantB.ID)
	if err != nil || len(listedB) != 1 || listedB[0].Status() != "revoked" {
		t.Fatalf("revoked invite state = %+v, %v", listedB, err)
	}
	expired, expiredToken, err := repository.CreateGroupLeaderInvite(ctx, merchantB.ID, nil, "expired", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE group_leader_invites SET expires_at=now()-interval '1 minute' WHERE id=$1`, expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.GroupLeaderInviteByToken(ctx, expiredToken); !errors.Is(err, ErrGroupLeaderInviteInvalid) {
		t.Fatalf("expired invite still valid: %v", err)
	}

	// Sessions store the token hash and a sealed CSRF token.
	sessionToken := "session-" + uuid.NewString()
	csrf := "csrf-" + uuid.NewString()
	if err := repository.CreateGroupLeaderSession(ctx, leader.ID, sessionToken, csrf, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var storedHash []byte
	var sealedCSRF string
	if err := repository.pool.QueryRow(ctx,
		`SELECT token_hash, csrf_token FROM group_leader_sessions WHERE group_leader_id=$1`, leader.ID).Scan(&storedHash, &sealedCSRF); err != nil {
		t.Fatal(err)
	}
	if string(storedHash) == sessionToken || sealedCSRF == csrf {
		t.Fatal("session stored plaintext token or CSRF")
	}
	gotLeader, gotCSRF, err := repository.ValidateGroupLeaderSession(ctx, sessionToken)
	if err != nil || gotLeader != leader.ID || gotCSRF != csrf {
		t.Fatalf("ValidateGroupLeaderSession = %s, %q, %v", gotLeader, gotCSRF, err)
	}
	if err := repository.DeleteGroupLeaderSession(ctx, sessionToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repository.ValidateGroupLeaderSession(ctx, sessionToken); err == nil {
		t.Fatal("deleted session still valid")
	}
}

func TestGroupLeaderScopedRecipientsAndPaymentSummary(t *testing.T) {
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

	merchant, err := createTestMerchant(ctx, repository, "gl-scope-"+uuid.NewString(), "Scope Merchant")
	if err != nil {
		t.Fatal(err)
	}
	uniq := uuid.NewString()
	_, token, err := repository.CreateGroupLeaderInvite(ctx, merchant.ID, nil, "scope", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	leader, leaderGroup, err := repository.RegisterGroupLeader(ctx, token, "Leader", "Leader "+uniq[:8], "scope-"+uniq+"@example.test", "hash")
	if err != nil {
		t.Fatal(err)
	}
	otherGroup, err := repository.CreateRecipientGroup(ctx, merchant.ID, "Other "+uniq[:8])
	if err != nil {
		t.Fatal(err)
	}
	center, err := repository.CreateMerchantCenter(ctx, merchant.ID, "Center "+uniq[:8], 6.5244, 3.3792, 50)
	if err != nil {
		t.Fatal(err)
	}

	recipient := func(name string, groupID *uuid.UUID, verification string) uuid.UUID {
		t.Helper()
		phone := "+23480" + uuid.NewString()[:10]
		id, err := repository.upsertBulkRecipientTx(ctx, repository.pool, merchant.ID, BulkRecipientInput{
			PhoneE164: phone, DisplayName: name, CenterID: &center.ID, GroupID: groupID, Source: "manual",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repository.pool.Exec(ctx,
			`UPDATE center_users SET verification_status=$3 WHERE id=$1 AND merchant_id=$2`,
			id, merchant.ID, verification); err != nil {
			t.Fatal(err)
		}
		return id
	}

	paidID := recipient("Paid Recipient", &leaderGroup.ID, RecipientVerified)
	pendingID := recipient("Pending Recipient", &leaderGroup.ID, RecipientVerified)
	failedID := recipient("Failed Recipient", &leaderGroup.ID, RecipientVerified)
	notPaidID := recipient("Not Paid Recipient", &leaderGroup.ID, RecipientUnverified)
	outsideID := recipient("Outside Group", &otherGroup.ID, RecipientVerified)
	noBatchID := recipient("No Batch Recipient", &leaderGroup.ID, RecipientUnverified)

	batch, err := repository.CreateBulkBatch(ctx, NewBulkBatch{
		MerchantID: merchant.ID, CenterID: center.ID, AmountKobo: 250_000, Currency: "NGN", TTLSeconds: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	item := func(recipientID uuid.UUID, amountKobo int64, status string) {
		t.Helper()
		_, err := repository.pool.Exec(ctx,
			`UPDATE bulk_batch_items SET status=$1, amount_kobo=$2 WHERE batch_id=$3 AND center_user_id=$4`,
			status, amountKobo, batch.ID, recipientID)
		if err != nil {
			t.Fatal(err)
		}
	}
	item(paidID, 250_000, "paid")
	item(pendingID, 250_000, "location_requested")
	item(failedID, 250_000, "failed")
	item(outsideID, 250_000, "paid")
	// Recipients added after the batch has no batch item, so they are not paid.
	if _, err := repository.pool.Exec(ctx,
		`DELETE FROM bulk_batch_items WHERE batch_id=$1 AND center_user_id IN ($2,$3)`,
		batch.ID, notPaidID, noBatchID); err != nil {
		t.Fatal(err)
	}

	rows, err := repository.ListGroupLeaderRecipients(ctx, merchant.ID, leaderGroup.ID, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("leader group rows = %d, want 5", len(rows))
	}
	byID := map[uuid.UUID]GroupLeaderRecipient{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	if r := byID[paidID]; r.PaymentStatus != "paid" || r.PaidCount != 1 || r.PaidKobo != 250_000 {
		t.Fatalf("paid recipient = %+v", r)
	}
	if r := byID[pendingID]; r.PaymentStatus != "pending" || r.PaidCount != 0 {
		t.Fatalf("pending recipient = %+v", r)
	}
	if r := byID[failedID]; r.PaymentStatus != "failed" || r.PaidCount != 0 {
		t.Fatalf("failed recipient = %+v", r)
	}
	if r := byID[notPaidID]; r.PaymentStatus != "not_paid" {
		t.Fatalf("not paid recipient = %+v", r)
	}
	if _, ok := byID[outsideID]; ok {
		t.Fatal("recipient from another group leaked into leader's list")
	}

	summary, err := repository.GroupLeaderRecipientSummary(ctx, merchant.ID, leaderGroup.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := GroupLeaderSummary{Total: 5, Verified: 3, Paid: 1, Pending: 1, Failed: 1, NotPaid: 2, TotalPaidKobo: 250_000}
	if summary != want {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}
	if _, err := repository.GroupLeaderGroup(ctx, leader.ID); err != nil {
		t.Fatal(err)
	}
}
