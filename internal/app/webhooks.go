package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/kyc"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/providers/facebookmessenger"
	"whatsapp-payment-demo/internal/providers/instagram"
	"whatsapp-payment-demo/internal/providers/telegram"
	"whatsapp-payment-demo/internal/providers/tiktok"
	"whatsapp-payment-demo/internal/providers/vtpass"
	"whatsapp-payment-demo/internal/providers/whatsapp"
	xprovider "whatsapp-payment-demo/internal/providers/x"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

func (a *App) verifyWhatsAppWebhook(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("hub.mode") != "subscribe" ||
		r.URL.Query().Get("hub.verify_token") != a.cfg.WhatsAppVerifyToken {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(r.URL.Query().Get("hub.challenge")))
}

func (a *App) receiveWhatsAppWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	eventKey := digest(body)
	a.logWebhookBody("whatsapp", body)
	validationErr := a.whatsapp.ValidateSignature(body, r.Header.Get("X-Hub-Signature-256"))
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), "whatsapp", eventKey, validationErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	messages, err := whatsapp.ParseInbound(body)
	if err != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, message := range messages {
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID: message.ID, Channel: service.ChannelWhatsApp, Sender: message.From, Recipient: message.From, Text: message.Text, Interactive: message.Interactive,
			MediaType: message.MediaType, MediaID: message.MediaID, MediaMime: message.MediaMime, Caption: message.Caption,
			Latitude: message.Latitude, Longitude: message.Longitude, Accuracy: message.Accuracy, HasLocation: message.HasLocation,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	w.WriteHeader(http.StatusOK)
}

