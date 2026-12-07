package x

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

// Client sends and receives X (Twitter) Direct Messages via the current X API.
type Client struct {
	apiBase       string
	bearerToken   string
	webhookSecret string
	botUserID     string
	http          *http.Client
}

// InboundMessage is the normalized subset of an X DM event needed by Xego.
type InboundMessage struct {
	ID          string
	SenderID    string
	RecipientID string
	Text        string
	Interactive string
	MediaType   string
	MediaID     string
	MediaURL    string
	MediaMime   string
	Caption     string
	Username    string
}

// New creates an X DM client.
func New(apiBase, bearerToken, webhookSecret, botUserID string) *Client {
	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" {
		apiBase = "https://api.x.com"
	}
	return &Client{
		apiBase:       apiBase,
		bearerToken:   strings.TrimSpace(bearerToken),
		webhookSecret: webhookSecret,
		botUserID:     strings.TrimSpace(botUserID),
		http:          &http.Client{Timeout: 15 * time.Second},
	}
}

// ValidateSignature authenticates an X webhook request. It accepts the
// sha256=<hex> HMAC format used by X webhooks. When no secret is configured,
// validation fails closed.
func (c *Client) ValidateSignature(body []byte, signature string) error {
	if c.webhookSecret == "" {
		return errors.New("X webhook secret is not configured")
	}
	signature = strings.TrimSpace(signature)
	const prefix = "sha256="
	if !strings.HasPrefix(strings.ToLower(signature), prefix) {
		return errors.New("missing or malformed X signature")
	}
	actual, err := hex.DecodeString(signature[len(prefix):])
	if err != nil {
		return errors.New("malformed X signature")
	}
	mac := hmac.New(sha256.New, []byte(c.webhookSecret))
	_, _ = mac.Write(body)
	if !hmac.Equal(mac.Sum(nil), actual) {
		return errors.New("invalid X signature")
	}
	return nil
}

