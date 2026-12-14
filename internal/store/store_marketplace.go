package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type MerchantStorefront struct {
	MerchantID   uuid.UUID
	DisplayName  string
	Category     string
	Description  string
	City         string
	WhatsApp     string
	WebsiteURL   string
	InstagramURL string
	XURL         string
	FacebookURL  string
	TikTokURL    string
	UpdatedAt    time.Time
}

type MerchantMarketplacePlacement struct {
	MerchantID      uuid.UUID
	Status          string
	FeaturedRank    int
	FeaturedSection string
	Badge           string
	Reason          string
	UpdatedBy       *uuid.UUID
	UpdatedAt       time.Time
}

type MerchantMarketplacePlacementEvent struct {
	ID         int64
	MerchantID uuid.UUID
	FromStatus string
	ToStatus   string
	Reason     string
	ActorEmail string
	CreatedAt  time.Time
}

type MerchantProduct struct {
	ID              uuid.UUID
	MerchantID      uuid.UUID
	Name            string
	Description     string
	Category        string
	PriceKobo       int64
	Currency        string
	Availability    string
	StockQty        *int
	ImageURL        string
	Status          string
	RejectionReason string
	SubmittedAt     *time.Time
	ReviewedAt      *time.Time
	ReviewedBy      *uuid.UUID
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type MerchantProductEvent struct {
	ID         int64
	ProductID  uuid.UUID
	FromStatus string
	ToStatus   string
	Note       string
	ActorEmail string
	ActorKind  string
	CreatedAt  time.Time
}

type MerchantMarketplaceRow struct {
	MerchantID        uuid.UUID
	MerchantName      string
	Category          string
	City              string
	PlacementStatus   string
	FeaturedRank      int
	FeaturedSection   string
	Badge             string
	PlacementReason   string
	PlacementUpdated  time.Time
	ApprovedProducts  int
	HasStorefront     bool
}

type ProductApprovalRow struct {
	Product      MerchantProduct
	MerchantName string
	MerchantID   uuid.UUID
}

func (s *Store) GetMerchantStorefront(ctx context.Context, merchantID uuid.UUID) (MerchantStorefront, error) {
	var sf MerchantStorefront
	err := s.pool.QueryRow(ctx, `
		SELECT merchant_id, display_name, category, description, city, whatsapp,
		       website_url, instagram_url, x_url, facebook_url, tiktok_url, updated_at
		FROM merchant_storefronts WHERE merchant_id=$1`, merchantID).Scan(
		&sf.MerchantID, &sf.DisplayName, &sf.Category, &sf.Description, &sf.City, &sf.WhatsApp,
		&sf.WebsiteURL, &sf.InstagramURL, &sf.XURL, &sf.FacebookURL, &sf.TikTokURL, &sf.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// Return empty profile seeded from merchant name/category.
		m, mErr := s.MerchantByID(ctx, merchantID)
		if mErr != nil {
			return MerchantStorefront{MerchantID: merchantID}, nil
		}
		return MerchantStorefront{MerchantID: merchantID, DisplayName: m.Name, Category: m.Category, Description: m.Description, UpdatedAt: time.Now().UTC()}, nil
	}
	return sf, err
}

func (s *Store) UpsertMerchantStorefront(ctx context.Context, sf MerchantStorefront) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO merchant_storefronts (
			merchant_id, display_name, category, description, city, whatsapp,
			website_url, instagram_url, x_url, facebook_url, tiktok_url, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())
		ON CONFLICT (merchant_id) DO UPDATE SET
			display_name=EXCLUDED.display_name,
			category=EXCLUDED.category,
			description=EXCLUDED.description,
			city=EXCLUDED.city,
			whatsapp=EXCLUDED.whatsapp,
			website_url=EXCLUDED.website_url,
			instagram_url=EXCLUDED.instagram_url,
			x_url=EXCLUDED.x_url,
			facebook_url=EXCLUDED.facebook_url,
			tiktok_url=EXCLUDED.tiktok_url,
			updated_at=now()`,
		sf.MerchantID, strings.TrimSpace(sf.DisplayName), strings.TrimSpace(sf.Category), strings.TrimSpace(sf.Description),
		strings.TrimSpace(sf.City), strings.TrimSpace(sf.WhatsApp), strings.TrimSpace(sf.WebsiteURL), strings.TrimSpace(sf.InstagramURL),
		strings.TrimSpace(sf.XURL), strings.TrimSpace(sf.FacebookURL), strings.TrimSpace(sf.TikTokURL))
	return err
}

func (s *Store) GetMerchantMarketplacePlacement(ctx context.Context, merchantID uuid.UUID) (MerchantMarketplacePlacement, error) {
	var p MerchantMarketplacePlacement
	err := s.pool.QueryRow(ctx, `
		SELECT merchant_id, status, featured_rank, featured_section, badge, reason, updated_by, updated_at
		FROM merchant_marketplace_placements WHERE merchant_id=$1`, merchantID).Scan(
		&p.MerchantID, &p.Status, &p.FeaturedRank, &p.FeaturedSection, &p.Badge, &p.Reason, &p.UpdatedBy, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MerchantMarketplacePlacement{MerchantID: merchantID, Status: "not_listed", UpdatedAt: time.Now().UTC()}, nil
	}
	return p, err
}

func (s *Store) ListMerchantMarketplacePlacements(ctx context.Context) ([]MerchantMarketplaceRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.name, COALESCE(sf.category, m.category, ''), COALESCE(sf.city, ''),
		       COALESCE(p.status, 'not_listed'), COALESCE(p.featured_rank, 0), COALESCE(p.featured_section, ''),
		       COALESCE(p.badge, ''), COALESCE(p.reason, ''), COALESCE(p.updated_at, m.created_at),
		       COALESCE((SELECT COUNT(*) FROM merchant_products mp WHERE mp.merchant_id=m.id AND mp.status='approved'), 0),
		       (sf.merchant_id IS NOT NULL)
		FROM merchants m
		LEFT JOIN merchant_storefronts sf ON sf.merchant_id = m.id
		LEFT JOIN merchant_marketplace_placements p ON p.merchant_id = m.id
		ORDER BY CASE COALESCE(p.status,'not_listed') WHEN 'featured' THEN 0 WHEN 'listed' THEN 1 WHEN 'suspended' THEN 2 ELSE 3 END,
		         COALESCE(p.featured_rank, 0), m.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MerchantMarketplaceRow
	for rows.Next() {
		var r MerchantMarketplaceRow
		if err := rows.Scan(&r.MerchantID, &r.MerchantName, &r.Category, &r.City, &r.PlacementStatus, &r.FeaturedRank, &r.FeaturedSection, &r.Badge, &r.PlacementReason, &r.PlacementUpdated, &r.ApprovedProducts, &r.HasStorefront); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertMerchantMarketplacePlacement(ctx context.Context, merchantID uuid.UUID, status string, featuredRank int, featuredSection, badge, reason string, actorAdminID uuid.UUID, actorEmail string) error {
	status = strings.TrimSpace(status)
	switch status {
	case "not_listed", "listed", "featured", "suspended":
	default:
		return errors.New("invalid placement status")
	}
	reason = strings.TrimSpace(reason)
	if (status == "not_listed" || status == "suspended") && reason == "" {
		return errors.New("reason is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var fromStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM merchant_marketplace_placements WHERE merchant_id=$1`, merchantID).Scan(&fromStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		fromStatus = "not_listed"
	} else if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO merchant_marketplace_placements (merchant_id, status, featured_rank, featured_section, badge, reason, updated_by, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,now())
		ON CONFLICT (merchant_id) DO UPDATE SET
			status=EXCLUDED.status, featured_rank=EXCLUDED.featured_rank, featured_section=EXCLUDED.featured_section,
			badge=EXCLUDED.badge, reason=EXCLUDED.reason, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		merchantID, status, featuredRank, strings.TrimSpace(featuredSection), strings.TrimSpace(badge), reason, actorAdminID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO merchant_marketplace_placement_events (merchant_id, from_status, to_status, reason, actor_email)
		VALUES ($1,$2,$3,$4,$5)`, merchantID, fromStatus, status, reason, strings.TrimSpace(actorEmail))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListMarketplacePlacementEvents(ctx context.Context, merchantID uuid.UUID, limit int) ([]MerchantMarketplacePlacementEvent, error) {
	if limit <= 0 { limit = 20 }
	rows, err := s.pool.Query(ctx, `
		SELECT id, merchant_id, from_status, to_status, reason, actor_email, created_at
		FROM merchant_marketplace_placement_events WHERE merchant_id=$1 ORDER BY created_at DESC LIMIT $2`, merchantID, limit)
	if err != nil { return nil, err }
	defer rows.Close()
	var out []MerchantMarketplacePlacementEvent
	for rows.Next() {
		var e MerchantMarketplacePlacementEvent
		if err := rows.Scan(&e.ID, &e.MerchantID, &e.FromStatus, &e.ToStatus, &e.Reason, &e.ActorEmail, &e.CreatedAt); err != nil { return nil, err }
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListMerchantProducts(ctx context.Context, merchantID uuid.UUID, status string) ([]MerchantProduct, error) {
	q := `SELECT id, merchant_id, name, description, category, price_kobo, currency, availability, stock_qty, image_url, status, rejection_reason, submitted_at, reviewed_at, reviewed_by, created_at, updated_at
		FROM merchant_products WHERE merchant_id=$1`
	args := []any{merchantID}
	if strings.TrimSpace(status) != "" {
		q += ` AND status=$2`
		args = append(args, strings.TrimSpace(status))
	}
	q += ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil { return nil, err }
	defer rows.Close()
	var out []MerchantProduct
	for rows.Next() {
		p, err := scanMerchantProduct(rows)
		if err != nil { return nil, err }
		out = append(out, p)
	}
	return out, rows.Err()
}

func scanMerchantProduct(row pgx.Row) (MerchantProduct, error) {
	var p MerchantProduct
	err := row.Scan(&p.ID, &p.MerchantID, &p.Name, &p.Description, &p.Category, &p.PriceKobo, &p.Currency, &p.Availability, &p.StockQty, &p.ImageURL, &p.Status, &p.RejectionReason, &p.SubmittedAt, &p.ReviewedAt, &p.ReviewedBy, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (s *Store) GetMerchantProduct(ctx context.Context, merchantID, productID uuid.UUID) (MerchantProduct, error) {
	row := s.pool.QueryRow(ctx, `SELECT id, merchant_id, name, description, category, price_kobo, currency, availability, stock_qty, image_url, status, rejection_reason, submitted_at, reviewed_at, reviewed_by, created_at, updated_at
		FROM merchant_products WHERE merchant_id=$1 AND id=$2`, merchantID, productID)
	return scanMerchantProduct(row)
}

func (s *Store) GetMerchantProductByID(ctx context.Context, productID uuid.UUID) (MerchantProduct, error) {
	row := s.pool.QueryRow(ctx, `SELECT id, merchant_id, name, description, category, price_kobo, currency, availability, stock_qty, image_url, status, rejection_reason, submitted_at, reviewed_at, reviewed_by, created_at, updated_at
		FROM merchant_products WHERE id=$1`, productID)
	return scanMerchantProduct(row)
}

func (s *Store) CreateMerchantProduct(ctx context.Context, p MerchantProduct) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO merchant_products (merchant_id, name, description, category, price_kobo, currency, availability, stock_qty, image_url, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'draft') RETURNING id`,
		p.MerchantID, strings.TrimSpace(p.Name), strings.TrimSpace(p.Description), strings.TrimSpace(p.Category), p.PriceKobo, defaultString(p.Currency, "NGN"), defaultString(p.Availability, "in_stock"), p.StockQty, strings.TrimSpace(p.ImageURL)).Scan(&id)
	return id, err
}

