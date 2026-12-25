package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/kyc"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/redact"
)

// PaymentView joins payment data with customer and merchant display fields.
type PaymentView struct {
	domain.Payment
	UserName       string
	UserEmail      string
	WhatsAppNumber string
	MerchantName   string
	MerchantSlug   string
	LastInboundAt  time.Time
}

// WebhookView is a sanitized operational record.
type WebhookView struct {
	ID               int64
	Provider         string
	EventKey         string
	SignatureValid   bool
	ProcessingStatus string
	ErrorMessage     string
	ReceivedAt       time.Time
	ProcessedAt      *time.Time
}

// Metrics summarizes investor-demo activity.
type Metrics struct {
	Users           int64
	Payments        int64
	Succeeded       int64
	Failed          int64
	Pending         int64
	VolumeKobo      int64
	SuccessRate     float64
	WebhookFailures int64
	DataOrders      int64
	DataFulfilled   int64
	DataFailures    int64
	SMSRequests     int64
}

// OutboxMessage is one durable outbound WhatsApp operation.
type OutboxMessage struct {
	ID        int64
	Channel   string
	Recipient string
	Kind      string
	Payload   json.RawMessage
	Attempts  int
}

// OutboxSpec describes an outbound message inserted in a payment transaction.
type OutboxSpec struct {
	UserID    uuid.UUID
	Channel   string
	Recipient string
	Kind      string
	Payload   json.RawMessage
}

// InboundMessage is one durable normalized WhatsApp message.
type InboundMessage struct {
	ID          string
	Channel     string
	Sender      string
	Recipient   string
	Text        string
	Interactive string
	Username    string
	UnionID     string // TikTok union id when the provider supplies one
	MediaType   string // image, audio, video, document, photo, voice, ""
	MediaID     string
	MediaURL    string // provider-signed download URL when supplied (Instagram, TikTok)
	MediaMime   string
	Caption     string
	// Location fields carry a shared live location (WhatsApp/Telegram location
	// request replies). HasLocation distinguishes a real capture from 0,0.
	Latitude    float64
	Longitude   float64
	Accuracy    float64
	HasLocation bool
	Attempts    int
}

// GatewayEvent is one durable normalized payment-provider notification.
type GatewayEvent struct {
	ID        int64  `json:"-"`
	Event     string `json:"event"`
	Reference string `json:"reference"`
	Message   string `json:"message"`
	Attempts  int    `json:"-"`
}

// VirtualAccountInstruction is a dynamic virtual account generated against a
// payment so the customer can pay by bank transfer, confirmed through the
// provider webhook + requery path. Provider is "interswitch" or "unionbank".
type VirtualAccountInstruction struct {
	PaymentID         uuid.UUID
	AccountNumber     string
	AccountName       string
	BankName          string
	Provider          string
	ProviderReference string
	ExternalReference string
	ValidityMins      int
	ExpiresAt         time.Time
	CreatedAt         time.Time
}

// VirtualAccountInstructionMatch resolves a paid account number to its payment
// and stored instruction.
type VirtualAccountInstructionMatch struct {
	PaymentID        uuid.UUID
	PaymentReference string
	Instruction      VirtualAccountInstruction
}

// SetVirtualAccountInstruction persists an Interswitch DVA instruction for a
// payment, replacing any previous one so a re-initialized checkout gets a fresh
// account. Legacy callers remain Interswitch-scoped; Union Bank callers use
// SetVirtualAccountInstructionForProvider.
func (s *Store) SetVirtualAccountInstruction(ctx context.Context, paymentID uuid.UUID, instruction ports.TransferInstruction) error {
	return s.SetVirtualAccountInstructionForProvider(ctx, paymentID, "interswitch", instruction)
}

// SetVirtualAccountInstructionForProvider persists a DVA instruction for a
// payment with its originating provider, replacing any previous one.
func (s *Store) SetVirtualAccountInstructionForProvider(ctx context.Context, paymentID uuid.UUID, provider string, instruction ports.TransferInstruction) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "interswitch"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO virtual_account_instructions(payment_id, account_number, account_name, bank_name, provider, provider_reference, external_reference, validity_mins, expires_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(payment_id) DO UPDATE
		SET account_number=EXCLUDED.account_number,
			account_name=EXCLUDED.account_name,
			bank_name=EXCLUDED.bank_name,
			provider=EXCLUDED.provider,
			provider_reference=EXCLUDED.provider_reference,
			external_reference=EXCLUDED.external_reference,
			validity_mins=EXCLUDED.validity_mins,
			expires_at=EXCLUDED.expires_at,
			updated_at=now()`,
		paymentID, instruction.AccountNumber, instruction.AccountName, instruction.BankName,
		provider, instruction.Reference, instruction.ExternalReference, instruction.ValidityMins, instruction.ExpiresAt)
	return err
}

// SetVirtualAccountInstructionExternalReference records the provider's
// external/session reference from a webhook for later status requeries.
func (s *Store) SetVirtualAccountInstructionExternalReference(ctx context.Context, paymentID uuid.UUID, externalReference string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE virtual_account_instructions
		SET external_reference=$2, updated_at=now()
		WHERE payment_id=$1`, paymentID, strings.TrimSpace(externalReference))
	return err
}

// VirtualAccountInstructionByPaymentID loads the DVA instruction for a payment.
func (s *Store) VirtualAccountInstructionByPaymentID(ctx context.Context, paymentID uuid.UUID) (VirtualAccountInstruction, error) {
	var instruction VirtualAccountInstruction
	err := s.pool.QueryRow(ctx, `
		SELECT payment_id, account_number, account_name, bank_name,
		       provider, provider_reference, external_reference, validity_mins, expires_at, created_at
		FROM virtual_account_instructions
		WHERE payment_id=$1`, paymentID).Scan(
		&instruction.PaymentID, &instruction.AccountNumber, &instruction.AccountName,
		&instruction.BankName, &instruction.Provider, &instruction.ProviderReference,
		&instruction.ExternalReference, &instruction.ValidityMins,
		&instruction.ExpiresAt, &instruction.CreatedAt)
	return instruction, err
}

