package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"whatsapp-payment-demo/internal/domain"
)

// Bulk intake link states.
const (
	IntakeLinkActive  = "active"
	IntakeLinkUsed    = "used"
	IntakeLinkRevoked = "revoked"
	IntakeLinkExpired = "expired"
)

// Bulk intake submission cleaning states.
const (
	IntakeStatusPending     = "pending"
	IntakeStatusClean       = "clean"
	IntakeStatusNeedsReview = "needs_review"
	IntakeStatusRejected    = "rejected"
	IntakeStatusPromoted    = "promoted"
)

// IntakeMaxReportedGroupNameLen caps user-entered association names in public intake.
const IntakeMaxReportedGroupNameLen = 120

var (
	// ErrIntakeLinkUnavailable is returned for any invalid, expired, revoked,
	// used, or exhausted capability link. Callers respond uniformly (410).
	ErrIntakeLinkUnavailable = errors.New("intake link unavailable")
	// ErrIntakeLinkNotActive means the link exists but is no longer active.
	ErrIntakeLinkNotActive = errors.New("intake link is not active")
	// ErrIntakeSubmissionNotFound means no submission with that id belongs to
	// the merchant.
	ErrIntakeSubmissionNotFound = errors.New("intake submission not found")
	// ErrIntakeSubmissionClosed means the submission was already promoted or
	// rejected.
	ErrIntakeSubmissionClosed = errors.New("intake submission already reviewed")
	// ErrIntakeDuplicateNeedsConfirm requires the reviewer to explicitly
	// confirm overwriting an existing recipient record.
	ErrIntakeDuplicateNeedsConfirm = errors.New("phone number already exists in recipient records; confirm overwrite")
	// ErrIntakeBankRequired means the submission has no resolved bank code yet.
	ErrIntakeBankRequired = errors.New("select the recipient's bank before promoting")
	// ErrIntakeSubmissionInvalid means a staged submission failed field
	// validation or no longer matches an active bank directory entry. Callers
	// map it to a 400 response instead of a server error.
	ErrIntakeSubmissionInvalid = errors.New("intake submission is invalid")
	// ErrIntakeDuplicateSubmission means the same phone already submitted to
	// this link; the link is not consumed and no second row is staged.
	ErrIntakeDuplicateSubmission = errors.New("this phone number has already submitted details for this link")
	// ErrIntakeConfirmationNotFound means the pending confirmation has expired or been removed.
	ErrIntakeConfirmationNotFound = errors.New("intake confirmation has expired; please start over")
	// ErrIntakeConfirmationMismatch means the re-entered VIN did not match.
	ErrIntakeConfirmationMismatch = errors.New("the re-entered VIN did not match")
	// ErrIntakeConfirmationAttemptsExhausted means too many failed VIN confirmations.
	ErrIntakeConfirmationAttemptsExhausted = errors.New("too many failed VIN confirmations; please start over")
)

var (
	intakeStagedPhone  = regexp.MustCompile(`^\+234\d{10}$`)
	intakeStagedDigits = regexp.MustCompile(`^\d+$`)
	intakeStagedVIN    = regexp.MustCompile(`^[A-Z0-9]{13,19}$`)
)

func nullableUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

// link token. The raw token is never persisted or logged.
func HashBulkIntakeToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// BulkIntakePendingConfirmation holds sealed form data while the recipient
// re-enters their VIN. It is deleted once the submission is staged.
type BulkIntakePendingConfirmation struct {
	ID          uuid.UUID
	LinkID      uuid.UUID
	MerchantID  uuid.UUID
	ExpiresAt   time.Time
	Attempts    int
	MaxAttempts int
}

// BulkIntakeLink is one merchant-owned public intake campaign.
type BulkIntakeLink struct {
	ID              uuid.UUID
	MerchantID      uuid.UUID
	Label           string
	PublicSlug      string
	TokenPrefix     string
	Status          string
	MaxSubmissions  int
	SubmissionCount int
	ExpiresAt       time.Time
	ConsumedAt      *time.Time
	RevokedAt       *time.Time
	CreatedAt       time.Time
}

// BulkIntakeSubmissionInput is the normalized form/upload data staged for
// review. Identity numbers and the account number are sealed before insert.
type BulkIntakeSubmissionInput struct {
	GroupID uuid.UUID
	// ReportedGroupName is resolved to a merchant group while consuming a public link.
	ReportedGroupName string
	PhoneE164         string
	DisplayName       string
	BVN               string
	NIN               string
	VIN               string
	AccountNumber     string
	BankName          string
	BankCode          string
	AccountName       string
	State             string
	LGA               string
	Ward              string
	PollingUnit       string
	Source            string
	SourceFile        string
	CenterID          *uuid.UUID
	// CleaningErrors carries validation/bank notes computed before staging.
	CleaningErrors []string
	// CleaningStatus optionally forces an initial status; otherwise it is
	// derived from the cleaning errors and duplicate lookup.
	CleaningStatus  string
	SubmittedIPHash string
	SubmittedUAHash string
}

