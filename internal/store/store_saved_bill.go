package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SavedBillView is a reusable bill identity. It deliberately carries no
// provider token and no cached amount: repayment refreshes both from the
// provider before the customer confirms.
type SavedBillView struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	Provider      string
	CategoryID    int
	CategoryName  string
	BillerID      int
	BillerName    string
	ItemID        string
	ItemName      string
	PaymentCode   string
	CustomerID    string
	CustomerName  string
	CustomerField string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// UpsertSavedBill stores a fulfilled bill once per user/provider/item/customer.
// A repeated successful payment refreshes the readable labels instead of
// creating a second row.
func (s *Store) UpsertSavedBill(ctx context.Context, bill SavedBillView) (SavedBillView, error) {
	if bill.UserID == uuid.Nil {
		return SavedBillView{}, fmt.Errorf("saved bill user is required")
	}
	customerID := strings.TrimSpace(bill.CustomerID)
	if customerID == "" {
		return SavedBillView{}, fmt.Errorf("saved bill customer is required")
	}
	paymentCode := strings.TrimSpace(bill.PaymentCode)
	if paymentCode == "" {
		return SavedBillView{}, fmt.Errorf("saved bill payment code is required")
	}
	provider := strings.TrimSpace(bill.Provider)
	if provider == "" {
		provider = "interswitch"
	}
	id := bill.ID
	if id == uuid.Nil {
		id = uuid.New()
	}
	var view SavedBillView
	err := s.pool.QueryRow(ctx, `
		INSERT INTO saved_bill_payments (
			id, user_id, provider, category_id, category_name, biller_id, biller_name,
			item_id, item_name, payment_code, customer_id, customer_name, customer_field
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (user_id, provider, payment_code, lower(customer_id)) DO UPDATE SET
			category_id = EXCLUDED.category_id,
			category_name = EXCLUDED.category_name,
			biller_id = EXCLUDED.biller_id,
			biller_name = EXCLUDED.biller_name,
			item_id = EXCLUDED.item_id,
			item_name = EXCLUDED.item_name,
			customer_name = EXCLUDED.customer_name,
			customer_field = EXCLUDED.customer_field,
			updated_at = now()
		RETURNING id,user_id,provider,category_id,category_name,biller_id,biller_name,item_id,item_name,
		          payment_code,customer_id,customer_name,customer_field,created_at,updated_at`,
		id, bill.UserID, provider, bill.CategoryID, bill.CategoryName, bill.BillerID, bill.BillerName,
		bill.ItemID, bill.ItemName, paymentCode, customerID, bill.CustomerName, bill.CustomerField,
	).Scan(
		&view.ID, &view.UserID, &view.Provider, &view.CategoryID, &view.CategoryName, &view.BillerID, &view.BillerName,
		&view.ItemID, &view.ItemName, &view.PaymentCode, &view.CustomerID, &view.CustomerName, &view.CustomerField,
		&view.CreatedAt, &view.UpdatedAt,
	)
	if err != nil {
		return SavedBillView{}, fmt.Errorf("upsert saved bill: %w", err)
	}
	return view, nil
}

// ListSavedBills returns the customer's most recently used bills, capped at
// limit so the UI can never grow into an unbounded history.
func (s *Store) ListSavedBills(ctx context.Context, userID uuid.UUID, limit int) ([]SavedBillView, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id,user_id,provider,category_id,category_name,biller_id,biller_name,item_id,item_name,
		       payment_code,customer_id,customer_name,customer_field,created_at,updated_at
		FROM saved_bill_payments WHERE user_id=$1 ORDER BY updated_at DESC, created_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SavedBillView, 0, limit)
	for rows.Next() {
		var view SavedBillView
		if err := rows.Scan(
			&view.ID, &view.UserID, &view.Provider, &view.CategoryID, &view.CategoryName, &view.BillerID, &view.BillerName,
			&view.ItemID, &view.ItemName, &view.PaymentCode, &view.CustomerID, &view.CustomerName, &view.CustomerField,
			&view.CreatedAt, &view.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, rows.Err()
}

// SavedBillByID loads one saved bill scoped to its owner. A token from another
// user's page can never repay somebody else's bill.
func (s *Store) SavedBillByID(ctx context.Context, userID, id uuid.UUID) (SavedBillView, error) {
	var view SavedBillView
	err := s.pool.QueryRow(ctx, `
		SELECT id,user_id,provider,category_id,category_name,biller_id,biller_name,item_id,item_name,
		       payment_code,customer_id,customer_name,customer_field,created_at,updated_at
		FROM saved_bill_payments WHERE user_id=$1 AND id=$2`, userID, id,
	).Scan(
		&view.ID, &view.UserID, &view.Provider, &view.CategoryID, &view.CategoryName, &view.BillerID, &view.BillerName,
		&view.ItemID, &view.ItemName, &view.PaymentCode, &view.CustomerID, &view.CustomerName, &view.CustomerField,
		&view.CreatedAt, &view.UpdatedAt,
	)
	if err == pgx.ErrNoRows {
		return SavedBillView{}, fmt.Errorf("saved bill not found")
	}
	if err != nil {
		return SavedBillView{}, err
	}
	return view, nil
}