// VirtualAccountInstructionByPaymentReference resolves a payment's stored DVA
// instruction by the payment provider reference. Union Bank status queries
// require the stored linking reference, not the merchant transaction reference.
func (s *Store) VirtualAccountInstructionByPaymentReference(ctx context.Context, reference string) (ports.TransferInstruction, error) {
	var instruction ports.TransferInstruction
	err := s.pool.QueryRow(ctx, `
		SELECT vai.account_number, vai.account_name, vai.bank_name,
		       vai.provider_reference, vai.external_reference, vai.validity_mins, vai.expires_at
		FROM virtual_account_instructions vai
		JOIN payments p ON p.id = vai.payment_id
		WHERE p.provider_reference = $1`, strings.TrimSpace(reference)).Scan(
		&instruction.AccountNumber, &instruction.AccountName, &instruction.BankName,
		&instruction.Reference, &instruction.ExternalReference, &instruction.ValidityMins, &instruction.ExpiresAt)
	return instruction, err
}

// VirtualAccountInstructionByAccountNumber resolves a destination account
// number (optionally scoped to a provider) to its payment and instruction.
func (s *Store) VirtualAccountInstructionByAccountNumber(ctx context.Context, provider, accountNumber string) (VirtualAccountInstructionMatch, error) {
	var match VirtualAccountInstructionMatch
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.provider_reference,
		       vai.payment_id, vai.account_number, vai.account_name, vai.bank_name,
		       vai.provider, vai.provider_reference, vai.external_reference,
		       vai.validity_mins, vai.expires_at, vai.created_at
		FROM virtual_account_instructions vai
		JOIN payments p ON p.id = vai.payment_id
		WHERE vai.account_number = $1
		  AND ($2 = '' OR vai.provider = $2)`,
		strings.TrimSpace(accountNumber), strings.TrimSpace(provider)).Scan(
		&match.PaymentID, &match.PaymentReference,
		&match.Instruction.PaymentID, &match.Instruction.AccountNumber, &match.Instruction.AccountName, &match.Instruction.BankName,
		&match.Instruction.Provider, &match.Instruction.ProviderReference, &match.Instruction.ExternalReference,
		&match.Instruction.ValidityMins, &match.Instruction.ExpiresAt, &match.Instruction.CreatedAt)
	return match, err
}

// EnqueueInboundMessage persists a normalized WhatsApp message before webhook acknowledgement.
func (s *Store) EnqueueInboundMessage(ctx context.Context, message InboundMessage) (bool, error) {
	if message.Channel == "" {
		message.Channel = "whatsapp"
	}
	if message.Recipient == "" {
		message.Recipient = message.Sender
	}
	payload, err := json.Marshal(map[string]string{"text": message.Text, "interactive": message.Interactive, "username": message.Username, "union_id": message.UnionID, "media_type": message.MediaType, "media_id": message.MediaID, "media_url": message.MediaURL, "media_mime": message.MediaMime, "caption": message.Caption, "latitude": formatBulkCoord(message.Latitude), "longitude": formatBulkCoord(message.Longitude), "accuracy": formatBulkCoord(message.Accuracy), "has_location": boolString(message.HasLocation)})
	if err != nil {
		return false, err
	}
	sealed, err := s.sealValue(payload)
	if err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO inbound_messages (provider_message_id, channel, sender, recipient, payload, media_type, media_id, media_url, media_mime, caption)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, message.ID, message.Channel, message.Sender, message.Recipient, sealed, message.MediaType, message.MediaID, message.MediaURL, message.MediaMime, message.Caption)
	return tag.RowsAffected() == 1, err
}

// ClaimInboundMessages leases pending messages to one worker.
// ClaimInboundMessages leases one batch of due inbound messages. The claim is
// safe for concurrent app replicas: it first discovers the due conversations
// (recipients) that have no active lease, takes a transaction-scoped advisory
// lock per recipient in a stable order so two claimers cannot interleave or
// deadlock, and then claims only those conversations' rows. That is what keeps
// the FSM's session load-modify-save cycle serial per conversation even when
// several replicas claim at once; the locks release automatically at commit.
// Rows leased by a crashed worker (available_at pushed five minutes into the
// future) unblock their conversation when the lease expires, preserving the
// previous at-least-once behaviour.
func (s *Store) ClaimInboundMessages(ctx context.Context, limit int) ([]InboundMessage, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// 1) Discover due conversations with no active lease, ordered so every
	//    claimer acquires the locks in the same sequence.
	var recipients []string
	due, err := tx.Query(ctx, `
		SELECT DISTINCT m.recipient
		FROM inbound_messages m
		WHERE m.status IN ('pending','processing') AND m.available_at <= now()
		  AND NOT EXISTS (
		    SELECT 1 FROM inbound_messages l
		    WHERE l.recipient = m.recipient
		      AND l.status = 'processing' AND l.available_at > now())
		ORDER BY m.recipient
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	for due.Next() {
		var recipient string
		if err := due.Scan(&recipient); err != nil {
			due.Close()
			return nil, err
		}
		recipients = append(recipients, recipient)
	}
	due.Close()
	if err := due.Err(); err != nil {
		return nil, err
	}
	if len(recipients) == 0 {
		return nil, tx.Commit(ctx)
	}
	for _, recipient := range recipients {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('inbound:'||$1, 0))`, recipient); err != nil {
			return nil, err
		}
	}

	// 2) Claim due rows for exactly those locked conversations.
	rows, err := tx.Query(ctx, `
		SELECT provider_message_id,channel,sender,recipient,payload,attempts,media_type,media_id,media_url,media_mime,caption
		FROM inbound_messages
		WHERE status IN ('pending','processing') AND available_at <= now()
		  AND recipient = ANY($2)
		ORDER BY received_at
		FOR UPDATE SKIP LOCKED LIMIT $1`, limit, recipients)
	if err != nil {
		return nil, err
	}
	var messages []InboundMessage
	for rows.Next() {
		var message InboundMessage
		var payload string
		if err := rows.Scan(&message.ID, &message.Channel, &message.Sender, &message.Recipient, &payload, &message.Attempts, &message.MediaType, &message.MediaID, &message.MediaURL, &message.MediaMime, &message.Caption); err != nil {
			rows.Close()
			return nil, err
		}
		raw, err := s.openValue(payload)
		if err != nil {
			rows.Close()
			return nil, err
		}
		var normalized map[string]string
		if err := json.Unmarshal(raw, &normalized); err != nil {
			rows.Close()
			return nil, err
		}
		message.Text = normalized["text"]
		message.Interactive = normalized["interactive"]
		message.Username = normalized["username"]
		message.UnionID = normalized["union_id"]
		if normalized["has_location"] != "" {
			if lat, err := strconv.ParseFloat(normalized["latitude"], 64); err == nil {
				message.Latitude = lat
			}
			if lng, err := strconv.ParseFloat(normalized["longitude"], 64); err == nil {
				message.Longitude = lng
			}
			if acc, err := strconv.ParseFloat(normalized["accuracy"], 64); err == nil {
				message.Accuracy = acc
			}
			message.HasLocation = true
		}
		messages = append(messages, message)
	}
	rows.Close()
	for _, message := range messages {
		if _, err := tx.Exec(ctx, `
			UPDATE inbound_messages
			SET status='processing',attempts=attempts+1,available_at=now()+interval '5 minutes'
			WHERE provider_message_id=$1`, message.ID); err != nil {
			return nil, err
		}
	}
	return messages, tx.Commit(ctx)
}

// CompleteInboundMessage marks a normalized WhatsApp message processed.
func (s *Store) CompleteInboundMessage(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE inbound_messages SET status='processed',processed_at=now() WHERE provider_message_id=$1`, id)
	return err
}