// BulkIntakeSubmission is one row in the staging/cleaning table. Identity
// fields are only populated by detail/review reads.
type BulkIntakeSubmission struct {
	ID         uuid.UUID
	LinkID     *uuid.UUID
	MerchantID uuid.UUID
	GroupID    *uuid.UUID
	GroupTitle string
	// ReportedGroupName preserves the original write-in when the group was matched or created.
	ReportedGroupName string
	LinkLabel         string
	CenterID          *uuid.UUID
	PhoneE164         string
	DisplayName       string
	BVN               string
	NIN               string
	VIN               string
	AccountNumber     string
	BankName          string
	BankCode          string
	AccountName       string
	State             string
	LGA               string
	Ward              string
	PollingUnit       string
	Source            string
	SourceFile        string
	CleaningStatus    string
	CleaningErrors    []string
	DuplicateOf       *uuid.UUID
	PromotedRecipient *uuid.UUID
	ReviewedAt        *time.Time
	ReviewNote        string
	ConsentAt         time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

const intakeLinkColumns = `id, merchant_id, label, COALESCE(public_slug,''), token_prefix, status, max_submissions,
	submission_count, expires_at, consumed_at, revoked_at, created_at`

func scanIntakeLink(row pgx.Row) (BulkIntakeLink, error) {
	var l BulkIntakeLink
	err := row.Scan(&l.ID, &l.MerchantID, &l.Label, &l.PublicSlug, &l.TokenPrefix, &l.Status,
		&l.MaxSubmissions, &l.SubmissionCount, &l.ExpiresAt, &l.ConsumedAt,
		&l.RevokedAt, &l.CreatedAt)
	return l, err
}

// CreateBulkIntakeLink stores a merchant-unique campaign slug and optional legacy token hash.
func (s *Store) CreateBulkIntakeLink(ctx context.Context, merchantID, memberID uuid.UUID, label, tokenHash, tokenPrefix string, ttl time.Duration, maxSubmissions int) (BulkIntakeLink, error) {
	if ttl <= 0 {
		return BulkIntakeLink{}, errors.New("link TTL must be positive")
	}
	if maxSubmissions < 0 {
		maxSubmissions = 0
	}
	if maxSubmissions > 100000 {
		maxSubmissions = 100000
	}
	var member any
	if memberID != uuid.Nil {
		member = memberID
	}
	var tokenHashValue any
	if strings.TrimSpace(tokenHash) != "" {
		tokenHashValue = tokenHash
	}
	label = truncateBulkText(label)
	baseSlug := slugify(label)
	if baseSlug == "" {
		baseSlug = "intake"
	}
	for suffix := 1; suffix <= 100000; suffix++ {
		publicSlug := baseSlug
		if suffix > 1 {
			publicSlug = fmt.Sprintf("%s-%d", baseSlug, suffix)
		}
		row := s.pool.QueryRow(ctx, `
			INSERT INTO bulk_intake_links(merchant_id, created_by, created_by_member, public_slug,
				token_hash, token_prefix, label, status, max_submissions, expires_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,'active',$8, now() + ($9 * interval '1 millisecond'))
			ON CONFLICT (merchant_id, public_slug) DO NOTHING
			RETURNING `+intakeLinkColumns,
			merchantID, member, member, publicSlug, tokenHashValue, tokenPrefix, label,
			maxSubmissions, ttl.Milliseconds())
		link, err := scanIntakeLink(row)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		return link, err
	}
	return BulkIntakeLink{}, errors.New("could not allocate unique intake campaign slug")
}

// BulkIntakeLinkByTokenHash returns an active, unexpired link for a token
// hash. Any other state is reported as unavailable without distinguishing why.
func (s *Store) BulkIntakeLinkByTokenHash(ctx context.Context, tokenHash string) (BulkIntakeLink, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+intakeLinkColumns+`
		FROM bulk_intake_links
		WHERE token_hash=$1 AND status='active' AND expires_at > now()
		  AND (max_submissions = 0 OR submission_count < max_submissions)`, tokenHash)
	link, err := scanIntakeLink(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeLink{}, false, nil
	}
	if err != nil {
		return BulkIntakeLink{}, false, err
	}
	return link, true, nil
}

// BulkIntakeLinkByID returns an active, unexpired link addressed by its UUID.
func (s *Store) BulkIntakeLinkByID(ctx context.Context, id uuid.UUID) (BulkIntakeLink, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+intakeLinkColumns+`
		FROM bulk_intake_links
		WHERE id=$1 AND status='active' AND expires_at > now()
		  AND (max_submissions = 0 OR submission_count < max_submissions)`, id)
	link, err := scanIntakeLink(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeLink{}, false, nil
	}
	if err != nil {
		return BulkIntakeLink{}, false, err
	}
	return link, true, nil
}

// BulkIntakeLinkByPublicSlug resolves an active campaign URL within a merchant.
func (s *Store) BulkIntakeLinkByPublicSlug(ctx context.Context, merchantSlug, publicSlug string) (BulkIntakeLink, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT l.id, l.merchant_id, l.label, l.public_slug, l.token_prefix, l.status,
		       l.max_submissions, l.submission_count, l.expires_at, l.consumed_at,
		       l.revoked_at, l.created_at
		FROM bulk_intake_links l
		JOIN merchants m ON m.id=l.merchant_id
		WHERE m.slug=$1 AND l.public_slug=$2 AND l.status='active' AND l.expires_at > now()
		  AND (l.max_submissions = 0 OR l.submission_count < l.max_submissions)`,
		strings.TrimSpace(merchantSlug), strings.TrimSpace(publicSlug))
	link, err := scanIntakeLink(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeLink{}, false, nil
	}
	if err != nil {
		return BulkIntakeLink{}, false, err
	}
	return link, true, nil
}

// ListBulkIntakeLinks returns recent links for the merchant, newest first.
func (s *Store) ListBulkIntakeLinks(ctx context.Context, merchantID uuid.UUID, limit int) ([]BulkIntakeLink, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+intakeLinkColumns+`
		FROM bulk_intake_links
		WHERE merchant_id=$1
		ORDER BY created_at DESC
		LIMIT $2`, merchantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BulkIntakeLink
	for rows.Next() {
		link, err := scanIntakeLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, link)
	}
	return out, rows.Err()
}

// RevokeBulkIntakeLink disables an active link for the merchant.
func (s *Store) RevokeBulkIntakeLink(ctx context.Context, merchantID, id, memberID uuid.UUID) error {
	var by any
	if memberID != uuid.Nil {
		by = memberID
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE bulk_intake_links
		SET status='revoked', revoked_at=now(), revoked_by=$3
		WHERE id=$1 AND merchant_id=$2 AND status='active'`, id, merchantID, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIntakeLinkNotActive
	}
	return nil
}

