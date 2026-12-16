package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

const ProviderSimulatedData = "simulated_data"

// DataService coordinates catalog lookup, payment linking, and provider fulfilment.
type DataService struct {
	store                        *store.Store
	payments                     *PaymentService
	provider                     ports.DataProvider
	providerName                 string
	interswitchReferencePrefix   string
	requiresInterswitchReference bool
}

// NewDataService creates the mobile-data order coordinator.
func NewDataService(repository *store.Store, payments *PaymentService, provider ports.DataProvider) *DataService {
	return &DataService{store: repository, payments: payments, provider: provider}
}

// SetInterswitchReferencePrefix configures the Quickteller request-reference
// prefix and enables write-ahead request-reference allocation for Interswitch orders.
func (s *DataService) SetInterswitchReferencePrefix(prefix string) {
	s.interswitchReferencePrefix = strings.TrimSpace(prefix)
	s.requiresInterswitchReference = true
}

// SetProviderName records the configured data rail on new orders and ensures
// pending orders are reconciled only with the provider that accepted them.
func (s *DataService) SetProviderName(provider string) {
	s.providerName = strings.ToLower(strings.TrimSpace(provider))
}

// CreateOrder stores a data order in draft state for a validated plan and phone number.
func (s *DataService) CreateOrder(ctx context.Context, user store.User, channel, recipient, planCode, beneficiaryPhone string) (store.DataOrderView, error) {
	plan, err := s.store.DataPlanByCode(ctx, planCode)
	if err != nil {
		return store.DataOrderView{}, err
	}
	if validator, ok := s.provider.(ports.DataPlanValidator); ok {
		if err := validator.ValidateDataPlan(plan.Code, plan.ProviderSKU, plan.PriceKobo); err != nil {
			return store.DataOrderView{}, err
		}
	}
	phone, err := domain.NormalizeNigerianPhone(beneficiaryPhone)
	if err != nil {
		return store.DataOrderView{}, err
	}
	if validator, ok := s.provider.(ports.DataCustomerValidator); ok {
		if err := validator.ValidateDataCustomer(ctx, plan.ProviderSKU, phone); err != nil {
			return store.DataOrderView{}, errors.New("the mobile number could not be validated; no payment was started")
		}
	}
	for i := 0; i < 5; i++ {
		code, err := domain.NewDataRequestCode()
		if err != nil {
			return store.DataOrderView{}, err
		}
		orderChannel := strings.TrimSpace(channel)
		if orderChannel == "" {
			orderChannel = ChannelWhatsApp
		}
		order, err := s.store.CreateDataOrder(ctx, user.ID, orderChannel, recipient, phone, plan, code, s.providerName)
		if err == nil {
			return order, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "request_code") {
			return store.DataOrderView{}, err
		}
	}
	return store.DataOrderView{}, errors.New("could not allocate a data request code")
}

// CreatePaymentForOrder attaches a card or bank-transfer payment to a data order.
func (s *DataService) CreatePaymentForOrder(ctx context.Context, user store.User, order store.DataOrderView, provider, channel, recipient string) (store.PaymentView, store.DataOrderView, error) {
	merchant, err := s.store.XegoDataMerchant(ctx)
	if err != nil {
		return store.PaymentView{}, store.DataOrderView{}, err
	}
	payment, err := s.payments.CreateDraftForProvider(ctx, user, merchant, order.AmountKobo, provider, channel, recipient)
	if err != nil {
		return store.PaymentView{}, store.DataOrderView{}, err
	}
	order, err = s.store.AttachDataOrderPayment(ctx, order.ID, payment.ID)
	if err != nil {
		return store.PaymentView{}, store.DataOrderView{}, err
	}
	return payment, order, nil
}