// RetryInboundMessage schedules bounded retry for a failed conversation operation.
func (s *Store) RetryInboundMessage(ctx context.Context, id string, attempts int, message string) error {
	nextAttempts := attempts + 1
	status := "pending"
	if nextAttempts >= 5 {
		status = "failed"
	}
	delay := time.Duration(1<<min(nextAttempts, 6)) * time.Minute
	_, err := s.pool.Exec(ctx, `
		UPDATE inbound_messages SET status=$2,last_error=$3,available_at=$4
		WHERE provider_message_id=$1`, id, status, redact.Error(message, redact.DefaultMaxLen), time.Now().Add(delay))
	return err
}

// CreatePayment stores a draft payment and its first audit event.
func (s *Store) CreatePayment(ctx context.Context, payment domain.Payment) (domain.Payment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Payment{}, err
	}
	defer tx.Rollback(ctx)
	const insert = `
		INSERT INTO payments
			(id,user_id,merchant_id,amount_kobo,currency,status,provider,provider_reference,channel,recipient,receipt_token,checkout_token,merchant_reference,metadata,purse_id,purse_amount_kobo)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,$15,$16)
		RETURNING created_at, updated_at`
	err = tx.QueryRow(ctx, insert,
		payment.ID, payment.UserID, payment.MerchantID, payment.AmountKobo, payment.Currency,
		payment.Status, payment.Provider, payment.ProviderReference, payment.Channel, payment.Recipient,
		payment.ReceiptToken, payment.CheckoutToken, payment.MerchantReference, metadataValue(payment.Metadata),
		payment.PurseID, payment.PurseAmountKobo,
	).Scan(&payment.CreatedAt, &payment.UpdatedAt)
	if err != nil {
		return domain.Payment{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO payment_events(payment_id,from_status,to_status,source)
		VALUES($1,'',$2,'conversation')`, payment.ID, payment.Status); err != nil {
		return domain.Payment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Payment{}, err
	}
	return payment, nil
}

// TransitionPayment atomically enforces payment state monotonicity and records an audit event.
func (s *Store) TransitionPayment(ctx context.Context, paymentID uuid.UUID, to domain.PaymentStatus, source string, detail map[string]any) (bool, error) {
	return s.transitionPayment(ctx, paymentID, to, source, detail, nil)
}

// TransitionPaymentWithOutbox atomically changes payment state and queues its customer notification.
func (s *Store) TransitionPaymentWithOutbox(ctx context.Context, paymentID uuid.UUID, to domain.PaymentStatus, source string, detail map[string]any, outbox OutboxSpec) (bool, error) {
	return s.transitionPayment(ctx, paymentID, to, source, detail, &outbox)
}

func (s *Store) transitionPayment(ctx context.Context, paymentID uuid.UUID, to domain.PaymentStatus, source string, detail map[string]any, outbox *OutboxSpec) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var from domain.PaymentStatus
	var amountKobo int64
	var currency string
	var userID, merchantID uuid.UUID
	var provider, reference string
	var purseID *uuid.UUID
	var purseAmountKobo int64
	if err := tx.QueryRow(ctx, `SELECT status, amount_kobo, currency, user_id, merchant_id, provider, provider_reference, purse_id, purse_amount_kobo FROM payments WHERE id=$1 FOR UPDATE`, paymentID).Scan(&from, &amountKobo, &currency, &userID, &merchantID, &provider, &reference, &purseID, &purseAmountKobo); err != nil {
		return false, err
	}
	if from == to {
		return false, tx.Commit(ctx)
	}
	// The inline wallet rail skips the external "initialized" hop: a gateway
	// payment moves awaiting_confirmation -> initialized when its hosted page
	// is minted, then -> succeeded on verification, but a wallet payment is
	// confirmed atomically against the payer's wallet balance, so
	// awaiting_confirmation -> succeeded is the only allowed shortcut.
	if !domain.CanTransition(from, to) &&
		!(provider == ProviderWallet && from == domain.StatusAwaitingConfirmation && to == domain.StatusSucceeded) {
		return false, fmt.Errorf("invalid payment transition %s -> %s", from, to)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return false, err
	}
	paidClause := ""
	if to == domain.StatusSucceeded {
		paidClause = ", paid_at=COALESCE(paid_at, now())"
	}
	if _, err := tx.Exec(ctx, `UPDATE payments SET status=$2, updated_at=now()`+paidClause+` WHERE id=$1`, paymentID, to); err != nil {
		return false, err
	}
	if to == domain.StatusSucceeded {
		// C16: money-in posting. Customer funds arrive into the operating bank
		// account as a customer float liability; purpose-specific allocations
		// (invoice, thrift pool, sales revenue) follow in their own hooks.
		// Plain merchant collection splits (Faya fee + merchant receivable) are
		// recorded by ApplyPaymentSplits called from PaymentService after the
		// transition succeeds.
		var isInvoice, isThrift, isData bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM invoice_payments WHERE payment_id=$1),
			       EXISTS(SELECT 1 FROM thrift_contributions WHERE payment_id=$1),
			       EXISTS(SELECT 1 FROM data_orders WHERE payment_id=$1)`, paymentID).
			Scan(&isInvoice, &isThrift, &isData); err != nil {
			return false, err
		}
		var tag *uuid.UUID
		if !isThrift && !isData {
			tag = &merchantID
		}
		// W1: wallet-funded payments (provider 'wallet') debit the payer's
		// wallet instead of the operating bank. The debit is atomic with the
		// transition: the wallet must be active (L1+) and hold at least the
		// payment amount, otherwise the whole confirmation fails and no money
		// moves. The rest of the pipeline (splits, settlement) is unchanged —
		// the funds land in the customer float exactly like a gateway payment.
		//
		// A purse-funded payment may be a partial draw: the restricted purse
		// covers purse_amount_kobo and the payer's ordinary wallet covers the
		// remainder, each posted as its own debit leg against the customer
		// float under the same journal reference, so the existing refund
		// reversal restores both accounts in the right proportion.
		postDebit := func(account, desc string, amount int64) error {
			if amount <= 0 {
				return nil
			}
			return s.postLedgerPair(ctx, tx, paymentID.String(), "payment", paymentID.String(),
				account, LedgerAccountCustomerFloat, currency, desc, "system", amount, tag)
		}
		externalWalletDebitConfirmed, _ := detail["provider_wallet_debit_confirmed"].(bool)
		switch {
		case purseID != nil:
			// P1: this movement is funded by a restricted program purse. The
			// allow-list is re-checked here, inside the same transaction that
			// moves the money, so a merchant de-listed (or blocked, or a purse
			// that lapsed) between draft and confirmation cannot be paid. The
			// purse is a distinct account, so this debit can never reach the
			// customer's ordinary wallet balance.
			if err := s.PurseSpendAllowedTx(ctx, tx, *purseID, merchantID); err != nil {
				return false, err
			}
			if purseAmountKobo <= 0 || purseAmountKobo > amountKobo {
				return false, fmt.Errorf("invalid purse portion %d for amount %d", purseAmountKobo, amountKobo)
			}
			purseAccount, err := s.purseAccountCodeTx(ctx, tx, *purseID)
			if err != nil {
				return false, err
			}
			balance, err := walletBalanceQ(ctx, tx, purseAccount)
			if err != nil {
				return false, err
			}
			if balance < purseAmountKobo {
				return false, fmt.Errorf("%w: purse has %d kobo, need %d kobo", ErrInsufficientWalletBalance, balance, purseAmountKobo)
			}
			if err := postDebit(purseAccount, "Payment from program purse", purseAmountKobo); err != nil {
				return false, err
			}
			// Split funding: the wallet covers whatever the purse could not.
			if walletPortion := amountKobo - purseAmountKobo; walletPortion > 0 {
				wallet, err := s.ensureWalletTx(ctx, tx, WalletOwnerUser, userID, "", WalletStatusPending)
				if err != nil {
					return false, err
				}
				if !externalWalletDebitConfirmed && wallet.Status != WalletStatusActive {
					return false, fmt.Errorf("%w: wallet is %s (reach L1 to pay from wallet)", ErrWalletNotActive, wallet.Status)
				}
				wbalance, err := walletBalanceQ(ctx, tx, wallet.AccountCode)
				if err != nil {
					return false, err
				}
				if !externalWalletDebitConfirmed && wbalance < walletPortion {
					return false, fmt.Errorf("%w: have %d kobo, need %d kobo", ErrInsufficientWalletBalance, wbalance, walletPortion)
				}
				if err := postDebit(wallet.AccountCode, "Payment from wallet", walletPortion); err != nil {
					return false, err
				}
			}
		case provider == ProviderWallet:
			wallet, err := s.ensureWalletTx(ctx, tx, WalletOwnerUser, userID, "", WalletStatusPending)
			if err != nil {
				return false, err
			}
			if !externalWalletDebitConfirmed && wallet.Status != WalletStatusActive {
				return false, fmt.Errorf("%w: wallet is %s (reach L1 to pay from wallet)", ErrWalletNotActive, wallet.Status)
			}
			balance, err := walletBalanceQ(ctx, tx, wallet.AccountCode)
			if err != nil {
				return false, err
			}
			if !externalWalletDebitConfirmed && balance < amountKobo {
				return false, fmt.Errorf("%w: have %d kobo, need %d kobo", ErrInsufficientWalletBalance, balance, amountKobo)
			}
			if err := postDebit(wallet.AccountCode, "Payment from wallet", amountKobo); err != nil {
				return false, err
			}
		default:
			if err := postDebit(LedgerAccountOperatingBank, "Payment received", amountKobo); err != nil {
				return false, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO payment_events(payment_id,from_status,to_status,source,detail)
		VALUES($1,$2,$3,$4,$5)`, paymentID, from, to, source, raw); err != nil {
		return false, err
	}
	// C9-tiers: terminal non-success states release the money-in allowance
	// reservation taken at draft creation, so an abandoned, failed, expired, or
	// refunded attempt does not consume the payer's daily/monthly budget. The
	// reservation key is the provider reference (unique per attempt).
	if to == domain.StatusFailed || to == domain.StatusAbandoned ||
		to == domain.StatusExpired || to == domain.StatusRefunded {
		if _, err := tx.Exec(ctx, `
			DELETE FROM allowance_usage
			WHERE transaction_ref=$1 AND account_type=$2 AND direction=$3`,
			reference, AccountIndividual, kyc.DirIn); err != nil {
			return false, err
		}
	}
	// Phase 3: emit the terminal domain fact into the transactional outbox.
	// Events are drained onto the event bus by the publisher, so consumers
	// (notifications, compliance) no longer run inline in this transaction.
	if err := s.insertPaymentEvent(ctx, tx, paymentID, from, to, source, userID, merchantID, provider, reference, amountKobo, currency); err != nil {
		return false, err
	}
	// Only write an outbox row when the transition should notify a customer
	// on a chat rail. ChannelAPI (Partner API: no session) and ChannelCheckout
	// (web flow: the flow already sends message 2) carry their confirmation
	// elsewhere, so the sentinel spec they supply must not become a junk row —
	// in passthrough mode the empty payload would even be invalid jsonb.
	if outbox != nil && outbox.Channel != ChannelAPI && outbox.Channel != ChannelCheckout {
		if outbox.Channel == "" {
			outbox.Channel = "whatsapp"
		}
		sealed, err := s.sealValue(outbox.Payload)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO message_outbox(user_id,channel,recipient,kind,payload)
			VALUES($1,$2,$3,$4,$5)`, outbox.UserID, outbox.Channel, outbox.Recipient, outbox.Kind, sealed); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// SetCheckout stores the hosted URL and advances a confirmed payment to initialized.
func (s *Store) SetCheckout(ctx context.Context, paymentID uuid.UUID, checkoutURL string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var from domain.PaymentStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM payments WHERE id=$1 FOR UPDATE`, paymentID).Scan(&from); err != nil {
		return err
	}
	if from != domain.StatusAwaitingConfirmation {
		return fmt.Errorf("cannot initialize payment in %s", from)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE payments SET checkout_url=$2,status=$3,updated_at=now() WHERE id=$1`,
		paymentID, checkoutURL, domain.StatusInitialized); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO payment_events(payment_id,from_status,to_status,source)
		VALUES($1,$2,$3,'interswitch.initialize')`, paymentID, from, domain.StatusInitialized); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PaymentByID returns one payment with display fields.
func (s *Store) PaymentByID(ctx context.Context, id uuid.UUID) (PaymentView, error) {
	return s.paymentBy(ctx, "p.id=$1", id)
}

// PaymentByReference returns one payment with display fields.
func (s *Store) PaymentByReference(ctx context.Context, reference string) (PaymentView, error) {
	return s.paymentBy(ctx, "p.provider_reference=$1", reference)
}

// PaymentByReceiptToken resolves a non-guessable public receipt.
func (s *Store) PaymentByReceiptToken(ctx context.Context, token string) (PaymentView, error) {
	return s.paymentBy(ctx, "p.receipt_token=$1", token)
}

// PaymentByCheckoutToken resolves a payment from its hosted-checkout capability.
func (s *Store) PaymentByCheckoutToken(ctx context.Context, token string) (PaymentView, error) {
	return s.paymentBy(ctx, "p.checkout_token=$1", token)
}

func (s *Store) paymentBy(ctx context.Context, predicate string, args ...any) (PaymentView, error) {
	query := `
		SELECT p.id,p.user_id,p.merchant_id,p.amount_kobo,p.currency,p.status,p.provider,
		       p.provider_reference,p.channel,p.recipient,p.checkout_url,p.checkout_token,p.receipt_token,
		       p.merchant_reference,p.metadata,p.purse_id,p.purse_amount_kobo,p.failure_reason,
		       p.created_at,p.updated_at,p.paid_at,
		       u.display_name,u.email,COALESCE(u.whatsapp_number,''),m.name,m.slug,u.last_inbound_at
		FROM payments p
		JOIN users u ON u.id=p.user_id
		JOIN merchants m ON m.id=p.merchant_id
		WHERE ` + predicate
	var view PaymentView
	err := s.pool.QueryRow(ctx, query, args...).Scan(
		&view.ID, &view.UserID, &view.MerchantID, &view.AmountKobo, &view.Currency,
		&view.Status, &view.Provider, &view.ProviderReference, &view.Channel, &view.Recipient, &view.CheckoutURL,
		&view.CheckoutToken, &view.ReceiptToken, &view.MerchantReference, &view.Metadata, &view.PurseID, &view.PurseAmountKobo, &view.FailureReason,
		&view.CreatedAt, &view.UpdatedAt, &view.PaidAt,
		&view.UserName, &view.UserEmail, &view.WhatsAppNumber, &view.MerchantName, &view.MerchantSlug, &view.LastInboundAt,
	)
	return view, err
}

// RecentPaymentsForUser returns customer-visible history.
func (s *Store) RecentPaymentsForUser(ctx context.Context, userID uuid.UUID, limit int) ([]PaymentView, error) {
	return s.listPayments(ctx, `WHERE p.user_id=$1 ORDER BY p.created_at DESC LIMIT $2`, userID, limit)
}

// ListPayments returns recent attempts for the dashboard.
func (s *Store) ListPayments(ctx context.Context, limit int) ([]PaymentView, error) {
	return s.listPayments(ctx, `ORDER BY p.created_at DESC LIMIT $1`, limit)
}

// ListPaymentsByFilter returns recent attempts for one dashboard status
// filter. Unrecognized filters fall back to the unfiltered list so a stale or
// hand-edited URL can never hide every row.
func (s *Store) ListPaymentsByFilter(ctx context.Context, filter string, limit int) ([]PaymentView, error) {
	return s.listPayments(ctx, paymentFilterClause(filter)+` ORDER BY p.created_at DESC LIMIT $1`, limit)
}

// paymentFilterClause maps a dashboard filter to a WHERE fragment. "failed"
// deliberately includes abandoned and expired attempts: they are unsuccessful
// outcomes an operator needs to see together, while the KPI counts only rows
// whose status is literally failed.
func paymentFilterClause(filter string) string {
	switch filter {
	case "succeeded":
		return `WHERE p.status='succeeded'`
	case "pending":
		return `WHERE p.status IN ('draft','awaiting_confirmation','initialized','pending')`
	case "failed":
		return `WHERE p.status IN ('failed','abandoned','expired')`
	default:
		return ``
	}
}

func (s *Store) listPayments(ctx context.Context, suffix string, args ...any) ([]PaymentView, error) {
	query := `
		SELECT p.id,p.user_id,p.merchant_id,p.amount_kobo,p.currency,p.status,p.provider,
		       p.provider_reference,p.channel,p.recipient,p.checkout_url,p.checkout_token,p.receipt_token,
		       p.merchant_reference,p.metadata,p.purse_id,p.purse_amount_kobo,p.failure_reason,
		       p.created_at,p.updated_at,p.paid_at,
		       u.display_name,u.email,COALESCE(u.whatsapp_number,''),m.name,m.slug,u.last_inbound_at
		FROM payments p
		JOIN users u ON u.id=p.user_id
		JOIN merchants m ON m.id=p.merchant_id ` + suffix
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payments []PaymentView
	for rows.Next() {
		var view PaymentView
		if err := rows.Scan(
			&view.ID, &view.UserID, &view.MerchantID, &view.AmountKobo, &view.Currency,
			&view.Status, &view.Provider, &view.ProviderReference, &view.Channel, &view.Recipient, &view.CheckoutURL,
			&view.CheckoutToken, &view.ReceiptToken, &view.MerchantReference, &view.Metadata, &view.PurseID, &view.PurseAmountKobo, &view.FailureReason,
			&view.CreatedAt, &view.UpdatedAt, &view.PaidAt,
			&view.UserName, &view.UserEmail, &view.WhatsAppNumber, &view.MerchantName, &view.MerchantSlug, &view.LastInboundAt,
		); err != nil {
			return nil, err
		}
		payments = append(payments, view)
	}
	return payments, rows.Err()
}

// UnresolvedPayments returns initialized attempts that need provider reconciliation.
func (s *Store) UnresolvedPayments(ctx context.Context, olderThan time.Time, limit int) ([]PaymentView, error) {
	return s.listPayments(ctx, `
		WHERE p.provider IN ('interswitch','bank_transfer') AND p.status IN ('initialized','pending') AND p.updated_at < $1
		ORDER BY p.updated_at LIMIT $2`, olderThan, limit)
}

// ExpirablePayments returns stale pre-checkout attempts whose lifecycle can safely end.
// Only drafts and awaiting-confirmation attempts expire. Gateway-initialized
// attempts (Interswitch, incl. DVA) must NOT expire here — late funds still
// verify through UnresolvedPayments/VerifyAndApply, and expired is terminal, so
// expiring one could strand a real late payment.
func (s *Store) ExpirablePayments(ctx context.Context, customerCutoff time.Time, limit int) ([]PaymentView, error) {
	return s.listPayments(ctx, `
		WHERE p.status IN ('draft','awaiting_confirmation')
		AND p.updated_at < $1
		ORDER BY p.updated_at LIMIT $2`, customerCutoff, limit)
}

// RecordWebhook deduplicates external events before processing.
func (s *Store) RecordWebhook(ctx context.Context, provider, eventKey string, valid bool, payload json.RawMessage) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO webhook_deliveries(provider,event_key,signature_valid,payload)
		VALUES($1,$2,$3,$4)
		ON CONFLICT(provider,event_key) DO NOTHING
		RETURNING id`, provider, eventKey, valid, payload).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if lookupErr := s.pool.QueryRow(ctx, `
			SELECT id FROM webhook_deliveries WHERE provider=$1 AND event_key=$2`, provider, eventKey).Scan(&id); lookupErr != nil {
			return 0, false, lookupErr
		}
		return id, false, nil
	}
	return id, err == nil, err
}

