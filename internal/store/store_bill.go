package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"whatsapp-payment-demo/internal/domain"
)

const maxBillProviderReconciliationAttempts = 12

type BillOrderView struct {
	ID                uuid.UUID
	UserID            uuid.UUID
	PaymentID         *uuid.UUID
	Channel           string
	Recipient         string
	CategoryID        int
	CategoryName      string
	BillerID          int
	BillerName        string
	ItemID            string
	ItemName          string
	PaymentCode       string
	CustomerID        string
	CustomerName      string
	AmountKobo        int64
	SurchargeKobo     int64
	TotalKobo         int64
	Currency          string
	IsAmountFixed     bool
	Status            domain.BillOrderStatus
	RequestCode       string
	Provider          string
	ProviderReference string
	ProviderToken     string
	FailureReason     string
	FulfilledAt       *time.Time
	CreatedAt         time.Time
}

func (s *Store) NextInterswitchRequestReference(ctx context.Context, prefix string) (string, error) {
	return s.NextInterswitchDataReference(ctx, prefix)
}

func (s *Store) CreateBillOrder(ctx context.Context, order BillOrderView) (BillOrderView, error) {
	id := uuid.New()
	code := strings.TrimSpace(order.RequestCode)
	if code == "" {
		var err error
		code, err = domain.NewBillRequestCode()
		if err != nil {
			return BillOrderView{}, err
		}
	} else {
		normalized, err := domain.NormalizeBillRequestCode(code)
		if err != nil {
			return BillOrderView{}, err
		}
		code = normalized
	}
	provider := strings.TrimSpace(order.Provider)
	if provider == "" {
		provider = "interswitch"
	}
	total := order.TotalKobo
	if total <= 0 {
		total = order.AmountKobo + order.SurchargeKobo
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO bill_orders (
			id, user_id, channel, recipient, category_id, category_name, biller_id, biller_name,
			item_id, item_name, payment_code, customer_id, customer_name, amount_kobo, surcharge_kobo, total_kobo,
			currency, is_amount_fixed, status, request_code, provider, provider_reference
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		id, order.UserID, order.Channel, order.Recipient, order.CategoryID, order.CategoryName, order.BillerID, order.BillerName,
		order.ItemID, order.ItemName, order.PaymentCode, order.CustomerID, order.CustomerName, order.AmountKobo, order.SurchargeKobo, total,
		strings.TrimSpace(order.Currency), order.IsAmountFixed, domain.BillOrderDraft, code, provider, strings.TrimSpace(order.ProviderReference),
	)
	if err != nil {
		return BillOrderView{}, fmt.Errorf("create bill order: %w", err)
	}
	return s.BillOrderByID(ctx, id)
}

func (s *Store) BillOrderByID(ctx context.Context, id uuid.UUID) (BillOrderView, error) {
	var view BillOrderView
	var paymentID *uuid.UUID
	var status string
	var fulfilledAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT id,user_id,payment_id,channel,recipient,category_id,category_name,biller_id,biller_name,item_id,item_name,payment_code,
		       customer_id,customer_name,amount_kobo,surcharge_kobo,total_kobo,currency,is_amount_fixed,status,request_code,provider,provider_reference,provider_token,failure_reason,fulfilled_at,created_at
		FROM bill_orders WHERE id=$1`, id,
	).Scan(&view.ID, &view.UserID, &paymentID, &view.Channel, &view.Recipient, &view.CategoryID, &view.CategoryName, &view.BillerID, &view.BillerName,
		&view.ItemID, &view.ItemName, &view.PaymentCode, &view.CustomerID, &view.CustomerName, &view.AmountKobo, &view.SurchargeKobo, &view.TotalKobo,
		&view.Currency, &view.IsAmountFixed, &status, &view.RequestCode, &view.Provider, &view.ProviderReference, &view.ProviderToken, &view.FailureReason, &fulfilledAt, &view.CreatedAt)
	if err != nil {
		return BillOrderView{}, err
	}
	view.PaymentID = paymentID
	view.Status = domain.BillOrderStatus(status)
	view.FulfilledAt = fulfilledAt
	return view, nil
}

func (s *Store) BillOrderByPaymentID(ctx context.Context, paymentID uuid.UUID) (BillOrderView, error) {
	var id uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM bill_orders WHERE payment_id=$1`, paymentID).Scan(&id); err != nil {
		return BillOrderView{}, err
	}
	return s.BillOrderByID(ctx, id)
}

