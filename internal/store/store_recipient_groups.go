package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrRecipientGroupNotFound = errors.New("recipient group not found")
	ErrRecipientGroupInvalid  = errors.New("select a valid recipient group")
	ErrRecipientGroupNotEmpty = errors.New("recipient group must be unowned and have no recipients or submissions")
)

func nullableRecipientGroup(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

// RecipientGroup is a merchant-owned label used to organize recipients.
type RecipientGroup struct {
	ID         uuid.UUID
	MerchantID uuid.UUID
	Title      string
	LeaderName string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func scanRecipientGroup(row pgx.Row) (RecipientGroup, error) {
	var group RecipientGroup
	err := row.Scan(&group.ID, &group.MerchantID, &group.Title, &group.LeaderName, &group.CreatedAt, &group.UpdatedAt)
	return group, err
}

// ListRecipientGroups returns a merchant's groups in case-insensitive title order.
func (s *Store) ListRecipientGroups(ctx context.Context, merchantID uuid.UUID) ([]RecipientGroup, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT g.id, g.merchant_id, g.title, COALESCE(l.name,''), g.created_at, g.updated_at
		FROM merchant_recipient_groups g
		LEFT JOIN group_leaders l ON l.id = g.leader_id
		WHERE g.merchant_id=$1
		ORDER BY lower(g.title), g.id`, merchantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []RecipientGroup
	for rows.Next() {
		group, err := scanRecipientGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

// CreateRecipientGroup adds a normalized title for one merchant.
func (s *Store) CreateRecipientGroup(ctx context.Context, merchantID uuid.UUID, title string) (RecipientGroup, error) {
	title = strings.TrimSpace(title)
	return scanRecipientGroup(s.pool.QueryRow(ctx, `
		INSERT INTO merchant_recipient_groups(merchant_id, title)
		VALUES($1,$2)
		RETURNING id, merchant_id, title, '', created_at, updated_at`, merchantID, title))
}

// RenameRecipientGroup changes a group only when it belongs to the merchant.
func (s *Store) RenameRecipientGroup(ctx context.Context, merchantID, id uuid.UUID, title string) (RecipientGroup, error) {
	title = strings.TrimSpace(title)
	group, err := scanRecipientGroup(s.pool.QueryRow(ctx, `
		UPDATE merchant_recipient_groups SET title=$3, updated_at=now()
		WHERE merchant_id=$1 AND id=$2
		RETURNING id, merchant_id, title, '', created_at, updated_at`, merchantID, id, title))
	if errors.Is(err, pgx.ErrNoRows) {
		return RecipientGroup{}, ErrRecipientGroupNotFound
	}
	return group, err
}

// DeleteRecipientGroup removes only an unowned group with no recipients or submissions.
func (s *Store) DeleteRecipientGroup(ctx context.Context, merchantID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM merchant_recipient_groups g
		WHERE g.merchant_id=$1 AND g.id=$2 AND g.leader_id IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM center_users cu
			WHERE cu.merchant_id=g.merchant_id AND cu.group_id=g.id
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM bulk_intake_submissions bis
			WHERE bis.merchant_id=g.merchant_id AND bis.group_id=g.id
		  )`, merchantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM merchant_recipient_groups WHERE merchant_id=$1 AND id=$2
		)`, merchantID, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrRecipientGroupNotFound
		}
		return ErrRecipientGroupNotEmpty
	}
	return nil
}