const intakeSubmissionColumns = `id, link_id, merchant_id, center_id, group_id,
	COALESCE((SELECT g.title FROM merchant_recipient_groups g WHERE g.id=bulk_intake_submissions.group_id AND g.merchant_id=bulk_intake_submissions.merchant_id),''),
	reported_group_name, phone_e164, display_name,
	bvn_sealed, nin_sealed, vin_sealed, account_number_sealed,
	bank_name, bank_code, account_name, state, lga, ward, polling_unit,
	source, source_file, cleaning_status, cleaning_errors,
	duplicate_of, promoted_recipient_id, reviewed_at, review_note,
	consent_at, created_at, updated_at`

func (s *Store) scanIntakeSubmission(row pgx.Row, withIdentity bool) (BulkIntakeSubmission, error) {
	var sub BulkIntakeSubmission
	var bvnSealed, ninSealed, vinSealed, accountSealed string
	var rawErrors []byte
	err := row.Scan(&sub.ID, &sub.LinkID, &sub.MerchantID, &sub.CenterID, &sub.GroupID, &sub.GroupTitle, &sub.ReportedGroupName,
		&sub.PhoneE164, &sub.DisplayName, &bvnSealed, &ninSealed, &vinSealed, &accountSealed,
		&sub.BankName, &sub.BankCode, &sub.AccountName, &sub.State, &sub.LGA, &sub.Ward, &sub.PollingUnit,
		&sub.Source, &sub.SourceFile, &sub.CleaningStatus, &rawErrors,
		&sub.DuplicateOf, &sub.PromotedRecipient, &sub.ReviewedAt, &sub.ReviewNote,
		&sub.ConsentAt, &sub.CreatedAt, &sub.UpdatedAt)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	if len(rawErrors) > 0 {
		_ = json.Unmarshal(rawErrors, &sub.CleaningErrors)
	}
	if sub.CleaningErrors == nil {
		sub.CleaningErrors = []string{}
	}
	if withIdentity {
		sub.BVN = s.openIdentity(bvnSealed)
		sub.NIN = s.openIdentity(ninSealed)
		sub.VIN = s.openIdentity(vinSealed)
		sub.AccountNumber = s.openIdentity(accountSealed)
	}
	return sub, nil
}

func intakeHasBankNote(notes []string) bool {
	for _, note := range notes {
		if strings.Contains(strings.ToLower(note), "bank") {
			return true
		}
	}
	return false
}

