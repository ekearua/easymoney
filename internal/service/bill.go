package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

type BillService struct {
	store                      *store.Store
	payments                   *PaymentService
	provider                   ports.BillProvider
	providerName               string
	interswitchReferencePrefix string
	itemAmountUnit             string // minor or major
}

func NewBillService(repository *store.Store, payments *PaymentService, provider ports.BillProvider) *BillService {
	return &BillService{store: repository, payments: payments, provider: provider, providerName: "interswitch"}
}

func (s *BillService) SetProviderName(name string) {
	name = strings.TrimSpace(strings.ToLower(name))
	if name != "" {
		s.providerName = name
	}
}
func (s *BillService) SetInterswitchReferencePrefix(prefix string) {
	s.interswitchReferencePrefix = strings.TrimSpace(prefix)
}
func (s *BillService) SetItemAmountUnit(unit string) {
	s.itemAmountUnit = strings.ToLower(strings.TrimSpace(unit))
}

func (s *BillService) ListCategories(ctx context.Context) ([]ports.BillCategory, error) {
	if s.provider == nil {
		return nil, errors.New("bill provider is not configured")
	}
	return s.provider.ListBillCategories(ctx)
}
func (s *BillService) ListBillers(ctx context.Context, categoryID int) ([]ports.BillBiller, error) {
	if s.provider == nil {
		return nil, errors.New("bill provider is not configured")
	}
	return s.provider.ListBillBillers(ctx, categoryID)
}
func (s *BillService) ListItems(ctx context.Context, serviceID int) ([]ports.BillItem, error) {
	if s.provider == nil {
		return nil, errors.New("bill provider is not configured")
	}
	items, err := s.provider.ListBillItems(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	for i := range items {
		amount, err := s.convertProviderAmountKobo(items[i].AmountKobo)
		if err != nil {
			return nil, err
		}
		surcharge, err := s.convertProviderAmountKobo(items[i].SurchargeKobo)
		if err != nil {
			return nil, err
		}
		items[i].AmountKobo = amount
		items[i].SurchargeKobo = surcharge
	}
	return items, nil
}

func (s *BillService) convertProviderAmountKobo(v int64) (int64, error) {
	switch s.itemAmountUnit {
	case "minor":
		return v, nil
	case "major":
		return v * 100, nil
	default:
		if v == 0 {
			return 0, nil
		}
		return 0, fmt.Errorf("INTERSWITCH_VTU_ITEM_AMOUNT_UNIT must be configured as minor or major")
	}
}

func (s *BillService) ValidateCustomer(ctx context.Context, paymentCode, customerID string) (ports.BillCustomerValidation, error) {
	if s.provider == nil {
		return ports.BillCustomerValidation{}, errors.New("bill provider is not configured")
	}
	return s.provider.ValidateBillCustomer(ctx, paymentCode, customerID)
}

func (s *BillService) CreateOrder(ctx context.Context, user store.User, channel, recipient string, input store.BillOrderView, validatedCustomerID string) (store.BillOrderView, error) {
	if strings.TrimSpace(input.PaymentCode) == "" {
		return store.BillOrderView{}, errors.New("select a bill item")
	}
	if strings.TrimSpace(input.CustomerID) == "" {
		return store.BillOrderView{}, errors.New("customer ID is required")
	}
	if strings.TrimSpace(validatedCustomerID) == "" || !strings.EqualFold(strings.TrimSpace(validatedCustomerID), strings.TrimSpace(input.CustomerID)) {
		return store.BillOrderView{}, errors.New("validate the customer before continuing")
	}
	if input.AmountKobo <= 0 {
		return store.BillOrderView{}, errors.New("amount must be greater than zero")
	}
	if input.SurchargeKobo < 0 {
		input.SurchargeKobo = 0
	}
	if input.TotalKobo <= 0 {
		input.TotalKobo = input.AmountKobo + input.SurchargeKobo
	}
	input.UserID = user.ID
	input.Channel = channel
	input.Recipient = recipient
	input.Provider = s.providerName
	return s.store.CreateBillOrder(ctx, input)
}

func (s *BillService) CreatePaymentForOrder(ctx context.Context, user store.User, order store.BillOrderView, provider, channel, recipient string) (store.PaymentView, store.BillOrderView, error) {
	merchant, err := s.store.MerchantBySlug(ctx, "xego-bills")
	if err != nil {
		return store.PaymentView{}, store.BillOrderView{}, err
	}
	payment, err := s.payments.CreateDraftForProvider(ctx, user, merchant, order.TotalKobo, provider, channel, recipient)
	if err != nil {
		return store.PaymentView{}, store.BillOrderView{}, err
	}
	order, err = s.store.AttachBillOrderPayment(ctx, order.ID, payment.ID)
	if err != nil {
		return store.PaymentView{}, store.BillOrderView{}, err
	}
	return payment, order, nil
}

func (s *BillService) ProcessFulfilments(ctx context.Context, limit int) error {
	if s.provider == nil {
		return nil
	}
	if !validInterswitchReferencePrefix(s.interswitchReferencePrefix) {
		return errors.New("interswitch VTU request-reference prefix is not configured")
	}
	orders, err := s.store.ClaimFulfillableBillOrders(ctx, limit)
	if err != nil {
		return err
	}
	for _, order := range orders {
		providerReference := strings.TrimSpace(order.ProviderReference)
		var result ports.BillFulfilmentResult
		var providerErr error
		if providerReference != "" {
			result, providerErr = s.provider.CheckBillStatus(ctx, providerReference)
		} else {
			providerReference, err = s.store.NextInterswitchRequestReference(ctx, s.interswitchReferencePrefix)
			if err != nil {
				return err
			}
			order.ProviderReference = providerReference
			result, providerErr = s.provider.PayBill(ctx, ports.BillFulfilmentRequest{
				PaymentCode:      order.PaymentCode,
				CustomerID:       order.CustomerID,
				CustomerMobile:   order.CustomerID,
				AmountKobo:       order.AmountKobo,
				RequestReference: providerReference,
			})
			if result.ProviderReference == "" {
				result.ProviderReference = providerReference
			}
		}
		if providerErr != nil {
			_, _ = s.store.DeferBillOrderFulfilment(ctx, order.ID, providerReference, "waiting for provider status confirmation")
			_ = s.enqueueStatus(ctx, order, domain.BillOrderReconciliation, "Waiting for provider confirmation", "")
			continue
		}
		switch strings.ToLower(strings.TrimSpace(result.Status)) {
		case "fulfilled":
			if err := s.store.CompleteBillOrderFulfilment(ctx, order.ID, domain.BillOrderFulfilled, result.ProviderReference, result.Token, result.Message); err != nil {
				return err
			}
			s.rememberFulfilledBill(ctx, order)
			_ = s.enqueueStatus(ctx, order, domain.BillOrderFulfilled, result.Message, result.Token)
		case "failed":
			msg := strings.TrimSpace(result.Message)
			if msg == "" {
				msg = "The bill payment failed."
			}
			if err := s.store.CompleteBillOrderFulfilment(ctx, order.ID, domain.BillOrderFailed, result.ProviderReference, "", msg); err != nil {
				return err
			}
			_ = s.enqueueStatus(ctx, order, domain.BillOrderFailed, msg, "")
		default:
			_, err := s.store.DeferBillOrderFulfilment(ctx, order.ID, result.ProviderReference, firstNonEmpty(result.Message, "awaiting provider confirmation"))
			if err != nil {
				return err
			}
			_ = s.enqueueStatus(ctx, order, domain.BillOrderReconciliation, firstNonEmpty(result.Message, "awaiting provider confirmation"), "")
		}
	}
	return nil
}

func (s *BillService) ApplyProviderResult(ctx context.Context, providerReference, providerStatus, message string) (store.BillOrderView, bool, error) {
	target := mapBillProviderStatus(providerStatus)
	if target == "" {
		return store.BillOrderView{}, false, nil
	}
	order, err := s.store.BillOrderByProviderReference(ctx, providerReference)
	if err != nil {
		return store.BillOrderView{}, false, nil
	}
	view, changed, err := s.store.ApplyBillOrderProviderStatus(ctx, providerReference, target, "", message)
	if err == nil && changed {
		if target == domain.BillOrderFulfilled {
			s.rememberFulfilledBill(ctx, order)
		}
		_ = s.enqueueStatus(ctx, order, target, message, "")
	}
	return view, changed, err
}

// rememberFulfilledBill saves the reusable identity of a successful bill.
// Failures are deliberately ignored: saving is a convenience, never a reason
// to hold a fulfilled payment. Provider tokens are never persisted here.
func (s *BillService) rememberFulfilledBill(ctx context.Context, order store.BillOrderView) {
	if s.store == nil || order.UserID == uuid.Nil {
		return
	}
	_, _ = s.store.UpsertSavedBill(ctx, store.SavedBillView{
		UserID:        order.UserID,
		Provider:      s.providerName,
		CategoryID:    order.CategoryID,
		CategoryName:  order.CategoryName,
		BillerID:      order.BillerID,
		BillerName:    order.BillerName,
		ItemID:        order.ItemID,
		ItemName:      order.ItemName,
		PaymentCode:   order.PaymentCode,
		CustomerID:    order.CustomerID,
		CustomerName:  order.CustomerName,
		CustomerField: "",
	})
}

// SavedBillRepayment is the live, fail-closed input for paying a saved bill
// again. Every amount and surcharge is refreshed from the provider at repayment
// time; the saved record supplies only stable identity and the customer ID.
type SavedBillRepayment struct {
	Bill          store.SavedBillView
	CategoryName  string
	BillerName    string
	ItemName      string
	AmountKobo    int64
	SurchargeKobo int64
	TotalKobo     int64
	IsAmountFixed bool
	CustomerID    string
	CustomerName  string
}

// SavedBillRepaymentInput carries explicit overrides supplied by the caller.
// An empty CustomerID means the saved bill's customer is used.
type SavedBillRepaymentInput struct {
	CustomerID string
	AmountKobo int64
}

// PrepareSavedBillRepayment verifies that a saved bill is still payable and
// returns its current price and validated customer. It never uses saved amount
// or saved customer details: unknown amount units, a missing item, and an
// invalid/unconfirmed customer all fail closed.
func (s *BillService) PrepareSavedBillRepayment(ctx context.Context, userID, savedBillID uuid.UUID, input SavedBillRepaymentInput) (SavedBillRepayment, error) {
	if s.provider == nil {
		return SavedBillRepayment{}, errors.New("bill provider is not configured")
	}
	bill, err := s.store.SavedBillByID(ctx, userID, savedBillID)
	if err != nil {
		return SavedBillRepayment{}, err
	}
	customerID := strings.TrimSpace(input.CustomerID)
	if customerID == "" {
		customerID = strings.TrimSpace(bill.CustomerID)
	}
	if customerID == "" {
		return SavedBillRepayment{}, errors.New("saved bill customer is missing")
	}
	items, err := s.ListItems(ctx, bill.BillerID)
	if err != nil {
		return SavedBillRepayment{}, err
	}
	var item ports.BillItem
	found := false
	for _, candidate := range items {
		if candidate.ID == bill.ItemID || candidate.PaymentCode == bill.PaymentCode {
			item = candidate
			found = true
			break
		}
	}
	if !found {
		return SavedBillRepayment{}, errors.New("this bill item is no longer available")
	}
	paymentCode := strings.TrimSpace(item.PaymentCode)
	if paymentCode == "" {
		paymentCode = strings.TrimSpace(bill.PaymentCode)
	}
	if paymentCode == "" {
		return SavedBillRepayment{}, errors.New("this bill cannot be paid right now")
	}
	validation, err := s.ValidateCustomer(ctx, paymentCode, customerID)
	if err != nil {
		return SavedBillRepayment{}, err
	}
	customerName := strings.TrimSpace(validation.CustomerName)
	categoryName := strings.TrimSpace(bill.CategoryName)
	if all, err := s.ListCategories(ctx); err == nil {
		for _, category := range all {
			if category.ID == bill.CategoryID {
				categoryName = category.Name
				break
			}
		}
	}
	billerName := strings.TrimSpace(bill.BillerName)
	if all, err := s.ListBillers(ctx, bill.CategoryID); err == nil {
		for _, biller := range all {
			if biller.ID == bill.BillerID {
				billerName = biller.Name
				break
			}
		}
	}
	itemIsFixed := item.IsAmountFixed || savedBillItemIsFixed(categoryName, billerName, item)
	amount := item.AmountKobo
	if !itemIsFixed {
		amount = input.AmountKobo
	}
	if amount <= 0 {
		return SavedBillRepayment{}, errors.New("enter an amount greater than zero")
	}
	if item.SurchargeKobo < 0 {
		return SavedBillRepayment{}, errors.New("this bill cannot be paid right now")
	}
	return SavedBillRepayment{
		Bill:          bill,
		CategoryName:  categoryName,
		BillerName:    billerName,
		ItemName:      strings.TrimSpace(item.Name),
		AmountKobo:    amount,
		SurchargeKobo: item.SurchargeKobo,
		TotalKobo:     amount + item.SurchargeKobo,
		IsAmountFixed: itemIsFixed,
		CustomerID:    customerID,
		CustomerName:  customerName,
	}, nil
}

func savedBillItemIsFixed(categoryName, billerName string, item ports.BillItem) bool {
	if item.AmountKobo <= 0 {
		return false
	}
	name := strings.ToLower(strings.Join([]string{categoryName, billerName}, " "))
	isDataBundle := strings.Contains(name, "data")
	isTVPackage := strings.Contains(name, "television") ||
		strings.Contains(name, "dstv") ||
		strings.Contains(name, "gotv") ||
		strings.Contains(name, "startimes")
	return isDataBundle || isTVPackage
}

func mapBillProviderStatus(status string) domain.BillOrderStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "delivered", "successful", "success", "fulfilled":
		return domain.BillOrderFulfilled
	case "failed", "reversed", "cancelled", "canceled":
		return domain.BillOrderFailed
	default:
		return ""
	}
}

func (s *BillService) enqueueStatus(ctx context.Context, order store.BillOrderView, status domain.BillOrderStatus, message, token string) error {
	body := fmt.Sprintf("Xego bill payment update\n\nStatus: %s\nBiller: %s\nItem: %s\nCustomer: %s\nAmount: %s\nRequest code: %s",
		strings.ToUpper(string(status)), order.BillerName, order.ItemName, firstNonEmpty(order.CustomerName, order.CustomerID), domain.FormatNGN(order.TotalKobo), order.RequestCode)
	if strings.TrimSpace(token) != "" {
		body += "\nToken: " + strings.TrimSpace(token)
	}
	if status == domain.BillOrderFulfilled {
		body += "\n\nYour bill payment has been completed."
	} else if status == domain.BillOrderFailed {
		body += "\n\nThe bill payment could not be completed. Please contact support if you were charged."
	} else {
		body += "\n\nPayment has been received. We are confirming the bill payment and will send another update once it is completed."
	}
	if strings.TrimSpace(message) != "" && status != domain.BillOrderFulfilled {
		body += "\n\nProvider note: " + strings.TrimSpace(message)
	}
	return s.store.EnqueueTextForChannel(ctx, order.UserID, order.Channel, order.Recipient, body)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