// ProcessFulfilments submits newly paid orders once and reconciles persisted
// provider references without repeating an ambiguous money-moving request.
func (s *DataService) ProcessFulfilments(ctx context.Context, limit int) error {
	if s.requiresInterswitchReference && !validInterswitchReferencePrefix(s.interswitchReferencePrefix) {
		return errors.New("interswitch VTU request-reference prefix is not configured")
	}
	orders, err := s.store.ClaimFulfillableDataOrders(ctx, limit)
	if err != nil {
		return err
	}
	var reconciliationErr error
	for _, order := range orders {
		providerReference := strings.TrimSpace(order.ProviderReference)
		isPendingOrderOwnedByAnotherProvider := providerReference != "" && order.Provider != s.providerName
		isUnsubmittedOrderOwnedByAnotherProvider := providerReference == "" && order.Provider != "" &&
			order.Provider != ProviderSimulatedData && order.Provider != s.providerName
		if s.providerName != "" && (isPendingOrderOwnedByAnotherProvider || isUnsubmittedOrderOwnedByAnotherProvider) {
			return fmt.Errorf("data order %s belongs to provider %q, not configured provider %q", order.RequestCode, order.Provider, s.providerName)
		}
		var result ports.DataFulfilmentResult
		var providerErr error
		if providerReference != "" {
			result, providerErr = s.provider.CheckDataStatus(ctx, providerReference)
		} else {
			if validator, ok := s.provider.(ports.DataPlanValidator); ok {
				if err := validator.ValidateDataPlan(order.PlanCode, order.ProviderSKU, order.AmountKobo); err != nil {
					if completeErr := s.store.CompleteDataOrderFulfilment(
						ctx, order.ID, domain.DataOrderFailed, "", "provider catalog item is not valid",
						s.resultOutbox(order, domain.DataOrderFailed, "This data plan is unavailable. Please contact support."),
					); completeErr != nil {
						return completeErr
					}
					continue
				}
			}
			if s.requiresInterswitchReference {
				providerReference, err = s.store.NextInterswitchDataReference(ctx, s.interswitchReferencePrefix)
				if err != nil {
					return err
				}
				if err := s.store.SetDataOrderProviderReference(ctx, order.ID, providerReference); err != nil {
					return err
				}
				order.ProviderReference = providerReference
				order.Provider = "interswitch"
			} else if s.providerName != "" {
				if err := s.store.SetDataOrderProvider(ctx, order.ID, s.providerName); err != nil {
					return err
				}
				order.Provider = s.providerName
			}
			result, providerErr = s.provider.FulfilData(ctx, ports.DataFulfilmentRequest{
				OrderID:           order.ID.String(),
				RequestCode:       order.RequestCode,
				ProviderReference: providerReference,
				NetworkCode:       order.NetworkCode,
				PlanCode:          order.PlanCode,
				ProviderSKU:       order.ProviderSKU,
				BeneficiaryPhone:  order.BeneficiaryPhone,
				CustomerEmail:     order.UserEmail,
				AmountKobo:        order.AmountKobo,
			})
		}
		if result.ProviderReference != "" {
			providerReference = result.ProviderReference
		}
		if providerErr != nil {
			if providerReference == "" {
				if err := s.store.CompleteDataOrderFulfilment(ctx, order.ID, domain.DataOrderFailed, "", providerErr.Error(), s.resultOutbox(order, domain.DataOrderFailed, "The data order could not be submitted. Please contact support.")); err != nil {
					return err
				}
				continue
			}
			message := "provider outcome is unknown; checking status before any resubmission"
			requiresManualReview, err := s.deferFulfilment(ctx, order, providerReference, message)
			if err != nil {
				return err
			}
			if reconciliationErr == nil {
				if requiresManualReview {
					reconciliationErr = fmt.Errorf("data order %s requires manual provider reconciliation: %w", order.RequestCode, providerErr)
				} else {
					reconciliationErr = fmt.Errorf("check data order %s with provider reference %s: %w", order.RequestCode, providerReference, providerErr)
				}
			}
			continue
		}
		status := mapProviderDataStatus(result.Status)
		if status == "" {
			message := firstNonEmptyData(result.Message, "provider outcome is not definitive; awaiting status confirmation")
			requiresManualReview, err := s.deferFulfilment(ctx, order, providerReference, message)
			if err != nil {
				return err
			}
			if requiresManualReview && reconciliationErr == nil {
				reconciliationErr = fmt.Errorf("data order %s requires manual provider reconciliation", order.RequestCode)
			}
			continue
		}
		message := result.Message
		if err := s.store.CompleteDataOrderFulfilment(ctx, order.ID, status, providerReference, message, s.resultOutbox(order, status, message)); err != nil {
			return err
		}
	}
	return reconciliationErr
}

func (s *DataService) deferFulfilment(ctx context.Context, order store.DataOrderView, providerReference, message string) (bool, error) {
	if err := s.store.DeferDataOrderFulfilment(ctx, order.ID, providerReference, message, s.pendingOutbox(order, message)); err != nil {
		return false, err
	}
	updated, err := s.store.DataOrderByID(ctx, order.ID)
	if err != nil {
		return false, err
	}
	return updated.Status == domain.DataOrderManualReview, nil
}