func (s *Store) insertIntakeSubmissionTx(ctx context.Context, tx pgx.Tx, merchantID uuid.UUID, linkID *uuid.UUID, in BulkIntakeSubmissionInput) (BulkIntakeSubmission, error) {
	var normalizedLinkID *uuid.UUID
	if linkID != nil && *linkID != uuid.Nil {
		normalizedLinkID = linkID
	}
	in.PhoneE164 = strings.TrimSpace(in.PhoneE164)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.BVN = strings.TrimSpace(in.BVN)
	in.NIN = strings.TrimSpace(in.NIN)
	in.VIN = strings.ToUpper(strings.TrimSpace(in.VIN))
	in.AccountNumber = strings.TrimSpace(in.AccountNumber)
	in.BankName = strings.TrimSpace(in.BankName)
	in.BankCode = strings.TrimSpace(in.BankCode)
	in.AccountName = strings.TrimSpace(in.AccountName)
	in.State = strings.TrimSpace(in.State)
	in.LGA = strings.TrimSpace(in.LGA)
	in.Ward = strings.TrimSpace(in.Ward)
	in.PollingUnit = strings.TrimSpace(in.PollingUnit)
	in.ReportedGroupName = strings.TrimSpace(in.ReportedGroupName)
	if utf8.RuneCountInString(in.ReportedGroupName) > IntakeMaxReportedGroupNameLen {
		return BulkIntakeSubmission{}, fmt.Errorf("%w: reported Association/Cooperative/Group name is too long", ErrIntakeSubmissionInvalid)
	}
	if in.ReportedGroupName != "" && (normalizedLinkID == nil || in.GroupID == uuid.Nil) {
		return BulkIntakeSubmission{}, ErrRecipientGroupInvalid
	}
	if in.ReportedGroupName != "" {
		var matchingGroupID uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id FROM merchant_recipient_groups
			WHERE id=$1 AND merchant_id=$2 AND lower(btrim(title))=lower(btrim($3))`,
			in.GroupID, merchantID, in.ReportedGroupName).Scan(&matchingGroupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return BulkIntakeSubmission{}, ErrRecipientGroupInvalid
		}
		if err != nil {
			return BulkIntakeSubmission{}, err
		}
	}
	in.Source = strings.TrimSpace(in.Source)
	in.SourceFile = strings.TrimSpace(in.SourceFile)
	// Link submissions are always system-sourced; callers cannot spoof the
	// provenance or source-file stamp of a public intake link.
	if normalizedLinkID != nil {
		in.Source = "public_form"
		in.SourceFile = "intake:" + normalizedLinkID.String()
	} else if in.Source == "" {
		in.Source = "upload"
	}

	notes := make([]string, 0, len(in.CleaningErrors)+2)
	for _, note := range in.CleaningErrors {
		if note = strings.TrimSpace(note); note != "" {
			notes = append(notes, note)
		}
	}
	if in.BankCode == "" && in.BankName != "" && !intakeHasBankNote(notes) {
		notes = append(notes, "Bank could not be matched to the bank directory; select the bank during review.")
	}
	status := strings.TrimSpace(in.CleaningStatus)
	if status != IntakeStatusRejected {
		if len(notes) > 0 {
			status = IntakeStatusNeedsReview
		} else if status == "" {
			status = IntakeStatusClean
		} else if status == IntakeStatusClean {
			status = IntakeStatusClean
		}
	}
	if status == "" {
		status = IntakeStatusPending
	}

	var duplicateOf *uuid.UUID
	if in.PhoneE164 != "" && status != IntakeStatusRejected {
		// A shared link may be used by many individuals, but the same phone
		// cannot submit twice to the same link.
		if normalizedLinkID != nil {
			var existingLinkSubmission uuid.UUID
			err := tx.QueryRow(ctx, `
				SELECT id FROM bulk_intake_submissions
				WHERE link_id=$1 AND phone_e164=$2 AND cleaning_status <> 'rejected'
				LIMIT 1`, *normalizedLinkID, in.PhoneE164).Scan(&existingLinkSubmission)
			if err == nil {
				return BulkIntakeSubmission{}, ErrIntakeDuplicateSubmission
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return BulkIntakeSubmission{}, err
			}
		}
		var existing uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id FROM center_users
			WHERE merchant_id=$1 AND phone_e164=$2`, merchantID, in.PhoneE164).Scan(&existing)
		switch {
		case err == nil:
			duplicateOf = &existing
			notes = append(notes, "Phone number already exists in recipient records; confirm overwrite to merge.")
			status = IntakeStatusNeedsReview
		case errors.Is(err, pgx.ErrNoRows):
			var staged uuid.UUID
			err = tx.QueryRow(ctx, `
				SELECT id FROM bulk_intake_submissions
				WHERE merchant_id=$1 AND phone_e164=$2 AND cleaning_status <> 'rejected'
				LIMIT 1`, merchantID, in.PhoneE164).Scan(&staged)
			switch {
			case err == nil:
				notes = append(notes, "Phone number already appears in another intake submission.")
				status = IntakeStatusNeedsReview
			case errors.Is(err, pgx.ErrNoRows):
			default:
				return BulkIntakeSubmission{}, err
			}
		default:
			return BulkIntakeSubmission{}, err
		}
	}

	bvnIndex := s.blindIndex("bvn", in.BVN)
	ninIndex := s.blindIndex("nin", in.NIN)
	vinIndex := s.blindIndex("vin", in.VIN)

	// Duplicate detection by identity number, not just phone. A matching
	// BVN/NIN/VIN against an existing recipient or prior staging row is
	// flagged for review instead of being auto-merged.
	if status != IntakeStatusRejected && (bvnIndex != "" || ninIndex != "" || vinIndex != "") {
		args := []any{merchantID}
		clauses := []string{}
		if bvnIndex != "" {
			args = append(args, bvnIndex)
			clauses = append(clauses, fmt.Sprintf("bvn_index=$%d", len(args)))
		}
		if ninIndex != "" {
			args = append(args, ninIndex)
			clauses = append(clauses, fmt.Sprintf("nin_index=$%d", len(args)))
		}
		if vinIndex != "" {
			args = append(args, vinIndex)
			clauses = append(clauses, fmt.Sprintf("vin_index=$%d", len(args)))
		}
		var existingRecipient uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM center_users WHERE merchant_id=$1 AND (`+strings.Join(clauses, " OR ")+`) LIMIT 1`, args...).Scan(&existingRecipient)
		if err == nil {
			duplicateOf = &existingRecipient
			notes = append(notes, "An identity number on this submission already belongs to an existing recipient record.")
			status = IntakeStatusNeedsReview
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return BulkIntakeSubmission{}, err
		}
		args2 := []any{merchantID}
		clauses2 := []string{}
		if bvnIndex != "" {
			args2 = append(args2, bvnIndex)
			clauses2 = append(clauses2, fmt.Sprintf("bvn_index=$%d", len(args2)))
		}
		if ninIndex != "" {
			args2 = append(args2, ninIndex)
			clauses2 = append(clauses2, fmt.Sprintf("nin_index=$%d", len(args2)))
		}
		if vinIndex != "" {
			args2 = append(args2, vinIndex)
			clauses2 = append(clauses2, fmt.Sprintf("vin_index=$%d", len(args2)))
		}
		var stagedDup uuid.UUID
		err = tx.QueryRow(ctx, `SELECT id FROM bulk_intake_submissions WHERE merchant_id=$1 AND cleaning_status <> 'rejected' AND (`+strings.Join(clauses2, " OR ")+`) LIMIT 1`, args2...).Scan(&stagedDup)
		if err == nil {
			notes = append(notes, "An identity number on this submission already appears in another intake submission.")
			status = IntakeStatusNeedsReview
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return BulkIntakeSubmission{}, err
		}
	}

	bvnSealed, err := s.sealIdentity(in.BVN)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	ninSealed, err := s.sealIdentity(in.NIN)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	vinSealed, err := s.sealIdentity(in.VIN)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	accountSealed, err := s.sealIdentity(in.AccountNumber)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	rawErrors, err := json.Marshal(notes)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}

	var link any
	if normalizedLinkID != nil {
		link = *normalizedLinkID
	}
	var center any
	if in.CenterID != nil && *in.CenterID != uuid.Nil {
		center = *in.CenterID
	}
	group := nullableRecipientGroup(in.GroupID)
	var duplicate any
	if duplicateOf != nil {
		duplicate = *duplicateOf
	}

	var id uuid.UUID
	var consentAt, createdAt, updatedAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO bulk_intake_submissions(
			merchant_id, link_id, center_id, group_id, reported_group_name, phone_e164, display_name,
			bvn_sealed, nin_sealed, vin_sealed, account_number_sealed,
			bvn_index, nin_index, vin_index,
			bank_name, bank_code, account_name, state, lga, ward, polling_unit,
			source, source_file, cleaning_status, cleaning_errors, duplicate_of,
			submitted_ip_hash, submitted_ua_hash, consent_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,now())
		RETURNING id, consent_at, created_at, updated_at`,
		merchantID, link, center, group, in.ReportedGroupName, in.PhoneE164, in.DisplayName,
		bvnSealed, ninSealed, vinSealed, accountSealed,
		bvnIndex, ninIndex, vinIndex,
		in.BankName, in.BankCode, in.AccountName, in.State, in.LGA, in.Ward, in.PollingUnit,
		in.Source, in.SourceFile, status, rawErrors, duplicate,
		in.SubmittedIPHash, in.SubmittedUAHash).Scan(&id, &consentAt, &createdAt, &updatedAt)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	out := BulkIntakeSubmission{
		ID: id, LinkID: normalizedLinkID, MerchantID: merchantID, CenterID: in.CenterID,
		GroupID: groupUUIDPointer(in.GroupID), ReportedGroupName: in.ReportedGroupName,
		PhoneE164: in.PhoneE164, DisplayName: in.DisplayName,
		BVN: in.BVN, NIN: in.NIN, VIN: in.VIN, AccountNumber: in.AccountNumber,
		BankName: in.BankName, BankCode: in.BankCode, AccountName: in.AccountName,
		State: in.State, LGA: in.LGA, Ward: in.Ward, PollingUnit: in.PollingUnit,
		Source: in.Source, SourceFile: in.SourceFile, CleaningStatus: status,
		CleaningErrors: notes, DuplicateOf: duplicateOf,
		ConsentAt: consentAt, CreatedAt: createdAt, UpdatedAt: updatedAt,
	}
	return out, nil
}

