// Group-leader identities, single-use merchant invites, and scoped recipient
// views. A group leader can only be created through a merchant invite and owns
// exactly one merchant_recipient_groups row; all portal reads are bound to that
// group and its merchant.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	GroupLeaderStatusActive   = "active"
	GroupLeaderStatusDisabled = "disabled"
	GroupLeaderInviteMaxTTL   = 4 * 7 * 24 * time.Hour
	groupLeaderTokenBytes     = 32
)

var (
	ErrGroupLeaderNotFound      = errors.New("group leader not found")
	ErrGroupLeaderDisabled      = errors.New("group leader is disabled")
	ErrGroupLeaderInviteInvalid = errors.New("group leader invite is invalid or expired")
	ErrGroupLeaderExists        = errors.New("an account with that email or username already exists")
	ErrGroupLeaderGroupExists   = errors.New("a group with that title already exists")
)

// GroupLeader is one portal identity registered through a merchant invite.
type GroupLeader struct {
	ID           uuid.UUID
	MerchantID   uuid.UUID
	InviteID     *uuid.UUID
	Name         string
	Login        string
	PasswordHash string
	Status       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

const groupLeaderColumns = `id, merchant_id, invite_id, name, login, password_hash, status, created_at, updated_at`

func scanGroupLeader(row pgx.Row) (GroupLeader, error) {
	var u GroupLeader
	err := row.Scan(&u.ID, &u.MerchantID, &u.InviteID, &u.Name, &u.Login,
		&u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}

// GroupLeaderInvite is a single-use registration link issued by a merchant.
type GroupLeaderInvite struct {
	ID         uuid.UUID
	MerchantID uuid.UUID
	Label      string
	ExpiresAt  time.Time
	UsedAt     *time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}

// Status returns the invite's display state.
func (i GroupLeaderInvite) Status() string {
	switch {
	case i.UsedAt != nil:
		return "used"
	case i.RevokedAt != nil:
		return "revoked"
	case !i.ExpiresAt.After(time.Now()):
		return "expired"
	default:
		return "active"
	}
}

const groupLeaderInviteColumns = `id, merchant_id, label, expires_at, used_at, revoked_at, created_at`

func scanGroupLeaderInvite(row pgx.Row) (GroupLeaderInvite, error) {
	var inv GroupLeaderInvite
	err := row.Scan(&inv.ID, &inv.MerchantID, &inv.Label, &inv.ExpiresAt,
		&inv.UsedAt, &inv.RevokedAt, &inv.CreatedAt)
	return inv, err
}

// HashGroupLeaderInviteToken returns the stored digest of a raw invite token.
func HashGroupLeaderInviteToken(token string) []byte {
	hash := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hash[:]
}

func newGroupLeaderToken() (string, error) {
	buf := make([]byte, groupLeaderTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func groupLeaderUniqueError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "group_leaders_login_uidx":
			return ErrGroupLeaderExists
		case "merchant_recipient_groups_title_uidx":
			return ErrGroupLeaderGroupExists
		}
	}
	return err
}

// CreateGroupLeaderInvite issues one single-use registration token for a
// merchant, valid for at most four weeks. The raw token is returned once.
func (s *Store) CreateGroupLeaderInvite(ctx context.Context, merchantID uuid.UUID, createdBy *uuid.UUID, label string, ttl time.Duration) (GroupLeaderInvite, string, error) {
	if merchantID == uuid.Nil {
		return GroupLeaderInvite{}, "", errors.New("invite requires a merchant")
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	if ttl > GroupLeaderInviteMaxTTL {
		ttl = GroupLeaderInviteMaxTTL
	}
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) > 120 {
		return GroupLeaderInvite{}, "", errors.New("invite label is too long")
	}
	token, err := newGroupLeaderToken()
	if err != nil {
		return GroupLeaderInvite{}, "", err
	}
	var creator any
	if createdBy != nil && *createdBy != uuid.Nil {
		creator = *createdBy
	}
	invite, err := scanGroupLeaderInvite(s.pool.QueryRow(ctx, `
		INSERT INTO group_leader_invites(merchant_id, token_hash, label, expires_at, created_by)
		VALUES($1,$2,$3,$4,$5)
		RETURNING `+groupLeaderInviteColumns,
		merchantID, HashGroupLeaderInviteToken(token), label, time.Now().UTC().Add(ttl), creator))
	return invite, token, err
}

// ListGroupLeaderInvites returns a merchant's recent invites, newest first.
func (s *Store) ListGroupLeaderInvites(ctx context.Context, merchantID uuid.UUID) ([]GroupLeaderInvite, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+groupLeaderInviteColumns+`
		FROM group_leader_invites WHERE merchant_id=$1
		ORDER BY created_at DESC LIMIT 100`, merchantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupLeaderInvite
	for rows.Next() {
		inv, err := scanGroupLeaderInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// GroupLeaderInviteByToken resolves an unused, unrevoked, unexpired invite.
func (s *Store) GroupLeaderInviteByToken(ctx context.Context, token string) (GroupLeaderInvite, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return GroupLeaderInvite{}, ErrGroupLeaderInviteInvalid
	}
	inv, err := scanGroupLeaderInvite(s.pool.QueryRow(ctx, `
		SELECT `+groupLeaderInviteColumns+` FROM group_leader_invites
		WHERE token_hash=$1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()`,
		HashGroupLeaderInviteToken(token)))
	if errors.Is(err, pgx.ErrNoRows) {
		return GroupLeaderInvite{}, ErrGroupLeaderInviteInvalid
	}
	return inv, err
}

// RevokeGroupLeaderInvite disables an unused invite owned by the merchant.
func (s *Store) RevokeGroupLeaderInvite(ctx context.Context, merchantID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE group_leader_invites SET revoked_at=now()
		WHERE merchant_id=$1 AND id=$2 AND used_at IS NULL AND revoked_at IS NULL`,
		merchantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGroupLeaderInviteInvalid
	}
	return nil
}

// RegisterGroupLeader atomically validates the invite, creates the leader,
// claims a matching unowned group or creates one, and consumes the invite.
func (s *Store) RegisterGroupLeader(ctx context.Context, token, name, groupTitle, login, passwordHash string) (GroupLeader, RecipientGroup, error) {
	token, name, groupTitle, login = strings.TrimSpace(token), strings.TrimSpace(name), strings.TrimSpace(groupTitle), strings.TrimSpace(login)
	if token == "" || name == "" || groupTitle == "" || passwordHash == "" ||
		utf8.RuneCountInString(name) > 120 || utf8.RuneCountInString(groupTitle) > 120 ||
		len(login) < 3 || len(login) > 254 {
		return GroupLeader{}, RecipientGroup{}, errors.New("invalid registration details")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return GroupLeader{}, RecipientGroup{}, err
	}
	defer tx.Rollback(ctx)

	var inviteID, merchantID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id, merchant_id FROM group_leader_invites
		WHERE token_hash=$1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
		FOR UPDATE`, HashGroupLeaderInviteToken(token)).Scan(&inviteID, &merchantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return GroupLeader{}, RecipientGroup{}, ErrGroupLeaderInviteInvalid
	}
	if err != nil {
		return GroupLeader{}, RecipientGroup{}, err
	}

	leader, err := scanGroupLeader(tx.QueryRow(ctx, `
		INSERT INTO group_leaders(merchant_id, invite_id, name, login, password_hash)
		VALUES($1,$2,$3,$4,$5)
		RETURNING `+groupLeaderColumns,
		merchantID, inviteID, name, login, passwordHash))
	if err != nil {
		return GroupLeader{}, RecipientGroup{}, groupLeaderUniqueError(err)
	}
	group, err := scanRecipientGroup(tx.QueryRow(ctx, `
		UPDATE merchant_recipient_groups SET leader_id=$3, updated_at=now()
		WHERE merchant_id=$1 AND lower(btrim(title))=lower(btrim($2)) AND leader_id IS NULL
		RETURNING id, merchant_id, title, $4, created_at, updated_at`,
		merchantID, groupTitle, leader.ID, leader.Name))
	if errors.Is(err, pgx.ErrNoRows) {
		group, err = scanRecipientGroup(tx.QueryRow(ctx, `
			INSERT INTO merchant_recipient_groups(merchant_id, title, leader_id)
			VALUES($1,$2,$3)
			RETURNING id, merchant_id, title, $4, created_at, updated_at`,
			merchantID, groupTitle, leader.ID, leader.Name))
	}
	if err != nil {
		return GroupLeader{}, RecipientGroup{}, groupLeaderUniqueError(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE group_leader_invites SET used_at=now(), used_by_leader_id=$2 WHERE id=$1`,
		inviteID, leader.ID); err != nil {
		return GroupLeader{}, RecipientGroup{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return GroupLeader{}, RecipientGroup{}, groupLeaderUniqueError(err)
	}
	return leader, group, nil
}

// GroupLeaderByLogin resolves a leader by their email or username.
func (s *Store) GroupLeaderByLogin(ctx context.Context, login string) (GroupLeader, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return GroupLeader{}, ErrGroupLeaderNotFound
	}
	u, err := scanGroupLeader(s.pool.QueryRow(ctx, `
		SELECT `+groupLeaderColumns+` FROM group_leaders
		WHERE lower(btrim(login)) = lower(btrim($1))`, login))
	if errors.Is(err, pgx.ErrNoRows) {
		return GroupLeader{}, ErrGroupLeaderNotFound
	}
	return u, err
}

// GroupLeaderByID resolves a leader by id.
func (s *Store) GroupLeaderByID(ctx context.Context, id uuid.UUID) (GroupLeader, error) {
	u, err := scanGroupLeader(s.pool.QueryRow(ctx,
		`SELECT `+groupLeaderColumns+` FROM group_leaders WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return GroupLeader{}, ErrGroupLeaderNotFound
	}
	return u, err
}

// GroupLeaderGroup returns the single group owned by the leader.
func (s *Store) GroupLeaderGroup(ctx context.Context, leaderID uuid.UUID) (RecipientGroup, error) {
	group, err := scanRecipientGroup(s.pool.QueryRow(ctx, `
		SELECT g.id, g.merchant_id, g.title, l.name, g.created_at, g.updated_at
		FROM merchant_recipient_groups g
		JOIN group_leaders l ON l.merchant_id = g.merchant_id AND g.leader_id = l.id
		WHERE l.id=$1`, leaderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return RecipientGroup{}, ErrRecipientGroupNotFound
	}
	return group, err
}

// CreateGroupLeaderSession stores a hashed session token and sealed CSRF token.
func (s *Store) CreateGroupLeaderSession(ctx context.Context, leaderID uuid.UUID, token, csrf string, expiresAt time.Time) error {
	hash := sha256.Sum256([]byte(token))
	sealedCSRF, err := s.sealValue([]byte(csrf))
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO group_leader_sessions(token_hash, group_leader_id, csrf_token, expires_at)
		VALUES($1,$2,$3,$4)`, hash[:], leaderID, sealedCSRF, expiresAt)
	return err
}

// ValidateGroupLeaderSession returns the leader id and CSRF token for a live
// session token.
func (s *Store) ValidateGroupLeaderSession(ctx context.Context, token string) (uuid.UUID, string, error) {
	hash := sha256.Sum256([]byte(token))
	var leaderID uuid.UUID
	var sealedCSRF string
	err := s.pool.QueryRow(ctx, `
		SELECT group_leader_id, csrf_token FROM group_leader_sessions
		WHERE token_hash=$1 AND expires_at > now()`, hash[:]).Scan(&leaderID, &sealedCSRF)
	if err != nil {
		return uuid.Nil, "", err
	}
	raw, err := s.openValue(sealedCSRF)
	if err != nil {
		return uuid.Nil, "", err
	}
	return leaderID, string(raw), nil
}

// DeleteGroupLeaderSession invalidates one group-leader login.
func (s *Store) DeleteGroupLeaderSession(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	_, err := s.pool.Exec(ctx, `DELETE FROM group_leader_sessions WHERE token_hash=$1`, hash[:])
	return err
}

// GroupLeaderRecipient is one recipient in a leader's group together with its
// derived payment status.
type GroupLeaderRecipient struct {
	ID                 uuid.UUID
	DisplayName        string
	PhoneE164          string
	BankName           string
	AccountNumber      string
	AccountName        string
	VerificationStatus string
	PaymentStatus      string
	PaidCount          int
	PaidKobo           int64
	LastPaidAt         *time.Time
	LastPaidAmountKobo int64
	LastBatchStatus    string
	LastBatchAt        *time.Time
}

// GroupLeaderSummary aggregates payment status across the leader's group.
type GroupLeaderSummary struct {
	Total         int
	Verified      int
	Paid          int
	Pending       int
	Failed        int
	NotPaid       int
	TotalPaidKobo int64
}

// groupLeaderPaymentCase is the single definition of a recipient's payment
// status used by both the table and the summary query.
const groupLeaderPaymentCase = `CASE
	WHEN COALESCE(p.paid_count, 0) > 0 THEN 'paid'
	WHEN p.last_status IN ('pending','location_requested','location_received') THEN 'pending'
	WHEN p.last_status IN ('failed','out_of_range','poor_accuracy','kyc_ineligible','not_registered','expired') THEN 'failed'
	ELSE 'not_paid' END`

const groupLeaderPaymentCTE = `WITH payments AS (
	SELECT i.center_user_id,
	       COUNT(*) FILTER (WHERE i.status='paid') AS paid_count,
	       COALESCE(SUM(i.amount_kobo) FILTER (WHERE i.status='paid'),0) AS paid_kobo,
	       (ARRAY_AGG(i.status ORDER BY i.updated_at DESC, i.id DESC))[1] AS last_status,
	       MAX(i.updated_at) AS last_at
	FROM bulk_batch_items i
	JOIN bulk_batches b ON b.id = i.batch_id
	WHERE b.merchant_id=$1 AND i.center_user_id IS NOT NULL
	GROUP BY i.center_user_id
)`

// ListGroupLeaderRecipients lists one page of a leader's group recipients,
// scoped strictly to the leader's merchant and group.
func (s *Store) ListGroupLeaderRecipients(ctx context.Context, merchantID, groupID uuid.UUID, limit, offset int) ([]GroupLeaderRecipient, error) {
	if merchantID == uuid.Nil || groupID == uuid.Nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.pool.Query(ctx, groupLeaderPaymentCTE+`
		SELECT cu.id, cu.display_name, cu.phone_e164, cu.bank_name, cu.account_number, cu.account_name,
		       cu.verification_status, `+groupLeaderPaymentCase+`,
		       COALESCE(p.paid_count,0), COALESCE(p.paid_kobo,0),
		       cu.last_paid_at, cu.last_paid_amount_kobo,
		       COALESCE(p.last_status,''), p.last_at
		FROM center_users cu
		LEFT JOIN payments p ON p.center_user_id = cu.id
		WHERE cu.merchant_id=$1 AND cu.group_id=$2
		ORDER BY lower(cu.display_name), cu.created_at DESC
		LIMIT $3 OFFSET $4`, merchantID, groupID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupLeaderRecipient
	for rows.Next() {
		var r GroupLeaderRecipient
		if err := rows.Scan(&r.ID, &r.DisplayName, &r.PhoneE164, &r.BankName, &r.AccountNumber,
			&r.AccountName, &r.VerificationStatus, &r.PaymentStatus, &r.PaidCount, &r.PaidKobo,
			&r.LastPaidAt, &r.LastPaidAmountKobo, &r.LastBatchStatus, &r.LastBatchAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GroupLeaderRecipientSummary returns the payment-status totals for one group.
func (s *Store) GroupLeaderRecipientSummary(ctx context.Context, merchantID, groupID uuid.UUID) (GroupLeaderSummary, error) {
	var out GroupLeaderSummary
	if merchantID == uuid.Nil || groupID == uuid.Nil {
		return out, nil
	}
	err := s.pool.QueryRow(ctx, groupLeaderPaymentCTE+`
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE cu.verification_status='verified'),
		       COUNT(*) FILTER (WHERE `+groupLeaderPaymentCase+`='paid'),
		       COUNT(*) FILTER (WHERE `+groupLeaderPaymentCase+`='pending'),
		       COUNT(*) FILTER (WHERE `+groupLeaderPaymentCase+`='failed'),
		       COUNT(*) FILTER (WHERE `+groupLeaderPaymentCase+`='not_paid'),
		       COALESCE(SUM(COALESCE(p.paid_kobo,0)),0)
		FROM center_users cu
		LEFT JOIN payments p ON p.center_user_id = cu.id
		WHERE cu.merchant_id=$1 AND cu.group_id=$2`, merchantID, groupID).Scan(
		&out.Total, &out.Verified, &out.Paid, &out.Pending, &out.Failed, &out.NotPaid, &out.TotalPaidKobo)
	return out, err
}