// CRCResponse builds the X webhook CRC response token for a crc_token challenge.
func (c *Client) CRCResponse(crcToken string) (string, error) {
	if c.webhookSecret == "" {
		return "", errors.New("X webhook secret is not configured")
	}
	mac := hmac.New(sha256.New, []byte(c.webhookSecret))
	_, _ = mac.Write([]byte(crcToken))
	return "sha256=" + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

type inboundEvent struct {
	Type                string         `json:"type"`
	ID                  string         `json:"id"`
	CreatedTimestamp    string         `json:"created_timestamp"`
	MessageCreate       *messageCreate `json:"message_create"`
	DirectMessageEvents []inboundEvent `json:"direct_message_events"`
}

type messageCreate struct {
	SenderID string `json:"sender_id"`
	Target   struct {
		RecipientID string `json:"recipient_id"`
	} `json:"target"`
	MessageData struct {
		Text     string `json:"text"`
		Entities struct {
			URLs []struct {
				ExpandedURL string `json:"expanded_url"`
				URL         string `json:"url"`
			} `json:"urls"`
		} `json:"entities"`
		Attachment *struct {
			Type  string `json:"type"`
			Media *struct {
				ID            string `json:"id"`
				MediaURL      string `json:"media_url"`
				MediaURLHTTPS string `json:"media_url_https"`
				Type          string `json:"type"`
			} `json:"media"`
		} `json:"attachment"`
		QuickReplyResponse *struct {
			Type     string `json:"type"`
			Metadata string `json:"metadata"`
		} `json:"quick_reply_response"`
	} `json:"message_data"`
}

type v2DMEvent struct {
	EventType        string `json:"event_type"`
	ID               string `json:"id"`
	Text             string `json:"text"`
	SenderID         string `json:"sender_id"`
	DMConversationID string `json:"dm_conversation_id"`
	CreatedAt        string `json:"created_at"`
	Attachments      []struct {
		MediaID string `json:"media_id"`
		Type    string `json:"type"`
	} `json:"attachments"`
}

// ParseInbound extracts DM messages from X webhook payloads. It supports the
// legacy Account Activity style direct_message_events shape and a v2-style
// dm_event wrapper when present.
func ParseInbound(body []byte) ([]InboundMessage, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}

	// Try v2 wrapper: {"data": {...}} or {"dm_events": [...]}
	var v2Wrapper struct {
		Data      *v2DMEvent  `json:"data"`
		DMEvents  []v2DMEvent `json:"dm_events"`
		ForUserID string      `json:"for_user_id"`
	}
	if err := json.Unmarshal(body, &v2Wrapper); err == nil && (v2Wrapper.Data != nil || len(v2Wrapper.DMEvents) > 0) {
		var events []v2DMEvent
		if len(v2Wrapper.DMEvents) > 0 {
			events = v2Wrapper.DMEvents
		} else {
			events = []v2DMEvent{*v2Wrapper.Data}
		}
		out := make([]InboundMessage, 0, len(events))
		for _, ev := range events {
			if strings.TrimSpace(ev.ID) == "" && strings.TrimSpace(ev.Text) == "" && len(ev.Attachments) == 0 {
				continue
			}
			msg := InboundMessage{
				ID:       strings.TrimSpace(ev.ID),
				SenderID: strings.TrimSpace(ev.SenderID),
				Text:     strings.TrimSpace(ev.Text),
			}
			if msg.ID == "" {
				msg.ID = "x:" + msg.SenderID + ":" + strings.TrimSpace(ev.CreatedAt)
			}
			if len(ev.Attachments) > 0 {
				a := ev.Attachments[0]
				msg.MediaID = strings.TrimSpace(a.MediaID)
				switch strings.ToLower(strings.TrimSpace(a.Type)) {
				case "photo", "image":
					msg.MediaType = "image"
					msg.MediaMime = "image/jpeg"
				case "video":
					msg.MediaType = "video"
					msg.MediaMime = "video/mp4"
				case "animated_gif", "gif":
					msg.MediaType = "video"
					msg.MediaMime = "image/gif"
				default:
					if msg.MediaID != "" {
						msg.MediaType = "document"
						msg.MediaMime = "application/octet-stream"
					}
				}
			}
			out = append(out, msg)
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	// Legacy/account-activity style.
	var payload struct {
		ForUserID           string         `json:"for_user_id"`
		DirectMessageEvents []inboundEvent `json:"direct_message_events"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode X webhook: %w", err)
	}
	out := make([]InboundMessage, 0, len(payload.DirectMessageEvents))
	for _, ev := range payload.DirectMessageEvents {
		if ev.Type != "" && ev.Type != "message_create" {
			continue
		}
		if ev.MessageCreate == nil {
			continue
		}
		mc := ev.MessageCreate
		msg := InboundMessage{
			ID:          strings.TrimSpace(ev.ID),
			SenderID:    strings.TrimSpace(mc.SenderID),
			RecipientID: strings.TrimSpace(mc.Target.RecipientID),
			Text:        strings.TrimSpace(mc.MessageData.Text),
		}
		if msg.SenderID == "" {
			continue
		}
		if qr := mc.MessageData.QuickReplyResponse; qr != nil {
			msg.Interactive = strings.TrimSpace(qr.Metadata)
		}
		if att := mc.MessageData.Attachment; att != nil && att.Media != nil {
			msg.MediaID = strings.TrimSpace(att.Media.ID)
			msg.MediaURL = strings.TrimSpace(att.Media.MediaURLHTTPS)
			if msg.MediaURL == "" {
				msg.MediaURL = strings.TrimSpace(att.Media.MediaURL)
			}
			switch strings.ToLower(strings.TrimSpace(att.Media.Type)) {
			case "photo":
				msg.MediaType = "image"
				msg.MediaMime = "image/jpeg"
			case "video":
				msg.MediaType = "video"
				msg.MediaMime = "video/mp4"
			case "animated_gif":
				msg.MediaType = "video"
				msg.MediaMime = "image/gif"
			default:
				msg.MediaType = strings.ToLower(strings.TrimSpace(att.Type))
			}
			if msg.Caption == "" {
				msg.Caption = msg.Text
			}
		}
		if msg.ID == "" {
			msg.ID = "x:" + msg.SenderID + ":" + strings.TrimSpace(ev.CreatedTimestamp)
		}
		out = append(out, msg)
	}
	return out, nil
}

// SendText sends a plain X DM.
func (c *Client) SendText(ctx context.Context, to, body string) error {
	return c.sendDM(ctx, to, map[string]any{"text": body})
}

// SendInteractive degrades interactive menus to text (X DMs do not have
// WhatsApp-style native list/button parity). The numbered options remain
// typeable so existing FSM numeric parsing works.
func (c *Client) SendInteractive(ctx context.Context, message ports.InteractiveMessage) error {
	if len(message.Sections) == 0 && len(message.Buttons) == 0 {
		return c.SendText(ctx, message.To, message.Body)
	}
	var b strings.Builder
	b.WriteString(message.Body)
	if len(message.Sections) > 0 {
		idx := 1
		for _, section := range message.Sections {
			for _, row := range section.Rows {
				line := row.Title
				if row.Description != "" {
					line += " - " + row.Description
				}
				fmt.Fprintf(&b, "\n%d. %s", idx, line)
				idx++
			}
		}
		b.WriteString("\nReply with the option number or name.")
	} else {
		for i, button := range message.Buttons {
			fmt.Fprintf(&b, "\n%d. %s", i+1, button.Title)
		}
		b.WriteString("\nReply with the option number or name.")
	}
	return c.SendText(ctx, message.To, b.String())
}

// SendCheckout sends a payment link as text.
func (c *Client) SendCheckout(ctx context.Context, to, body, url string) error {
	return c.SendLink(ctx, to, body, url, "Pay securely")
}

// SendLink sends a URL CTA as a text message (X DMs support links in text).
func (c *Client) SendLink(ctx context.Context, to, body, url, label string) error {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Open"
	}
	return c.SendText(ctx, to, body+"\n\n"+label+": "+url)
}

// SendTemplate degrades template messages to plain text.
func (c *Client) SendTemplate(ctx context.Context, to, _ string, parameters []string) error {
	return c.SendText(ctx, to, strings.Join(parameters, "\n"))
}

// SendImage attempts to send an image DM. X media upload requires a separate
// chunked upload flow; until configured, this returns a clear error.
func (c *Client) SendImage(ctx context.Context, to string, imageData []byte, caption string) error {
	if len(imageData) == 0 {
		return errors.New("x image is empty")
	}
	// X v2 media upload is not wired in this lightweight adapter yet.
	// Send caption/text so the user still gets the message context.
	if strings.TrimSpace(caption) != "" {
		if err := c.SendText(ctx, to, caption+"\n\n[Image attachment unavailable on X in this deployment]"); err != nil {
			return err
		}
		return nil
	}
	return errors.New("x image send is not configured")
}

// SendLocationRequest is not natively supported by X DMs.
func (c *Client) SendLocationRequest(ctx context.Context, to, body string) error {
	return c.SendText(ctx, to, body+"\n\nPlease reply with your location as text (area or address).")
}

func (c *Client) sendDM(ctx context.Context, to string, messageData map[string]any) error {
	if c.bearerToken == "" {
		return errors.New("X bearer token is not configured")
	}
	to = strings.TrimSpace(to)
	if to == "" {
		return errors.New("x recipient is required")
	}
	// Current X API v2 DM create endpoint.
	endpoint := fmt.Sprintf("%s/2/dm_conversations/with/%s/messages", c.apiBase, to)
	payload := map[string]any{}
	if text, ok := messageData["text"].(string); ok {
		payload["text"] = text
	}
	for k, v := range messageData {
		if k == "text" {
			continue
		}
		payload[k] = v
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("X request: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("X returned %s: %s", resp.Status, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// DownloadMedia fetches media bytes from a URL (X media URLs are typically
// pre-signed/public depending on configuration). Used by App.Download.
func (c *Client) DownloadMedia(ctx context.Context, mediaID, mediaURL string) ([]byte, string, error) {
	if strings.TrimSpace(mediaURL) == "" {
		return nil, "", errors.New("x media URL is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, "", err
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("X media download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, "", fmt.Errorf("X media download returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	mimeType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	// strip params
	if i := strings.Index(mimeType, ";"); i >= 0 {
		mimeType = strings.TrimSpace(mimeType[:i])
	}
	_ = mediaID
	return data, mimeType, nil
}

// BotUserID returns the configured bot user id for echo filtering.
func (c *Client) BotUserID() string { return c.botUserID }

// NormalizeRecipient makes sure IDs are trimmed.
func NormalizeRecipient(value string) string { return strings.TrimSpace(value) }

// ParseTimestamp converts common X timestamp formats to time.
func ParseTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
		// milliseconds since epoch
		if ms > 1_000_000_000_000 {
			return time.UnixMilli(ms).UTC()
		}
		return time.Unix(ms, 0).UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