// CompleteWebhook records the processing outcome for operators.
func (s *Store) CompleteWebhook(ctx context.Context, id int64, processingStatus, errorMessage string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET processing_status=$2,error_message=$3,processed_at=now()
		WHERE id=$1`, id, processingStatus, redact.Error(errorMessage, redact.DefaultMaxLen))
	return err
}

// ClaimGatewayWebhooks leases normalized gateway events for a specific provider.
func (s *Store) ClaimGatewayWebhooks(ctx context.Context, provider string, limit int) ([]GatewayEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT id,payload,attempts
		FROM webhook_deliveries
		WHERE provider=$1 AND processing_status IN ('received','processing')
		  AND signature_valid=true AND available_at <= now()
		ORDER BY received_at
		FOR UPDATE SKIP LOCKED LIMIT $2`, provider, limit)
	if err != nil {
		return nil, err
	}
	var events []GatewayEvent
	for rows.Next() {
		var event GatewayEvent
		var payload []byte
		if err := rows.Scan(&event.ID, &payload, &event.Attempts); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			rows.Close()
			return nil, err
		}
		events = append(events, event)
	}
	rows.Close()
	for _, event := range events {
		if _, err := tx.Exec(ctx, `
			UPDATE webhook_deliveries
			SET processing_status='processing',attempts=attempts+1,available_at=now()+interval '5 minutes'
			WHERE id=$1`, event.ID); err != nil {
			return nil, err
		}
	}
	return events, tx.Commit(ctx)
}