func (s *Store) BillOrderByProviderReference(ctx context.Context, providerReference string) (BillOrderView, error) {
	var id uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM bill_orders WHERE provider_reference=$1 ORDER BY created_at DESC LIMIT 1`, strings.TrimSpace(providerReference)).Scan(&id); err != nil {
		return BillOrderView{}, err
	}
	return s.BillOrderByID(ctx, id)
}

func (s *Store) AttachBillOrderPayment(ctx context.Context, orderID, paymentID uuid.UUID) (BillOrderView, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return BillOrderView{}, err
	}
	defer tx.Rollback(ctx)
	var status string
	var existingPayment *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT status, payment_id FROM bill_orders WHERE id=$1 FOR UPDATE`, orderID).Scan(&status, &existingPayment); err != nil {
		return BillOrderView{}, err
	}
	if existingPayment != nil && *existingPayment != paymentID {
		return BillOrderView{}, fmt.Errorf("bill order already linked to a different payment")
	}
	if _, err := s.transitionBillOrderTx(ctx, tx, orderID, domain.BillOrderStatus(status), domain.BillOrderAwaitingPayment, "payment.attached", map[string]any{"payment_id": paymentID}, nil); err != nil {
		return BillOrderView{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE bill_orders SET payment_id=$2, updated_at=now() WHERE id=$1`, orderID, paymentID); err != nil {
		return BillOrderView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BillOrderView{}, err
	}
	return s.BillOrderByID(ctx, orderID)
}

func (s *Store) ClaimFulfillableBillOrders(ctx context.Context, limit int) ([]BillOrderView, error) {
	if limit <= 0 {
		limit = 20
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT b.id, b.status
		FROM bill_orders b
		JOIN payments p ON p.id=b.payment_id
		WHERE p.status='succeeded' AND (
			(b.status IN ('awaiting_payment','paid') AND (b.provider_next_check_at IS NULL OR b.provider_next_check_at <= now())) OR
			(b.status='processing' AND b.provider_reference<>'' AND (b.provider_next_check_at IS NULL OR b.provider_next_check_at <= now())) OR
			(b.status='fulfilling' AND b.provider_reference<>'' AND b.updated_at < now() - interval '5 minutes')
		)
		ORDER BY b.created_at
		FOR UPDATE SKIP LOCKED
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	type claimed struct {
		id     uuid.UUID
		status domain.BillOrderStatus
	}
	var items []claimed
	for rows.Next() {
		var it claimed
		var status string
		if err := rows.Scan(&it.id, &status); err != nil {
			rows.Close()
			return nil, err
		}
		it.status = domain.BillOrderStatus(status)
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	outIDs := make([]uuid.UUID, 0, len(items))
	for _, it := range items {
		switch it.status {
		case domain.BillOrderFulfilling:
			if _, err := tx.Exec(ctx, `UPDATE bill_orders SET updated_at=now() WHERE id=$1`, it.id); err != nil {
				return nil, fmt.Errorf("reclaim stale bill fulfilment %s: %w", it.id, err)
			}
		case domain.BillOrderReconciliation:
			if _, err := s.transitionBillOrderTx(ctx, tx, it.id, domain.BillOrderReconciliation, domain.BillOrderFulfilling, "bill.reconciliation.claim", nil, nil); err != nil {
				return nil, err
			}
		case domain.BillOrderAwaitingPayment:
			if _, err := s.transitionBillOrderTx(ctx, tx, it.id, domain.BillOrderAwaitingPayment, domain.BillOrderPaid, "payment.succeeded", nil, nil); err != nil {
				return nil, err
			}
			if _, err := s.transitionBillOrderTx(ctx, tx, it.id, domain.BillOrderPaid, domain.BillOrderFulfilling, "bill.fulfilment.claim", nil, nil); err != nil {
				return nil, err
			}
		case domain.BillOrderPaid:
			if _, err := s.transitionBillOrderTx(ctx, tx, it.id, domain.BillOrderPaid, domain.BillOrderFulfilling, "bill.fulfilment.claim", nil, nil); err != nil {
				return nil, err
			}
		default:
			// unknown/unclaimable status
			continue
		}
		outIDs = append(outIDs, it.id)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out := make([]BillOrderView, 0, len(outIDs))
	for _, id := range outIDs {
		view, err := s.BillOrderByID(ctx, id)
		if err == nil {
			out = append(out, view)
		}
	}
	return out, nil
}

func (s *Store) transitionBillOrderTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, from, to domain.BillOrderStatus, source string, detail map[string]any, now *time.Time) (domain.BillOrderStatus, error) {
	if from == to {
		return to, nil
	}
	if !domain.CanTransitionBillOrder(from, to) {
		return from, fmt.Errorf("invalid bill order transition %s -> %s", from, to)
	}
	payload, _ := json.Marshal(detail)
	if _, err := tx.Exec(ctx, `UPDATE bill_orders SET status=$2, updated_at=now(), fulfilled_at=CASE WHEN $2='fulfilled' THEN COALESCE($4, now()) ELSE fulfilled_at END WHERE id=$1`, id, to, payload, now); err != nil {
		return from, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO bill_order_events (bill_order_id, from_status, to_status, source, detail) VALUES ($1,$2,$3,$4,$5::jsonb)`, id, from, to, source, string(payload)); err != nil {
		return from, err
	}
	return to, nil
}

func (s *Store) CompleteBillOrderFulfilment(ctx context.Context, id uuid.UUID, target domain.BillOrderStatus, providerReference, providerToken, failureReason string) error {
	return s.completeBillOrder(ctx, id, target, providerReference, providerToken, failureReason, false, nil)
}