// ApplyProviderResult resolves a pending data order from a provider webhook or requery result.
func (s *DataService) ApplyProviderResult(ctx context.Context, providerReference, providerStatus, message string) (store.DataOrderView, bool, error) {
	var order store.DataOrderView
	var err error
	if s.providerName == "" {
		order, err = s.store.DataOrderByProviderReference(ctx, providerReference)
	} else {
		order, err = s.store.DataOrderByProviderAndReference(ctx, s.providerName, providerReference)
	}
	if err != nil {
		return store.DataOrderView{}, false, err
	}
	target := mapProviderDataStatus(providerStatus)
	if target == "" {
		return order, false, nil
	}
	if err := s.store.CompleteDataOrderFulfilment(ctx, order.ID, target, providerReference, message, s.resultOutbox(order, target, message)); err != nil {
		return order, false, err
	}
	updated, err := s.store.DataOrderByID(ctx, order.ID)
	return updated, true, err
}

func mapProviderDataStatus(status string) domain.DataOrderStatus {
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "delivered", "successful", "transaction successful", "success", "fulfilled":
		return domain.DataOrderFulfilled
	case "complete", "completed":
		return domain.DataOrderFulfilled
	case "failed", "reversed", "cancelled", "canceled", "declined", "rejected":
		return domain.DataOrderFailed
	default:
		return ""
	}
}