// RetryWebhook schedules bounded retry for a provider verification failure.
func (s *Store) RetryWebhook(ctx context.Context, id int64, attempts int, message string) error {
	nextAttempts := attempts + 1
	status := "received"
	if nextAttempts >= 5 {
		status = "failed"
	}
	delay := time.Duration(1<<min(nextAttempts, 6)) * time.Minute
	_, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET processing_status=$2,error_message=$3,available_at=$4
		WHERE id=$1`, id, status, redact.Error(message, redact.DefaultMaxLen), time.Now().Add(delay))
	return err
}

// ListWebhooks returns recent provider deliveries.
func (s *Store) ListWebhooks(ctx context.Context, limit int) ([]WebhookView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id,provider,event_key,signature_valid,processing_status,error_message,received_at,processed_at
		FROM webhook_deliveries ORDER BY received_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deliveries []WebhookView
	for rows.Next() {
		var delivery WebhookView
		if err := rows.Scan(&delivery.ID, &delivery.Provider, &delivery.EventKey, &delivery.SignatureValid, &delivery.ProcessingStatus, &delivery.ErrorMessage, &delivery.ReceivedAt, &delivery.ProcessedAt); err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

// ListFailedWebhooks returns dead-lettered webhook deliveries for admin review.
func (s *Store) ListFailedWebhooks(ctx context.Context, limit int) ([]WebhookView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id,provider,event_key,signature_valid,processing_status,error_message,received_at,processed_at
		FROM webhook_deliveries WHERE processing_status='failed' ORDER BY received_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deliveries []WebhookView
	for rows.Next() {
		var delivery WebhookView
		if err := rows.Scan(&delivery.ID, &delivery.Provider, &delivery.EventKey, &delivery.SignatureValid, &delivery.ProcessingStatus, &delivery.ErrorMessage, &delivery.ReceivedAt, &delivery.ProcessedAt); err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

// ReplayDeadLetter resets a dead-lettered webhook for reprocessing.
func (s *Store) ReplayDeadLetter(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET processing_status='received',attempts=0,error_message='',available_at=now()
		WHERE id=$1 AND processing_status='failed'`, id)
	return err
}