func (s *Store) DeferBillOrderFulfilment(ctx context.Context, id uuid.UUID, providerReference, failureReason string) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var current string
	var attempts int
	if err := tx.QueryRow(ctx, `SELECT status, provider_check_attempts FROM bill_orders WHERE id=$1 FOR UPDATE`, id).Scan(&current, &attempts); err != nil {
		return false, err
	}
	status := domain.BillOrderStatus(current)
	requiresManualReview := attempts+1 >= maxBillProviderReconciliationAttempts
	target := domain.BillOrderReconciliation
	if requiresManualReview {
		target = domain.BillOrderManualReview
	}
	next := time.Now().UTC().Add(billReconciliationBackoff(attempts + 1))
	if _, err := s.transitionBillOrderTx(ctx, tx, id, status, target, "fulfilment.deferred", map[string]any{"provider_reference": providerReference, "reason": failureReason, "attempts": attempts + 1}, nil); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE bill_orders SET provider_reference=CASE WHEN $2<>'' THEN $2 ELSE provider_reference END, failure_reason=$3, provider_check_attempts=$4, provider_next_check_at=$5, updated_at=now() WHERE id=$1`, id, strings.TrimSpace(providerReference), strings.TrimSpace(failureReason), attempts+1, next); err != nil {
		return false, err
	}
	return requiresManualReview, tx.Commit(ctx)
}

func billReconciliationBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 2 * time.Minute
	case attempt == 2:
		return 5 * time.Minute
	case attempt == 3:
		return 15 * time.Minute
	case attempt == 4:
		return 30 * time.Minute
	default:
		return time.Hour
	}
}

func (s *Store) completeBillOrder(ctx context.Context, id uuid.UUID, target domain.BillOrderStatus, providerReference, providerToken, failureReason string, manual bool, now *time.Time) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current string
	if err := tx.QueryRow(ctx, `SELECT status FROM bill_orders WHERE id=$1 FOR UPDATE`, id).Scan(&current); err != nil {
		return err
	}
	status := domain.BillOrderStatus(current)
	if status == target {
		return tx.Commit(ctx)
	}
	source := "fulfilment.completed"
	if manual {
		source = "admin.override"
	}
	if _, err := s.transitionBillOrderTx(ctx, tx, id, status, target, source, map[string]any{"provider_reference": providerReference, "failure_reason": failureReason, "manual": manual, "has_token": strings.TrimSpace(providerToken) != ""}, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE bill_orders SET provider_reference=CASE WHEN $2<>'' THEN $2 ELSE provider_reference END, provider_token=CASE WHEN $3<>'' THEN $3 ELSE provider_token END, failure_reason=$4, provider_next_check_at=NULL, updated_at=now() WHERE id=$1`, id, strings.TrimSpace(providerReference), strings.TrimSpace(providerToken), strings.TrimSpace(failureReason)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ApplyBillOrderProviderStatus(ctx context.Context, providerReference string, target domain.BillOrderStatus, providerToken, message string) (BillOrderView, bool, error) {
	providerReference = strings.TrimSpace(providerReference)
	if providerReference == "" {
		return BillOrderView{}, false, fmt.Errorf("provider reference is required")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return BillOrderView{}, false, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var current string
	err = tx.QueryRow(ctx, `SELECT id,status FROM bill_orders WHERE provider_reference=$1 ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, providerReference).Scan(&id, &current)
	if err != nil {
		if err == pgx.ErrNoRows {
			return BillOrderView{}, false, nil
		}
		return BillOrderView{}, false, err
	}
	status := domain.BillOrderStatus(current)
	if status == target {
		_ = tx.Commit(ctx)
		view, err := s.BillOrderByID(ctx, id)
		return view, err == nil, err
	}
	if !domain.CanTransitionBillOrder(status, target) {
		_ = tx.Commit(ctx)
		view, err := s.BillOrderByID(ctx, id)
		return view, false, err
	}
	if _, err := s.transitionBillOrderTx(ctx, tx, id, status, target, "provider.status", map[string]any{"provider_reference": providerReference, "message": message, "has_token": strings.TrimSpace(providerToken) != ""}, nil); err != nil {
		return BillOrderView{}, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE bill_orders SET provider_reference=$2, provider_token=CASE WHEN $3<>'' THEN $3 ELSE provider_token END, failure_reason=$4, provider_next_check_at=NULL, updated_at=now() WHERE id=$1`, id, providerReference, strings.TrimSpace(providerToken), strings.TrimSpace(message)); err != nil {
		return BillOrderView{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BillOrderView{}, false, err
	}
	view, err := s.BillOrderByID(ctx, id)
	return view, true, err
}

func (s *Store) MarkBillOrderPaidByPaymentID(ctx context.Context, paymentID uuid.UUID) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var status string
	if err := tx.QueryRow(ctx, `SELECT id,status FROM bill_orders WHERE payment_id=$1 FOR UPDATE`, paymentID).Scan(&id, &status); err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return err
	}
	if domain.BillOrderStatus(status) != domain.BillOrderAwaitingPayment {
		return tx.Commit(ctx)
	}
	if _, err := s.transitionBillOrderTx(ctx, tx, id, domain.BillOrderAwaitingPayment, domain.BillOrderPaid, "payment.succeeded", map[string]any{"payment_id": paymentID}, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