// ConsumeBulkIntakeLink atomically consumes an active single-use link and
// inserts the staged submission in the same transaction. If two submissions
// race, exactly one UPDATE matches; the other receives ErrIntakeLinkUnavailable.
func (s *Store) ConsumeBulkIntakeLink(ctx context.Context, tokenHash string, in BulkIntakeSubmissionInput) (BulkIntakeSubmission, error) {
	return s.consumeBulkIntakeLink(ctx, tokenHash, uuid.Nil, in)
}

// ConsumeBulkIntakeLinkByID atomically consumes an active link addressed by UUID.
func (s *Store) ConsumeBulkIntakeLinkByID(ctx context.Context, id uuid.UUID, in BulkIntakeSubmissionInput) (BulkIntakeSubmission, error) {
	return s.consumeBulkIntakeLink(ctx, "", id, in)
}

func (s *Store) consumeBulkIntakeLink(ctx context.Context, tokenHash string, id uuid.UUID, in BulkIntakeSubmissionInput) (BulkIntakeSubmission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var linkID, merchantID uuid.UUID
	if id != uuid.Nil {
		err = tx.QueryRow(ctx, `
			SELECT id, merchant_id FROM bulk_intake_links
			WHERE id=$1 AND status='active' AND expires_at > now()
			  AND (max_submissions = 0 OR submission_count < max_submissions)
			FOR UPDATE`, id).Scan(&linkID, &merchantID)
	} else {
		err = tx.QueryRow(ctx, `
			SELECT id, merchant_id FROM bulk_intake_links
			WHERE token_hash=$1 AND status='active' AND expires_at > now()
			  AND (max_submissions = 0 OR submission_count < max_submissions)
			FOR UPDATE`, tokenHash).Scan(&linkID, &merchantID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeSubmission{}, ErrIntakeLinkUnavailable
	}
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	in.ReportedGroupName = strings.TrimSpace(in.ReportedGroupName)
	if in.GroupID == uuid.Nil {
		if in.ReportedGroupName == "" || utf8.RuneCountInString(in.ReportedGroupName) > IntakeMaxReportedGroupNameLen {
			return BulkIntakeSubmission{}, ErrRecipientGroupInvalid
		}
		var groupID uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO merchant_recipient_groups AS existing(merchant_id, title)
			VALUES($1,$2)
			ON CONFLICT (merchant_id, lower(btrim(title)))
			DO UPDATE SET title=existing.title
			RETURNING id`, merchantID, in.ReportedGroupName).Scan(&groupID)
		if err != nil {
			return BulkIntakeSubmission{}, err
		}
		in.GroupID = groupID
	} else if in.ReportedGroupName != "" {
		return BulkIntakeSubmission{}, ErrRecipientGroupInvalid
	}
	var validatedGroupID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM merchant_recipient_groups
		WHERE id=$1 AND merchant_id=$2 FOR KEY SHARE`, in.GroupID, merchantID).Scan(&validatedGroupID)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeSubmission{}, ErrRecipientGroupInvalid
	}
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	var updatedID uuid.UUID
	err = tx.QueryRow(ctx, `
		UPDATE bulk_intake_links
		SET submission_count = submission_count + 1,
		    consumed_at = CASE WHEN max_submissions > 0 AND submission_count + 1 >= max_submissions THEN now() ELSE consumed_at END,
		    status = CASE WHEN max_submissions > 0 AND submission_count + 1 >= max_submissions THEN 'used' ELSE status END
		WHERE id=$1 AND status='active' AND expires_at > now()
		  AND (max_submissions = 0 OR submission_count < max_submissions)
		RETURNING id`, linkID).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeSubmission{}, ErrIntakeLinkUnavailable
	}
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	sub, err := s.insertIntakeSubmissionTx(ctx, tx, merchantID, &linkID, in)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BulkIntakeSubmission{}, err
	}
	return sub, nil
}