// EnqueueText adds a durable outbound text notification.
func (s *Store) EnqueueText(ctx context.Context, userID uuid.UUID, recipient, body string) error {
	return s.EnqueueTextForChannel(ctx, userID, "whatsapp", recipient, body)
}

// EnqueueTextForChannel adds a durable outbound text notification on the same
// customer channel that originated an action. This keeps scanner instructions
// aligned with WhatsApp and Telegram payment flows.
func (s *Store) EnqueueTextForChannel(ctx context.Context, userID uuid.UUID, channel, recipient, body string) error {
	payload, _ := json.Marshal(map[string]any{"body": body})
	sealed, err := s.sealValue(payload)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO message_outbox(user_id,channel,recipient,kind,payload)
		VALUES($1,$2,$3,'text',$4)`, userID, channel, recipient, sealed)
	return err
}

// EnqueueImageForChannel adds a durable outbound image notification. The image
// data is base64-encoded so the outbox worker can decode and upload it later.
func (s *Store) EnqueueImageForChannel(ctx context.Context, userID uuid.UUID, channel, recipient, imageDataB64, caption string) error {
	payload, _ := json.Marshal(map[string]any{"image_data": imageDataB64, "caption": caption})
	sealed, err := s.sealValue(payload)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO message_outbox(user_id,channel,recipient,kind,payload)
		VALUES($1,$2,$3,'image',$4)`, userID, channel, recipient, sealed)
	return err
}