func (s *Store) UpdateMerchantProduct(ctx context.Context, p MerchantProduct) error {
	// Editing an approved/pending product moves it back to draft (re-approval required).
	_, err := s.pool.Exec(ctx, `
		UPDATE merchant_products
		SET name=$3, description=$4, category=$5, price_kobo=$6, currency=$7, availability=$8, stock_qty=$9, image_url=$10,
		    status='draft', rejection_reason='', submitted_at=NULL, reviewed_at=NULL, reviewed_by=NULL, updated_at=now()
		WHERE id=$1 AND merchant_id=$2`, p.ID, p.MerchantID, strings.TrimSpace(p.Name), strings.TrimSpace(p.Description), strings.TrimSpace(p.Category), p.PriceKobo, defaultString(p.Currency, "NGN"), defaultString(p.Availability, "in_stock"), p.StockQty, strings.TrimSpace(p.ImageURL))
	return err
}

func (s *Store) SubmitMerchantProductForApproval(ctx context.Context, merchantID, productID uuid.UUID, actorEmail string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil { return err }
	defer tx.Rollback(ctx)
	var fromStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM merchant_products WHERE id=$1 AND merchant_id=$2 FOR UPDATE`, productID, merchantID).Scan(&fromStatus)
	if err != nil { return err }
	if fromStatus != "draft" && fromStatus != "rejected" {
		return errors.New("product cannot be submitted from current status")
	}
	_, err = tx.Exec(ctx, `UPDATE merchant_products SET status='pending_approval', submitted_at=now(), rejection_reason='', updated_at=now() WHERE id=$1`, productID)
	if err != nil { return err }
	_, err = tx.Exec(ctx, `INSERT INTO merchant_product_events (product_id, from_status, to_status, note, actor_email, actor_kind) VALUES ($1,$2,'pending_approval','submitted for approval',$3,'merchant')`,
		productID, fromStatus, strings.TrimSpace(actorEmail))
	if err != nil { return err }
	return tx.Commit(ctx)
}

func (s *Store) ListProductsForApproval(ctx context.Context, status string, limit int) ([]ProductApprovalRow, error) {
	if limit <= 0 { limit = 200 }
	q := `SELECT p.id, p.merchant_id, p.name, p.description, p.category, p.price_kobo, p.currency, p.availability, p.stock_qty, p.image_url, p.status, p.rejection_reason, p.submitted_at, p.reviewed_at, p.reviewed_by, p.created_at, p.updated_at, m.name
		FROM merchant_products p JOIN merchants m ON m.id = p.merchant_id`
	args := []any{}
	if strings.TrimSpace(status) != "" {
		q += ` WHERE p.status=$1`
		args = append(args, strings.TrimSpace(status))
	}
	q += ` ORDER BY CASE p.status WHEN 'pending_approval' THEN 0 WHEN 'rejected' THEN 1 WHEN 'approved' THEN 2 ELSE 3 END, p.updated_at DESC LIMIT $` + fmtInt(len(args)+1)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil { return nil, err }
	defer rows.Close()
	var out []ProductApprovalRow
	for rows.Next() {
		var r ProductApprovalRow
		if err := rows.Scan(&r.Product.ID, &r.Product.MerchantID, &r.Product.Name, &r.Product.Description, &r.Product.Category, &r.Product.PriceKobo, &r.Product.Currency, &r.Product.Availability, &r.Product.StockQty, &r.Product.ImageURL, &r.Product.Status, &r.Product.RejectionReason, &r.Product.SubmittedAt, &r.Product.ReviewedAt, &r.Product.ReviewedBy, &r.Product.CreatedAt, &r.Product.UpdatedAt, &r.MerchantName); err != nil { return nil, err }
		r.MerchantID = r.Product.MerchantID
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ReviewMerchantProduct(ctx context.Context, productID uuid.UUID, decision string, reason string, actorAdminID uuid.UUID, actorEmail string) error {
	decision = strings.TrimSpace(decision)
	reason = strings.TrimSpace(reason)
	var toStatus string
	switch decision {
	case "approve":
		toStatus = "approved"
	case "reject":
		toStatus = "rejected"
		if reason == "" { return errors.New("reason is required") }
	default:
		return errors.New("invalid decision")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil { return err }
	defer tx.Rollback(ctx)
	var fromStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM merchant_products WHERE id=$1 FOR UPDATE`, productID).Scan(&fromStatus)
	if err != nil { return err }
	if fromStatus != "pending_approval" {
		return errors.New("product is not pending approval")
	}
	_, err = tx.Exec(ctx, `UPDATE merchant_products SET status=$2, rejection_reason=$3, reviewed_at=now(), reviewed_by=$4, updated_at=now() WHERE id=$1`, productID, toStatus, reason, actorAdminID)
	if err != nil { return err }
	_, err = tx.Exec(ctx, `INSERT INTO merchant_product_events (product_id, from_status, to_status, note, actor_email, actor_kind) VALUES ($1,$2,$3,$4,$5,'admin')`,
		productID, fromStatus, toStatus, reason, strings.TrimSpace(actorEmail))
	if err != nil { return err }
	return tx.Commit(ctx)
}