func (a *App) receiveTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.TelegramEnabled || a.telegram == nil {
		http.Error(w, "telegram disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	validationErr := a.telegram.ValidateSecret(r.Header.Get("X-Telegram-Bot-Api-Secret-Token"))
	updates, parseErr := telegram.ParseInbound(body)
	eventKey := digest(body)
	a.logWebhookBody("telegram", body)
	if len(updates) > 0 {
		eventKey = "update:" + strconv.FormatInt(updates[0].UpdateID, 10)
	}
	deliveryID, fresh, storeErr := a.store.RecordWebhook(r.Context(), service.ChannelTelegram, eventKey, validationErr == nil && parseErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid secret")
		http.Error(w, "invalid secret", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, update := range updates {
		if update.CallbackQueryID != "" {
			_ = a.telegram.AnswerCallback(r.Context(), update.CallbackQueryID)
		}
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID:          "telegram:" + strconv.FormatInt(update.UpdateID, 10),
			Channel:     service.ChannelTelegram,
			Sender:      update.UserID,
			Recipient:   update.ChatID,
			Text:        update.Text,
			Interactive: update.Interactive,
			Username:    update.Username,
			MediaType:   update.MediaType,
			MediaID:     update.MediaID,
			MediaMime:   update.MediaMime,
			Caption:     update.Caption,
			Latitude:    update.Latitude,
			Longitude:   update.Longitude,
			Accuracy:    update.Accuracy,
			HasLocation: update.HasLocation,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	if fresh {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	}
	w.WriteHeader(http.StatusOK)
}

// verifyInstagramWebhook answers Meta's subscription verification handshake
// (hub.mode/hub.verify_token/hub.challenge), mirroring the WhatsApp flow.
func (a *App) verifyInstagramWebhook(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("hub.mode") != "subscribe" ||
		r.URL.Query().Get("hub.verify_token") != a.cfg.InstagramVerifyToken {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(r.URL.Query().Get("hub.challenge")))
}

// receiveInstagramWebhook accepts signed Instagram Messaging events. The
// signature is checked against the raw body before parsing; events are
// recorded for dedup/audit, then normalized messages are enqueued for the
// conversation worker exactly like WhatsApp and Telegram events.
func (a *App) receiveInstagramWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.InstagramEnabled || a.instagram == nil {
		http.Error(w, "instagram disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	a.logWebhookBody("instagram", body)
	if a.cfg.WebhookBodyLogEnabled {
		a.logger.InfoContext(r.Context(), "instagram signature", "signature", r.Header.Get("X-Hub-Signature-256"))
	}
	validationErr := a.instagram.ValidateSignature(body, r.Header.Get("X-Hub-Signature-256"))
	messages, parseErr := instagram.ParseInbound(body)
	eventKey := digest(body)
	if len(messages) > 0 && messages[0].ID != "" {
		eventKey = messages[0].ID
	}
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), service.ChannelInstagram, eventKey, validationErr == nil && parseErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, message := range messages {
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID: message.ID, Channel: service.ChannelInstagram, Sender: message.IGSID, Recipient: message.IGSID,
			Text: message.Text, Interactive: message.Interactive, Username: message.Username,
			MediaType: message.MediaType, MediaID: message.MediaID, MediaURL: message.MediaURL, MediaMime: message.MediaMime, Caption: message.Caption,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	w.WriteHeader(http.StatusOK)
}

// verifyFacebookMessengerWebhook answers Meta's subscription verification
// handshake (hub.mode/hub.verify_token/hub.challenge), mirroring the WhatsApp
// flow.
func (a *App) verifyFacebookMessengerWebhook(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("hub.mode") != "subscribe" ||
		r.URL.Query().Get("hub.verify_token") != a.cfg.FacebookMessengerVerifyToken {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(r.URL.Query().Get("hub.challenge")))
}

// receiveFacebookMessengerWebhook accepts signed Messenger events. The
// signature is checked against the raw body before parsing; events are
// recorded for dedup/audit, then normalized messages are enqueued for the
// conversation worker exactly like the Instagram channel.
func (a *App) receiveFacebookMessengerWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.FacebookMessengerEnabled || a.facebookmessenger == nil {
		http.Error(w, "facebookmessenger disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	a.logWebhookBody("facebookmessenger", body)
	if a.cfg.WebhookBodyLogEnabled {
		a.logger.InfoContext(r.Context(), "facebookmessenger signature", "signature", r.Header.Get("X-Hub-Signature-256"))
	}
	validationErr := a.facebookmessenger.ValidateSignature(body, r.Header.Get("X-Hub-Signature-256"))
	messages, parseErr := facebookmessenger.ParseInbound(body)
	eventKey := digest(body)
	if len(messages) > 0 && messages[0].ID != "" {
		eventKey = messages[0].ID
	}
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), service.ChannelFacebookMessenger, eventKey, validationErr == nil && parseErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, message := range messages {
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID: message.ID, Channel: service.ChannelFacebookMessenger, Sender: message.PSID, Recipient: message.PSID,
			Text: message.Text, Interactive: message.Interactive, Username: message.Username,
			MediaType: message.MediaType, MediaID: message.MediaID, MediaURL: message.MediaURL, MediaMime: message.MediaMime, Caption: message.Caption,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	w.WriteHeader(http.StatusOK)
}

// receiveTikTokWebhook accepts signed TikTok message events, mirroring the
// Telegram flow: validate the signature, record for dedup, enqueue normalized
// messages.
func (a *App) receiveTikTokWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.TikTokEnabled || a.tiktok == nil {
		http.Error(w, "tiktok disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	validationErr := a.tiktok.ValidateSignature(body, r.Header.Get("TikTok-Signature"))
	updates, parseErr := tiktok.ParseInbound(body)
	eventKey := digest(body)
	a.logWebhookBody("tiktok", body)
	if len(updates) > 0 && updates[0].EventID != "" {
		eventKey = updates[0].EventID
	}
	deliveryID, fresh, storeErr := a.store.RecordWebhook(r.Context(), service.ChannelTikTok, eventKey, validationErr == nil && parseErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, update := range updates {
		// Recipient is the outbound reply-to address: the provider conversation
		// id when present, falling back to the open_id for minimal payloads.
		recipient := update.ConversationID
		if recipient == "" {
			recipient = update.OpenID
		}
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID: update.EventID, Channel: service.ChannelTikTok, Sender: update.OpenID, Recipient: recipient,
			Text: update.Text, Username: update.Username, UnionID: update.UnionID,
			MediaType: update.MediaType, MediaURL: update.MediaURL, MediaMime: update.MediaMime, Caption: update.Caption,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	if fresh {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	}
	w.WriteHeader(http.StatusOK)
}

// verifyXWebhook handles X (Twitter) webhook verification. It supports CRC token
// challenges (GET ?crc_token=...) used by X webhooks and returns the HMAC-SHA256
// response token.
func (a *App) verifyXWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.XEnabled || a.x == nil {
		http.Error(w, "x disabled", http.StatusNotFound)
		return
	}
	crcToken := strings.TrimSpace(r.URL.Query().Get("crc_token"))
	if crcToken == "" {
		http.Error(w, "missing crc_token", http.StatusBadRequest)
		return
	}
	token, err := a.x.CRCResponse(crcToken)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"response_token": token})
}

// receiveXWebhook accepts signed X DM webhook events. The signature is checked
// against the raw body before parsing; events are recorded for dedup/audit, then
// normalized messages are enqueued for the conversation worker.
func (a *App) receiveXWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.XEnabled || a.x == nil {
		http.Error(w, "x disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	a.logWebhookBody("x", body)
	signature := r.Header.Get("X-Twitter-Webhooks-Signature")
	if signature == "" {
		signature = r.Header.Get("X-X-Signature-256")
	}
	validationErr := a.x.ValidateSignature(body, signature)
	messages, parseErr := xprovider.ParseInbound(body)
	eventKey := digest(body)
	if len(messages) > 0 && messages[0].ID != "" {
		eventKey = messages[0].ID
	}
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), service.ChannelX, eventKey, validationErr == nil && parseErr == nil, json.RawMessage(`{}`))
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	for _, message := range messages {
		sender := strings.TrimSpace(message.SenderID)
		if sender == "" {
			continue
		}
		// Ignore echo/self messages when bot user id is configured.
		if botID := a.x.BotUserID(); botID != "" && sender == botID {
			continue
		}
		recipient := strings.TrimSpace(message.RecipientID)
		if recipient == "" {
			recipient = sender
		}
		if _, err := a.store.EnqueueInboundMessage(r.Context(), store.InboundMessage{
			ID: message.ID, Channel: service.ChannelX, Sender: sender, Recipient: recipient,
			Text: message.Text, Interactive: message.Interactive, Username: message.Username,
			MediaType: message.MediaType, MediaID: message.MediaID, MediaURL: message.MediaURL, MediaMime: message.MediaMime, Caption: message.Caption,
		}); err != nil {
			_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", err.Error())
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
	}
	_ = a.store.CompleteWebhook(r.Context(), deliveryID, "accepted", "")
	w.WriteHeader(http.StatusOK)
}

func (a *App) receiveSMSWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.SMSEnabled {
		http.Error(w, "sms disabled", http.StatusNotFound)
		return
	}
	secret := r.Header.Get("X-SMS-Webhook-Secret")
	if secret == "" {
		secret = r.Header.Get("X-Xego-SMS-Secret")
	}
	if a.cfg.SMSWebhookSecret == "" || secret != a.cfg.SMSWebhookSecret {
		http.Error(w, "invalid sms secret", http.StatusUnauthorized)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	messageID, sender, text := parseSMSWebhookPayload(r, body)
	if messageID == "" {
		messageID = "sms:" + digest(body)
	}
	if sender == "" || text == "" {
		http.Error(w, "missing sender or text", http.StatusBadRequest)
		return
	}
	reply, err := a.data.HandleSMS(r.Context(), messageID, sender, text)
	if err != nil {
		a.logger.WarnContext(r.Context(), "process SMS webhook", "message_id", messageID, "error", err)
		http.Error(w, "sms processing failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"reply": reply})
}

// receiveSMSStatusWebhook handles delivery-status callbacks from the outbound
// SMS gateway. It is authenticated the same way as the inbound SMS webhook and
// reconciles the outbox row (by provider message identifier) to delivered or
// failed. Unmatched or unrecognized statuses are recorded for audit and respond
// 200 so gateways do not retry forever.
func (a *App) receiveSMSStatusWebhook(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.SMSEnabled {
		http.Error(w, "sms disabled", http.StatusNotFound)
		return
	}
	secret := r.Header.Get("X-SMS-Webhook-Secret")
	if secret == "" {
		secret = r.Header.Get("X-Xego-SMS-Secret")
	}
	if a.cfg.SMSWebhookSecret == "" || secret != a.cfg.SMSWebhookSecret {
		http.Error(w, "invalid sms secret", http.StatusUnauthorized)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	providerRef, status, reason := parseSMSStatusWebhookPayload(r, body)
	if providerRef == "" {
		http.Error(w, "missing provider_ref", http.StatusBadRequest)
		return
	}
	payload, _ := json.Marshal(map[string]string{"provider_ref": providerRef, "status": status, "reason": reason})
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), "sms_status", "sms-status:"+providerRef, true, payload)
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	matched, reconcileErr := a.store.MarkOutboxDelivery(r.Context(), providerRef, status, reason)
	switch {
	case reconcileErr != nil:
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", reconcileErr.Error())
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	case !matched:
		a.logger.WarnContext(r.Context(), "unmatched sms status callback", "provider_ref", providerRef, "status", status)
	}
	_ = a.store.CompleteWebhook(r.Context(), deliveryID, "delivered", "")
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// parseSMSStatusWebhookPayload extracts the provider message identifier, the
// delivery status, and an optional failure reason from a delivery-status
// callback. It accepts the same envelope conventions as the outbound HTTP
// sender (message_id, messageId, msg_id, id, reference) plus provider_ref.
func parseSMSStatusWebhookPayload(r *http.Request, body []byte) (string, string, string) {
	var payload struct {
		ProviderRef string `json:"provider_ref"`
		MessageID   string `json:"message_id"`
		MessageId   string `json:"messageId"`
		MsgID       string `json:"msg_id"`
		ID          string `json:"id"`
		Reference   string `json:"reference"`
		Status      string `json:"status"`
		Error       string `json:"error"`
		Reason      string `json:"reason"`
		Message     string `json:"message"`
	}
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(body, &payload)
	} else if values, err := url.ParseQuery(string(body)); err == nil {
		payload.ProviderRef = values.Get("provider_ref")
		payload.MessageID = values.Get("message_id")
		payload.MsgID = values.Get("msg_id")
		payload.ID = values.Get("id")
		payload.Reference = values.Get("reference")
		payload.Status = values.Get("status")
		payload.Error = values.Get("error")
		payload.Reason = values.Get("reason")
		payload.Message = values.Get("message")
	}
	providerRef := strings.TrimSpace(payload.ProviderRef)
	if providerRef == "" {
		providerRef = strings.TrimSpace(payload.MessageID)
	}
	if providerRef == "" {
		providerRef = strings.TrimSpace(payload.MessageId)
	}
	if providerRef == "" {
		providerRef = strings.TrimSpace(payload.MsgID)
	}
	if providerRef == "" {
		providerRef = strings.TrimSpace(payload.ID)
	}
	if providerRef == "" {
		providerRef = strings.TrimSpace(payload.Reference)
	}
	reason := strings.TrimSpace(payload.Reason)
	if reason == "" {
		reason = strings.TrimSpace(payload.Error)
	}
	if reason == "" {
		reason = strings.TrimSpace(payload.Message)
	}
	return providerRef, strings.TrimSpace(payload.Status), reason
}

// receiveInterswitchWebhook handles the Interswitch outbound webhook. The
// body is a signed JSON event (TRANSACTION.CREATED/UPDATED/COMPLETED)
// authenticated via the X-Interswitch-Signature header using the dashboard
// webhook secret. The event itself is not authoritative: it is recorded for
// audit/dedup, and only a terminal COMPLETED event triggers a server-side
// requery before value is delivered.
func (a *App) receiveInterswitchWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	event, validationErr := a.interswitch.ValidateWebhook(body, r.Header.Get("X-Interswitch-Signature"))
	eventKey := digest(body)
	if event.Reference != "" {
		eventKey = event.Event + ":" + event.Reference
	}
	payload := json.RawMessage(`{}`)
	if validationErr == nil {
		payload, _ = json.Marshal(store.GatewayEvent{Event: event.Event, Reference: event.Reference})
	}
	deliveryID, fresh, err := a.store.RecordWebhook(r.Context(), "interswitch", eventKey, validationErr == nil, payload)
	if err != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if validationErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = a.store.CompleteWebhook(context.Background(), deliveryID, "delivered", "")
	if !fresh {
		return
	}
	// Standing-account (reusable DVA) credits are not payment-scoped: their
	// reference has no payment row, so they are ingested before the payment
	// requery below — which fails for an unknown reference and would otherwise
	// swallow the credit. A standing notification never continues into the
	// payment path.
	if a.handleInterswitchStandingCredit(r.Context(), event, body) {
		return
	}
	if event.Reference == "" {
		return
	}
	// Only a terminal notification should trigger a confirmation requery.
	// CREATED/UPDATED are recorded (dedup + audit) but carry no final status.
	if !a.payments.IsGatewaySuccessEvent(service.ProviderInterswitch, event.Event) {
		return
	}
	// The webhook itself is not trusted; requery is authoritative.
	payment, _, err := a.payments.VerifyAndApply(r.Context(), event.Reference, "interswitch.webhook")
	if err != nil {
		a.logger.WarnContext(r.Context(), "interswitch webhook verify failed", "reference", event.Reference, "error", err)
		return
	}
	a.logger.InfoContext(r.Context(), "interswitch webhook verified", "reference", event.Reference, "status", payment.Status)
	// Complete any browser web flow that created this payment (guarded, so a
	// race with the return-page callback cannot double-send).
	a.maybeCompleteWebFlowForPayment(r.Context(), payment)
}

// handleInterswitchStandingCredit ingests bank-transfer credits that settle a
// standing (reusable) virtual account rather than a payment-scoped DVA. A
// success notification whose payload carries a standing account number is
// recorded idempotently (by provider reference) and the matching wallet credit
// is applied exactly once. Matching standing accounts are owned by users, so a
// credit is never double-counted across retried webhook deliveries.
//
// It reports whether the notification was a standing-account credit — i.e. its
// account number resolved to a reservation — in which case the caller must keep
// it out of the payment requery path, because a standing credit has no payment
// row. An unresolved account number falls back to the payment path.
func (a *App) handleInterswitchStandingCredit(ctx context.Context, event ports.GatewayWebhook, body []byte) bool {
	if !a.payments.IsGatewaySuccessEvent(service.ProviderInterswitch, event.Event) {
		return false
	}
	credit, ok, err := parseInterswitchStandingCredit(body, event.Reference)
	if err != nil {
		return false
	}
	if !ok {
		return false
	}
	// Only a number that resolves to a standing reservation is a standing
	// credit: a payment-scoped DVA number is not in the table, so such a
	// notification keeps its normal payment requery.
	account, err := a.store.StandingAccountByNumber(ctx, credit.AccountNumber)
	if err != nil {
		return false
	}
	if credit.AmountKobo <= 0 {
		return true
	}
	applied, err := a.applyStandingCreditMirror(ctx, account, credit)
	if err != nil {
		a.logger.WarnContext(ctx, "standing credit record/apply failed", "reference", credit.Reference, "error", err)
		return true
	}
	if applied {
		a.logger.InfoContext(ctx, "standing account credit applied", "reference", credit.Reference, "user", account.UserID, "amount_kobo", credit.AmountKobo)
		// Bank credits run through the same transaction-monitoring rules as
		// card payments, so a structuring or velocity pattern cannot hide by
		// switching rail to a reusable account number.
		a.monitorStandingCredit(ctx, account.UserID, credit.Reference, credit.AmountKobo)
	}
	return true
}

type interswitchStandingCredit struct {
	AccountNumber string
	Reference     string
	AmountKobo    int64
}

// parseInterswitchStandingCredit accepts the documented nested transaction
// webhook shape and the legacy flat shape used by older provider adapters.
func parseInterswitchStandingCredit(body []byte, eventReference string) (interswitchStandingCredit, bool, error) {
	var payload struct {
		ResolverReference string `json:"resolverReference"`
		AccountNumber     string `json:"accountNumber"`
		Amount            string `json:"amount"`
		TransactionAmount int64  `json:"transactionAmount"`
		Reference         string `json:"reference"`
		Data              struct {
			RetrievalReferenceNumber string `json:"retrievalReferenceNumber"`
			AccountNumber            string `json:"accountNumber"`
			Amount                   int64  `json:"amount"`
			MerchantReference        string `json:"merchantReference"`
			PaymentReference         string `json:"paymentReference"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return interswitchStandingCredit{}, false, err
	}

	accountNumber := firstNonEmpty(
		payload.ResolverReference,
		payload.AccountNumber,
		payload.Data.RetrievalReferenceNumber,
		payload.Data.AccountNumber,
	)
	reference := firstNonEmpty(
		payload.Reference,
		payload.Data.MerchantReference,
		payload.Data.PaymentReference,
		eventReference,
	)
	amountKobo := payload.TransactionAmount
	if amountKobo == 0 {
		amountKobo = payload.Data.Amount
	}
	if amountKobo == 0 {
		amountKobo, _ = strconv.ParseInt(strings.TrimSpace(payload.Amount), 10, 64)
	}
	if len(accountNumber) < 8 || reference == "" {
		return interswitchStandingCredit{}, false, nil
	}
	return interswitchStandingCredit{
		AccountNumber: accountNumber,
		Reference:     reference,
		AmountKobo:    amountKobo,
	}, true, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// monitorStandingCredit feeds one applied bank-transfer credit through the
// transaction-monitoring rules together with the customer's recent history on
// every rail. Alerts are attributed to the credited user and deduped by the
// bank reference, so a retried delivery never alerts twice.
func (a *App) monitorStandingCredit(ctx context.Context, userID uuid.UUID, reference string, amountKobo int64) {
	raised, err := a.store.RunTransactionMonitorForInput(ctx, kyc.TransactionInput{
		Rail:             kyc.RailStandingCredit,
		Reference:        reference,
		UserID:           userID,
		MerchantName:     "Standing account",
		MerchantCategory: "Bank transfer",
		AmountKobo:       amountKobo,
		PaidAt:           time.Now().UTC(),
	}, a.monitorConfig())
	if err != nil {
		a.logger.WarnContext(ctx, "standing credit monitor failed", "reference", reference, "error", err)
		return
	}
	if raised > 0 {
		a.logger.InfoContext(ctx, "standing credit monitoring raised alerts", "reference", reference, "user", userID.String(), "alerts", raised)
	}
}

// vtpassWebhookSecretValid reports whether the VTPass callback is authorized.
// C28: the shared secret is carried in the X-VTPass-Webhook-Secret header and
// never in the URL. A query-parameter secret is deliberately ignored, so a
// poisoned webhook URL cannot authenticate and URLs are never logged with the
// secret in them. An empty configured secret disables the check (backlog
// default; VTPASS_WEBHOOK_SECRET should be set in production).
func vtpassWebhookSecretValid(configured, receivedHeader string) bool {
	return configured == "" || receivedHeader == configured
}

func (a *App) receiveVTPassWebhook(w http.ResponseWriter, r *http.Request) {
	if a.cfg.DataProvider != "" && !strings.EqualFold(a.cfg.DataProvider, "vtpass") {
		http.NotFound(w, r)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	secretValid := vtpassWebhookSecretValid(a.cfg.VTPassWebhookSecret, r.Header.Get("X-VTPass-Webhook-Secret"))
	event, parseErr := vtpass.ParseWebhook(body)
	eventKey := digest(body)
	if event.Reference != "" {
		eventKey = "vtpass:" + event.Reference
	}
	payload := json.RawMessage(`{}`)
	if parseErr == nil {
		payload, _ = json.Marshal(map[string]string{"reference": event.Reference, "status": event.Status, "message": event.Message})
	}
	deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), "vtpass", eventKey, secretValid && parseErr == nil, payload)
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	if !secretValid {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "invalid secret")
		http.Error(w, "invalid secret", http.StatusUnauthorized)
		return
	}
	if parseErr != nil {
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "failed", parseErr.Error())
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"response": "success"})
}

func parseSMSWebhookPayload(r *http.Request, body []byte) (string, string, string) {
	var payload struct {
		ID      string `json:"id"`
		Message string `json:"message_id"`
		From    string `json:"from"`
		Sender  string `json:"sender"`
		Body    string `json:"body"`
		Text    string `json:"text"`
	}
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(body, &payload)
	} else if values, err := url.ParseQuery(string(body)); err == nil {
		payload.ID = values.Get("id")
		payload.Message = values.Get("message_id")
		payload.From = values.Get("from")
		payload.Sender = values.Get("sender")
		payload.Body = values.Get("body")
		payload.Text = values.Get("text")
	}
	id := strings.TrimSpace(payload.ID)
	if id == "" {
		id = strings.TrimSpace(payload.Message)
	}
	sender := strings.TrimSpace(payload.From)
	if sender == "" {
		sender = strings.TrimSpace(payload.Sender)
	}
	text := strings.TrimSpace(payload.Body)
	if text == "" {
		text = strings.TrimSpace(payload.Text)
	}
	return id, sender, text
}