// EnqueueTemplate adds a durable template notification for use outside the service window.
func (s *Store) EnqueueTemplate(ctx context.Context, userID uuid.UUID, recipient, name, locale string, parameters []string) error {
	payload, _ := json.Marshal(map[string]any{"name": name, "locale": locale, "parameters": parameters})
	sealed, err := s.sealValue(payload)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO message_outbox(user_id,channel,recipient,kind,payload)
		VALUES($1,'whatsapp',$2,'template',$3)`, userID, recipient, sealed)
	return err
}

// ClaimOutbox atomically leases pending messages to one worker.
func (s *Store) ClaimOutbox(ctx context.Context, limit int) ([]OutboxMessage, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT id,channel,recipient,kind,payload,attempts
		FROM message_outbox
		WHERE status IN ('pending','sending') AND available_at <= now()
		ORDER BY id
		FOR UPDATE SKIP LOCKED
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	var messages []OutboxMessage
	for rows.Next() {
		var message OutboxMessage
		if err := rows.Scan(&message.ID, &message.Channel, &message.Recipient, &message.Kind, &message.Payload, &message.Attempts); err != nil {
			rows.Close()
			return nil, err
		}
		raw, err := s.openValue(string(message.Payload))
		if err != nil {
			rows.Close()
			return nil, err
		}
		message.Payload = raw
		messages = append(messages, message)
	}
	rows.Close()
	for _, message := range messages {
		if _, err := tx.Exec(ctx, `
			UPDATE message_outbox SET status='sending',available_at=now()+interval '5 minutes' WHERE id=$1`, message.ID); err != nil {
			return nil, err
		}
	}
	return messages, tx.Commit(ctx)
}

// CompleteOutbox marks a message delivered.
func (s *Store) CompleteOutbox(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE message_outbox SET status='sent',sent_at=now(),attempts=attempts+1 WHERE id=$1`, id)
	return err
}