func (s *Store) ListMerchantProductEvents(ctx context.Context, productID uuid.UUID, limit int) ([]MerchantProductEvent, error) {
	if limit <= 0 { limit = 20 }
	rows, err := s.pool.Query(ctx, `SELECT id, product_id, from_status, to_status, note, actor_email, actor_kind, created_at FROM merchant_product_events WHERE product_id=$1 ORDER BY created_at DESC LIMIT $2`, productID, limit)
	if err != nil { return nil, err }
	defer rows.Close()
	var out []MerchantProductEvent
	for rows.Next() {
		var e MerchantProductEvent
		if err := rows.Scan(&e.ID, &e.ProductID, &e.FromStatus, &e.ToStatus, &e.Note, &e.ActorEmail, &e.ActorKind, &e.CreatedAt); err != nil { return nil, err }
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CountProductsByStatus(ctx context.Context, merchantID uuid.UUID) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT status, COUNT(*) FROM merchant_products WHERE merchant_id=$1 GROUP BY status`, merchantID)
	if err != nil { return nil, err }
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string; var n int
		if err := rows.Scan(&status, &n); err != nil { return nil, err }
		out[status] = n
	}
	return out, rows.Err()
}

func defaultString(v, d string) string { if strings.TrimSpace(v) == "" { return d }; return strings.TrimSpace(v) }
func fmtInt(n int) string { return fmt.Sprintf("%d", n) }

func (s *Store) ListPublicMarketplaceMerchants(ctx context.Context, category, q string, limit int) ([]MerchantMarketplaceRow, error) {
	if limit <= 0 { limit = 60 }
	query := `
		SELECT m.id, m.name, COALESCE(NULLIF(sf.category,''), m.category, ''), COALESCE(sf.city, ''),
		       COALESCE(p.status, 'not_listed'), COALESCE(p.featured_rank, 0), COALESCE(p.featured_section, ''),
		       COALESCE(p.badge, ''), COALESCE(p.reason, ''), COALESCE(p.updated_at, m.created_at),
		       COALESCE((SELECT COUNT(*) FROM merchant_products mp WHERE mp.merchant_id=m.id AND mp.status='approved'), 0),
		       (sf.merchant_id IS NOT NULL)
		FROM merchants m
		LEFT JOIN merchant_storefronts sf ON sf.merchant_id = m.id
		LEFT JOIN merchant_marketplace_placements p ON p.merchant_id = m.id
		WHERE m.active=true AND COALESCE(p.status,'not_listed') IN ('listed','featured')`
	args := []any{}
	if strings.TrimSpace(category) != "" {
		args = append(args, strings.TrimSpace(category))
		query += ` AND LOWER(COALESCE(NULLIF(sf.category,''), m.category, '')) = LOWER($` + fmtInt(len(args)) + `)`
	}
	if strings.TrimSpace(q) != "" {
		args = append(args, "%"+strings.ToLower(strings.TrimSpace(q))+"%")
		query += ` AND (LOWER(m.name) LIKE $` + fmtInt(len(args)) + ` OR LOWER(COALESCE(sf.description,m.description,'')) LIKE $` + fmtInt(len(args)) + ` OR LOWER(COALESCE(sf.category,m.category,'')) LIKE $` + fmtInt(len(args)) + `)`
	}
	args = append(args, limit)
	query += ` ORDER BY CASE COALESCE(p.status,'not_listed') WHEN 'featured' THEN 0 ELSE 1 END, COALESCE(p.featured_rank, 999999), m.name LIMIT $` + fmtInt(len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil { return nil, err }
	defer rows.Close()
	var out []MerchantMarketplaceRow
	for rows.Next() {
		var r MerchantMarketplaceRow
		if err := rows.Scan(&r.MerchantID, &r.MerchantName, &r.Category, &r.City, &r.PlacementStatus, &r.FeaturedRank, &r.FeaturedSection, &r.Badge, &r.PlacementReason, &r.PlacementUpdated, &r.ApprovedProducts, &r.HasStorefront); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetPublicMerchantStorefront(ctx context.Context, merchantID uuid.UUID) (Merchant, MerchantStorefront, MerchantMarketplacePlacement, error) {
	m, err := s.MerchantByID(ctx, merchantID)
	if err != nil { return Merchant{}, MerchantStorefront{}, MerchantMarketplacePlacement{}, err }
	sf, err := s.GetMerchantStorefront(ctx, merchantID)
	if err != nil { return Merchant{}, MerchantStorefront{}, MerchantMarketplacePlacement{}, err }
	placement, err := s.GetMerchantMarketplacePlacement(ctx, merchantID)
	if err != nil { return Merchant{}, MerchantStorefront{}, MerchantMarketplacePlacement{}, err }
	if !m.Active || (placement.Status != "listed" && placement.Status != "featured") {
		return Merchant{}, MerchantStorefront{}, MerchantMarketplacePlacement{}, pgx.ErrNoRows
	}
	return m, sf, placement, nil
}

func (s *Store) ListPublicMerchantProducts(ctx context.Context, merchantID uuid.UUID) ([]MerchantProduct, error) {
	return s.ListMerchantProducts(ctx, merchantID, "approved")
}

type PublicProductDetail struct {
	Product    MerchantProduct
	Merchant   Merchant
	Storefront MerchantStorefront
	Placement  MerchantMarketplacePlacement
}

func (s *Store) GetPublicProduct(ctx context.Context, productID uuid.UUID) (PublicProductDetail, error) {
	p, err := s.GetMerchantProductByID(ctx, productID)
	if err != nil { return PublicProductDetail{}, err }
	if p.Status != "approved" {
		return PublicProductDetail{}, pgx.ErrNoRows
	}
	m, sf, placement, err := s.GetPublicMerchantStorefront(ctx, p.MerchantID)
	if err != nil { return PublicProductDetail{}, err }
	return PublicProductDetail{Product: p, Merchant: m, Storefront: sf, Placement: placement}, nil
}