func validInterswitchReferencePrefix(prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	if len(prefix) != 4 {
		return false
	}
	for _, r := range prefix {
		if (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

func firstNonEmptyData(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (s *DataService) resultOutbox(order store.DataOrderView, status domain.DataOrderStatus, message string) store.OutboxSpec {
	body := fmt.Sprintf("Xego data order update\n\nStatus: %s\nNetwork: %s\nPlan: %s\nPhone: %s\nRequest code: %s",
		strings.ToUpper(string(status)), order.NetworkName, order.PlanName, order.BeneficiaryPhone, order.RequestCode)
	if status == domain.DataOrderFulfilled {
		body += "\n\nYour data order has been fulfilled."
	} else if message != "" {
		body += "\n\n" + message
	}
	payload, _ := json.Marshal(map[string]any{"body": body})
	return store.OutboxSpec{UserID: order.UserID, Channel: order.Channel, Recipient: order.Recipient, Kind: "text", Payload: payload}
}

func (s *DataService) pendingOutbox(order store.DataOrderView, message string) store.OutboxSpec {
	body := fmt.Sprintf("Xego data order update\n\nStatus: PROCESSING\nNetwork: %s\nPlan: %s\nPhone: %s\nRequest code: %s\n\nPayment has been received. We are confirming fulfilment with the network and will send another update once it is completed.",
		order.NetworkName, order.PlanName, order.BeneficiaryPhone, order.RequestCode)
	if strings.TrimSpace(message) != "" {
		body += "\n\nProvider note: " + strings.TrimSpace(message)
	}
	payload, _ := json.Marshal(map[string]any{"body": body})
	return store.OutboxSpec{UserID: order.UserID, Channel: order.Channel, Recipient: order.Recipient, Kind: "text", Payload: payload}
}

// SMSCommand is a normalized inbound SMS instruction.
type SMSCommand struct {
	Kind        string
	NetworkCode string
	PlanCode    string
	Phone       string
	RequestCode string
}

// ParseSMSCommand parses the customer-facing SMS keyword syntax.
func ParseSMSCommand(body string) (SMSCommand, error) {
	fields := strings.Fields(strings.ToUpper(strings.TrimSpace(body)))
	if len(fields) == 0 {
		return SMSCommand{}, errors.New("empty command")
	}
	switch fields[0] {
	case "DATA":
		if len(fields) == 2 && fields[1] == "HELP" {
			return SMSCommand{Kind: "help"}, nil
		}
		if len(fields) != 4 {
			return SMSCommand{}, errors.New("invalid DATA command")
		}
		return SMSCommand{Kind: "data", NetworkCode: fields[1], PlanCode: fields[2], Phone: fields[3]}, nil
	case "PLANS":
		if len(fields) != 2 {
			return SMSCommand{}, errors.New("invalid PLANS command")
		}
		return SMSCommand{Kind: "plans", NetworkCode: fields[1]}, nil
	case "STATUS":
		if len(fields) != 2 {
			return SMSCommand{}, errors.New("invalid STATUS command")
		}
		return SMSCommand{Kind: "status", RequestCode: fields[1]}, nil
	default:
		return SMSCommand{}, errors.New("unknown command")
	}
}

// HandleSMS processes one inbound SMS command and returns the reply body.
func (s *DataService) HandleSMS(ctx context.Context, messageID, sender, body string) (string, error) {
	normalizedSender, err := domain.NormalizeNigerianPhone(sender)
	if err != nil {
		normalizedSender = normalizePhone(sender)
	}
	fresh, existing, err := s.store.ReserveSMSRequest(ctx, messageID, normalizedSender, body)
	if err != nil {
		return "", err
	}
	if !fresh {
		if strings.TrimSpace(existing.ResponseBody) != "" {
			return existing.ResponseBody, nil
		}
		return smsHelp(), nil
	}
	command, parseErr := ParseSMSCommand(body)
	if parseErr != nil {
		reply := smsHelp()
		_ = s.store.CompleteSMSRequest(ctx, messageID, "", "", "failed", reply, parseErr.Error())
		return reply, nil
	}
	reply, requestCode, err := s.handleParsedSMS(ctx, normalizedSender, command)
	status := "processed"
	errorMessage := ""
	if err != nil {
		status = "failed"
		errorMessage = err.Error()
		reply = replyOrHelp(reply)
	}
	if err := s.store.CompleteSMSRequest(ctx, messageID, command.Kind, requestCode, status, reply, errorMessage); err != nil {
		return "", err
	}
	return reply, nil
}

func (s *DataService) handleParsedSMS(ctx context.Context, sender string, command SMSCommand) (string, string, error) {
	switch command.Kind {
	case "help":
		return smsHelp(), "", nil
	case "plans":
		plans, err := s.store.ListActiveDataPlans(ctx, command.NetworkCode)
		if err != nil {
			return "", "", err
		}
		if len(plans) == 0 {
			return "No active Xego data plans found for that network. Send DATA HELP for examples.", "", nil
		}
		lines := []string{"Xego " + strings.ToUpper(command.NetworkCode) + " plans:"}
		for _, plan := range plans {
			lines = append(lines, fmt.Sprintf("%s %s %s", plan.Code, plan.DisplayName, domain.FormatNGN(plan.PriceKobo)))
		}
		return strings.Join(lines, "\n"), "", nil
	case "status":
		order, err := s.store.DataOrderByRequestCode(ctx, command.RequestCode)
		if err != nil {
			return "We could not find that Xego request code. Check the code and try again.", command.RequestCode, nil
		}
		status := strings.ToUpper(string(order.Status))
		if order.Status == domain.DataOrderManualReview {
			status = "PROCESSING (SUPPORT REVIEW)"
		}
		return fmt.Sprintf("Xego %s: %s %s for %s is %s.", order.RequestCode, order.NetworkName, order.PlanName, order.BeneficiaryPhone, status), order.RequestCode, nil
	case "data":
		network, err := s.store.DataNetworkByCode(ctx, command.NetworkCode)
		if err != nil {
			return "That network is not available. Send PLANS MTN, PLANS AIRTEL, PLANS GLO, or PLANS 9MOBILE.", "", nil
		}
		plan, err := s.store.DataPlanByCode(ctx, command.PlanCode)
		if err != nil || !strings.EqualFold(plan.NetworkCode, network.Code) {
			return "That plan code is not available for " + network.Name + ". Send PLANS " + network.Code + " to see options.", "", nil
		}
		user, err := s.store.GetOrCreateUser(ctx, sender)
		if err != nil {
			return "", "", err
		}
		if user.Email == "" {
			// Card checkout requires an email for the redirect form. SMS-only
			// customers get a deterministic placeholder that keeps card collection
			// out of chat and can be replaced after onboarding.
			if err := s.store.UpdateUserEmail(ctx, user.ID, "sms+"+strings.TrimPrefix(user.WhatsAppNumber, "+")+"@xego.local"); err != nil {
				return "", "", err
			}
			user.Email = "sms+" + strings.TrimPrefix(user.WhatsAppNumber, "+") + "@xego.local"
		}
		order, err := s.CreateOrder(ctx, user, "sms", user.WhatsAppNumber, plan.Code, command.Phone)
		if err != nil {
			return "", "", err
		}
		payment, _, err := s.CreatePaymentForOrder(ctx, user, order, ProviderInterswitch, "sms", user.WhatsAppNumber)
		if err != nil {
			return "", order.RequestCode, err
		}
		return fmt.Sprintf("Xego request %s created: %s %s for %s. Pay %s here: %s. Check status with STATUS %s.",
			order.RequestCode, order.NetworkName, order.PlanName, order.BeneficiaryPhone, domain.FormatNGN(order.AmountKobo), s.payments.HostedCheckoutURL(payment), order.RequestCode), order.RequestCode, nil
	default:
		return smsHelp(), "", nil
	}
}

func smsHelp() string {
	return "Xego Data SMS format: DATA <NETWORK> <PLAN_CODE> <PHONE>. Example: DATA MTN MTN1GB 08031234567. Send PLANS MTN or STATUS XG-DATA-1234."
}

func replyOrHelp(reply string) string {
	if strings.TrimSpace(reply) != "" {
		return reply
	}
	return smsHelp()
}