func groupUUIDPointer(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// CreateBulkIntakeSubmission stages one upload row (CSV/XLSX) with no link.
func (s *Store) CreateBulkIntakeSubmission(ctx context.Context, merchantID uuid.UUID, in BulkIntakeSubmissionInput) (BulkIntakeSubmission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sub, err := s.insertIntakeSubmissionTx(ctx, tx, merchantID, nil, in)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BulkIntakeSubmission{}, err
	}
	return sub, nil
}

// ListBulkIntakeSubmissions returns the merchant's staging queue, optionally
// filtered by cleaning status.
func (s *Store) ListBulkIntakeSubmissions(ctx context.Context, merchantID uuid.UUID, status string, linkID uuid.UUID, limit, offset int) ([]BulkIntakeSubmission, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+intakeSubmissionColumns+`
		FROM bulk_intake_submissions
		WHERE merchant_id=$1 AND ($2 = '' OR cleaning_status=$2)
		  AND ($3::uuid IS NULL OR link_id=$3)
		ORDER BY created_at DESC
		LIMIT $4 OFFSET $5`, merchantID, strings.TrimSpace(status), nullableUUID(linkID), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BulkIntakeSubmission
	for rows.Next() {
		sub, err := s.scanIntakeSubmission(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// BulkIntakeSubmissionsForExport returns matching staged submissions with
// identity fields decrypted for the records-role Excel download.
func (s *Store) BulkIntakeSubmissionsForExport(ctx context.Context, merchantID uuid.UUID, status string, linkID uuid.UUID, limit int) ([]BulkIntakeSubmission, error) {
	if limit <= 0 || limit > 50000 {
		limit = 50000
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+intakeSubmissionColumns+`
		FROM bulk_intake_submissions
		WHERE merchant_id=$1 AND ($2 = '' OR cleaning_status=$2)
		  AND ($3::uuid IS NULL OR link_id=$3)
		ORDER BY created_at DESC
		LIMIT $4`, merchantID, strings.TrimSpace(status), nullableUUID(linkID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BulkIntakeSubmission
	for rows.Next() {
		sub, err := s.scanIntakeSubmission(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// BulkIntakeSubmissionByID returns one staged submission with identity fields
// decrypted for the records reviewer.
func (s *Store) BulkIntakeSubmissionByID(ctx context.Context, merchantID, id uuid.UUID) (BulkIntakeSubmission, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+intakeSubmissionColumns+`
		FROM bulk_intake_submissions
		WHERE id=$1 AND merchant_id=$2`, id, merchantID)
	sub, err := s.scanIntakeSubmission(row, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeSubmission{}, ErrIntakeSubmissionNotFound
	}
	return sub, err
}

func validateStagedRecipient(in BulkRecipientInput) error {
	required := []struct {
		name  string
		value string
	}{
		{"phone number", in.PhoneE164},
		{"name", in.DisplayName},
		{"BVN", in.BVN},
		{"NIN", in.NIN},
		{"VIN", in.VIN},
		{"account number", in.AccountNumber},
		{"bank", in.BankCode},
		{"account name", in.AccountName},
		{"state", in.State},
		{"LGA", in.LGA},
		{"ward", in.Ward},
		{"polling unit", in.PollingUnit},
	}
	for _, field := range required {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%w: %s is required", ErrIntakeSubmissionInvalid, field.name)
		}
	}
	for _, cap := range []struct {
		name  string
		value string
		limit int
	}{
		{"name", in.DisplayName, 120},
		{"account name", in.AccountName, 120},
		{"state", in.State, 120},
		{"LGA", in.LGA, 120},
		{"ward", in.Ward, 120},
		{"polling unit", in.PollingUnit, 120},
	} {
		if len(cap.value) > cap.limit {
			return fmt.Errorf("%w: %s is too long", ErrIntakeSubmissionInvalid, cap.name)
		}
	}
	in.PhoneE164 = domain.CanonicalE164Phone(strings.TrimSpace(in.PhoneE164))
	if !intakeStagedPhone.MatchString(in.PhoneE164) {
		return fmt.Errorf("%w: phone number is not a valid Nigerian number", ErrIntakeSubmissionInvalid)
	}
	if len(in.BVN) != 11 || !intakeStagedDigits.MatchString(in.BVN) {
		return fmt.Errorf("%w: BVN must be exactly 11 digits", ErrIntakeSubmissionInvalid)
	}
	if len(in.NIN) != 11 || !intakeStagedDigits.MatchString(in.NIN) {
		return fmt.Errorf("%w: NIN must be exactly 11 digits", ErrIntakeSubmissionInvalid)
	}
	vin := strings.ToUpper(strings.TrimSpace(in.VIN))
	if !intakeStagedVIN.MatchString(vin) {
		return fmt.Errorf("%w: VIN must be 13 to 19 letters and digits", ErrIntakeSubmissionInvalid)
	}
	if len(in.AccountNumber) != 10 || !intakeStagedDigits.MatchString(in.AccountNumber) {
		return fmt.Errorf("%w: account number must be exactly 10 digits", ErrIntakeSubmissionInvalid)
	}
	return nil
}

// PromoteBulkIntakeSubmission moves a reviewed staging row into center_users
// in one transaction. The promoted recipient is always unverified; only the
// existing verification action makes it payable. When the phone already
// belongs to a recipient, confirmOverwrite must be set explicitly (the upsert
// resets verification on the existing row).
func (s *Store) PromoteBulkIntakeSubmission(ctx context.Context, merchantID, submissionID, memberID uuid.UUID, note, bankCode string, confirmOverwrite bool) (BulkRecipient, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BulkRecipient{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row := tx.QueryRow(ctx, `
		SELECT `+intakeSubmissionColumns+`
		FROM bulk_intake_submissions
		WHERE id=$1 AND merchant_id=$2
		FOR UPDATE`, submissionID, merchantID)
	sub, err := s.scanIntakeSubmission(row, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkRecipient{}, ErrIntakeSubmissionNotFound
	}
	if err != nil {
		return BulkRecipient{}, err
	}
	if sub.CleaningStatus == IntakeStatusPromoted || sub.CleaningStatus == IntakeStatusRejected {
		return BulkRecipient{}, ErrIntakeSubmissionClosed
	}

	bankName := sub.BankName
	selectedCode := strings.TrimSpace(bankCode)
	bankCodeToCheck := selectedCode
	if bankCodeToCheck == "" {
		bankCodeToCheck = strings.TrimSpace(sub.BankCode)
	}
	if bankCodeToCheck == "" {
		return BulkRecipient{}, ErrIntakeBankRequired
	}
	var canonicalBankName string
	err = tx.QueryRow(ctx, `
		SELECT name FROM bank_directory WHERE active=true AND code=$1`, bankCodeToCheck).Scan(&canonicalBankName)
	if errors.Is(err, pgx.ErrNoRows) {
		if selectedCode != "" {
			return BulkRecipient{}, fmt.Errorf("%w: selected bank is not in the bank directory", ErrIntakeSubmissionInvalid)
		}
		return BulkRecipient{}, fmt.Errorf("%w: the stored bank is no longer in the bank directory; select a bank", ErrIntakeBankRequired)
	}
	if err != nil {
		return BulkRecipient{}, err
	}
	sub.BankCode = bankCodeToCheck
	bankName = canonicalBankName

	var existingID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM center_users
		WHERE merchant_id=$1 AND phone_e164=$2
		FOR UPDATE`, merchantID, sub.PhoneE164).Scan(&existingID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return BulkRecipient{}, err
	}
	if existingID != uuid.Nil && !confirmOverwrite {
		return BulkRecipient{}, ErrIntakeDuplicateNeedsConfirm
	}

	in := BulkRecipientInput{
		GroupID:       sub.GroupID,
		PhoneE164:     sub.PhoneE164,
		DisplayName:   sub.DisplayName,
		CenterID:      sub.CenterID,
		Source:        sub.Source,
		SourceFile:    sub.SourceFile,
		BVN:           sub.BVN,
		NIN:           sub.NIN,
		VIN:           sub.VIN,
		AccountNumber: sub.AccountNumber,
		BankName:      bankName,
		BankCode:      sub.BankCode,
		AccountName:   sub.AccountName,
		State:         sub.State,
		LGA:           sub.LGA,
		Ward:          sub.Ward,
		PollingUnit:   sub.PollingUnit,
	}
	if sub.LinkID != nil {
		in.Source = "public_form"
		in.SourceFile = "intake:" + sub.LinkID.String()
	}
	in, err = normalizeRecipientInput(in)
	if err != nil {
		return BulkRecipient{}, fmt.Errorf("%w: %v", ErrIntakeSubmissionInvalid, err)
	}
	if err := validateStagedRecipient(in); err != nil {
		return BulkRecipient{}, err
	}
	recipientID, err := s.upsertBulkRecipientTx(ctx, tx, merchantID, in)
	if err != nil {
		return BulkRecipient{}, err
	}
	var member any
	if memberID != uuid.Nil {
		member = memberID
	}
	_, err = tx.Exec(ctx, `
		UPDATE bulk_intake_submissions
		SET cleaning_status='promoted', promoted_recipient_id=$3,
		    reviewed_by_member=$4, reviewed_at=now(), review_note=$5, updated_at=now()
		WHERE id=$1 AND merchant_id=$2`,
		submissionID, merchantID, recipientID, member, truncateBulkText(note))
	if err != nil {
		return BulkRecipient{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BulkRecipient{}, err
	}
	return s.BulkRecipientByID(ctx, merchantID, recipientID)
}

// RejectBulkIntakeSubmission closes a staged submission without promoting it.
// CreatePendingIntakeConfirmation stores sealed form data while the recipient
// re-enters their VIN. It does not consume the link.
func (s *Store) CreatePendingIntakeConfirmation(ctx context.Context, linkID, merchantID uuid.UUID, input BulkIntakeSubmissionInput) (uuid.UUID, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return uuid.Nil, err
	}
	sealed, err := s.sealValue(data)
	if err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO bulk_intake_pending_confirmations (link_id, merchant_id, pending_data, expires_at)
		VALUES ($1, $2, $3, now() + interval '15 minutes')
		RETURNING id`, linkID, merchantID, sealed).Scan(&id)
	return id, err
}

// GetPendingIntakeConfirmation returns the pending record and its sealed data.
func (s *Store) GetPendingIntakeConfirmation(ctx context.Context, id uuid.UUID) (BulkIntakePendingConfirmation, BulkIntakeSubmissionInput, error) {
	var row BulkIntakePendingConfirmation
	var sealed string
	err := s.pool.QueryRow(ctx, `
		SELECT id, link_id, merchant_id, pending_data, attempts, max_attempts, expires_at
		FROM bulk_intake_pending_confirmations
		WHERE id=$1 AND expires_at > now()`, id).Scan(
		&row.ID, &row.LinkID, &row.MerchantID, &sealed, &row.Attempts, &row.MaxAttempts, &row.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakePendingConfirmation{}, BulkIntakeSubmissionInput{}, ErrIntakeConfirmationNotFound
	}
	if err != nil {
		return BulkIntakePendingConfirmation{}, BulkIntakeSubmissionInput{}, err
	}
	raw, err := s.openValue(sealed)
	if err != nil {
		return BulkIntakePendingConfirmation{}, BulkIntakeSubmissionInput{}, err
	}
	var input BulkIntakeSubmissionInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return BulkIntakePendingConfirmation{}, BulkIntakeSubmissionInput{}, err
	}
	return row, input, nil
}

// ConfirmPendingIntakeVIN compares the re-entered VIN and, on a match, consumes
// the link and stages the submission. A mismatch increments attempts.
func (s *Store) ConfirmPendingIntakeVIN(ctx context.Context, pendingID uuid.UUID, submittedVIN string) (BulkIntakeSubmission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var linkID, merchantID uuid.UUID
	var sealed string
	var attempts, maxAttempts int
	var expiresAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT link_id, merchant_id, pending_data, attempts, max_attempts, expires_at
		FROM bulk_intake_pending_confirmations
		WHERE id=$1 FOR UPDATE`, pendingID).Scan(&linkID, &merchantID, &sealed, &attempts, &maxAttempts, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkIntakeSubmission{}, ErrIntakeConfirmationNotFound
	}
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	if time.Now().After(expiresAt) {
		_, _ = tx.Exec(ctx, `DELETE FROM bulk_intake_pending_confirmations WHERE id=$1`, pendingID)
		return BulkIntakeSubmission{}, ErrIntakeConfirmationNotFound
	}
	if attempts >= maxAttempts {
		_, _ = tx.Exec(ctx, `DELETE FROM bulk_intake_pending_confirmations WHERE id=$1`, pendingID)
		return BulkIntakeSubmission{}, ErrIntakeConfirmationAttemptsExhausted
	}
	raw, err := s.openValue(sealed)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	var input BulkIntakeSubmissionInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return BulkIntakeSubmission{}, err
	}
	canonicalSubmitted := strings.ToUpper(strings.TrimSpace(strings.ReplaceAll(submittedVIN, " ", "")))
	canonicalOriginal := strings.ToUpper(strings.TrimSpace(strings.ReplaceAll(input.VIN, " ", "")))
	if canonicalSubmitted != canonicalOriginal {
		_, _ = tx.Exec(ctx, `UPDATE bulk_intake_pending_confirmations SET attempts=attempts+1 WHERE id=$1`, pendingID)
		_ = tx.Commit(ctx)
		return BulkIntakeSubmission{}, ErrIntakeConfirmationMismatch
	}
	sub, err := s.consumeBulkIntakeLink(ctx, "", linkID, input)
	if err != nil {
		return BulkIntakeSubmission{}, err
	}
	_, _ = tx.Exec(ctx, `DELETE FROM bulk_intake_pending_confirmations WHERE id=$1`, pendingID)
	if err := tx.Commit(ctx); err != nil {
		return BulkIntakeSubmission{}, err
	}
	return sub, nil
}

func (s *Store) RejectBulkIntakeSubmission(ctx context.Context, merchantID, submissionID, memberID uuid.UUID, note string) error {
	var member any
	if memberID != uuid.Nil {
		member = memberID
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE bulk_intake_submissions
		SET cleaning_status='rejected', reviewed_by_member=$3, reviewed_at=now(),
		    review_note=$4, updated_at=now()
		WHERE id=$1 AND merchant_id=$2 AND cleaning_status NOT IN ('promoted','rejected')`,
		submissionID, merchantID, member, truncateBulkText(note))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIntakeSubmissionClosed
	}
	return nil
}

// SweepBulkIntake marks due links expired and deletes staging rows older than
// the retention window. It never touches promoted center_users records.
func (s *Store) SweepBulkIntake(ctx context.Context, now time.Time, retention time.Duration) (int64, int64, error) {
	if retention <= 0 {
		retention = 30 * 24 * time.Hour
	}
	expired, err := s.pool.Exec(ctx, `
		UPDATE bulk_intake_links SET status='expired'
		WHERE status='active' AND expires_at <= $1`, now)
	if err != nil {
		return 0, 0, err
	}
	deleted, err := s.pool.Exec(ctx, `
		DELETE FROM bulk_intake_submissions WHERE created_at < $1`, now.Add(-retention))
	if err != nil {
		return expired.RowsAffected(), 0, err
	}
	return expired.RowsAffected(), deleted.RowsAffected(), nil
}