// RetryOutbox schedules a bounded exponential retry or permanently fails the message.
func (s *Store) RetryOutbox(ctx context.Context, id int64, attempts int, message string) error {
	nextAttempts := attempts + 1
	status := "pending"
	if nextAttempts >= 5 {
		status = "failed"
	}
	delay := time.Duration(1<<min(nextAttempts, 6)) * time.Minute
	_, err := s.pool.Exec(ctx, `
		UPDATE message_outbox
		SET status=$2,attempts=$3,last_error=$4,available_at=$5
		WHERE id=$1`, id, status, nextAttempts, redact.Error(message, redact.DefaultMaxLen), time.Now().Add(delay))
	return err
}

// SetOutboxProviderRef records the provider's message identifier after a
// successful outbound send so the delivery-status webhook can correlate
// async callbacks to the outbox row.
func (s *Store) SetOutboxProviderRef(ctx context.Context, id int64, providerRef string) error {
	_, err := s.pool.Exec(ctx, `UPDATE message_outbox SET provider_ref=$2 WHERE id=$1`, id, providerRef)
	return err
}

// MarkOutboxDelivery reconciles an outbound message from a provider
// delivery-status callback keyed by the provider message identifier.
// delivered=true marks the row delivered; false marks it failed with the
// provider's reason. It returns whether an outbox row matched so callers can
// log unmatched callbacks. Unrecognized status strings are ignored.
func (s *Store) MarkOutboxDelivery(ctx context.Context, providerRef, status, reason string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "delivered", "sent", "success", "ok":
		tag, err := s.pool.Exec(ctx, `UPDATE message_outbox SET status='delivered' WHERE provider_ref=$1`, providerRef)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	case "failed", "undelivered", "rejected", "error", "canceled", "cancelled", "expired":
		tag, err := s.pool.Exec(ctx, `UPDATE message_outbox SET status='failed',last_error=$2 WHERE provider_ref=$1`, providerRef, redact.Error(reason, redact.DefaultMaxLen))
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}
	return false, nil
}

// Metrics returns a compact operational summary.
func (s *Store) Metrics(ctx context.Context) (Metrics, error) {
	var metrics Metrics
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM users),
			count(*),
			count(*) FILTER (WHERE status='succeeded'),
			count(*) FILTER (WHERE status='failed'),
			count(*) FILTER (WHERE status IN ('draft','awaiting_confirmation','initialized','pending')),
			COALESCE(sum(amount_kobo) FILTER (WHERE status='succeeded'),0),
			(SELECT count(*) FROM webhook_deliveries WHERE processing_status='failed'),
			(SELECT count(*) FROM data_orders),
			(SELECT count(*) FROM data_orders WHERE status='fulfilled'),
			(SELECT count(*) FROM data_orders WHERE status='failed'),
			(SELECT count(*) FROM sms_requests)
		FROM payments`).Scan(
		&metrics.Users, &metrics.Payments, &metrics.Succeeded, &metrics.Failed,
		&metrics.Pending, &metrics.VolumeKobo, &metrics.WebhookFailures,
		&metrics.DataOrders, &metrics.DataFulfilled, &metrics.DataFailures, &metrics.SMSRequests,
	)
	if metrics.Payments > 0 {
		metrics.SuccessRate = float64(metrics.Succeeded) / float64(metrics.Payments) * 100
	}
	return metrics, err
}

// PaymentsByMerchantID returns payments linked to a merchant, most recent first.
func (s *Store) PaymentsByMerchantID(ctx context.Context, merchantID uuid.UUID, limit, offset int) ([]PaymentView, error) {
	offset, limit = normalizePageBounds(offset, limit)
	rows, err := s.pool.Query(ctx, `
		SELECT p.id,p.user_id,p.merchant_id,p.amount_kobo,p.currency,p.status,p.provider,
		       p.provider_reference,p.channel,p.recipient,p.checkout_url,p.checkout_token,p.receipt_token,
		       p.merchant_reference,p.metadata,p.purse_id,p.purse_amount_kobo,p.failure_reason,
		       p.created_at,p.updated_at,p.paid_at,
		       u.display_name,u.email,COALESCE(u.whatsapp_number,''),m.name,m.slug,u.last_inbound_at
		FROM payments p
		JOIN users u ON u.id=p.user_id
		JOIN merchants m ON m.id=p.merchant_id
		WHERE p.merchant_id=$1
		ORDER BY p.created_at DESC
		LIMIT $2 OFFSET $3`, merchantID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payments []PaymentView
	for rows.Next() {
		var view PaymentView
		if err := rows.Scan(
			&view.ID, &view.UserID, &view.MerchantID, &view.AmountKobo, &view.Currency,
			&view.Status, &view.Provider, &view.ProviderReference, &view.Channel, &view.Recipient, &view.CheckoutURL,
			&view.CheckoutToken, &view.ReceiptToken, &view.MerchantReference, &view.Metadata, &view.PurseID, &view.PurseAmountKobo, &view.FailureReason,
			&view.CreatedAt, &view.UpdatedAt, &view.PaidAt,
			&view.UserName, &view.UserEmail, &view.WhatsAppNumber, &view.MerchantName, &view.MerchantSlug, &view.LastInboundAt,
		); err != nil {
			return nil, err
		}
		payments = append(payments, view)
	}
	return payments, rows.Err()
}

// formatBulkCoord renders a coordinate for storage in the inbound payload map.
func formatBulkCoord(v float64) string {
	return strconv.FormatFloat(v, 'f', 6, 64)
}

// boolString renders true as "1" and false as "" (keeps the payload compact).
func boolString(b bool) string {
	if b {
		return "1"
	}
	return ""
}
