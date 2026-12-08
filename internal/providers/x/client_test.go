package x

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"whatsapp-payment-demo/internal/ports"
)

func signBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestValidateSignatureAndCRC(t *testing.T) {
	t.Parallel()
	client := New("https://api.x.com", "token", "", "", "", "", "secret", "")
	body := []byte(`{"hello":"world"}`)
	if err := client.ValidateSignature(body, signBody("secret", body)); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := client.ValidateSignature(body, "sha256=bad"); err == nil {
		t.Fatal("invalid signature should fail")
	}
	resp, err := client.CRCResponse("challenge")
	if err != nil {
		t.Fatal(err)
	}
	if resp == "" {
		t.Fatal("expected crc response")
	}
}

func TestParseInboundLegacyDM(t *testing.T) {
	t.Parallel()
	body := []byte(`{"for_user_id":"1","direct_message_events":[{"type":"message_create","id":"dm-1","created_timestamp":"1710000000000","message_create":{"sender_id":"123","target":{"recipient_id":"999"},"message_data":{"text":"hello"}}}]}`)
	msgs, err := ParseInbound(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].ID != "dm-1" || msgs[0].SenderID != "123" || msgs[0].Text != "hello" {
		t.Fatalf("unexpected parse: %#v", msgs)
	}
}

func TestParseInboundV2Event(t *testing.T) {
	t.Parallel()
	body := []byte(`{"data":{"event_type":"MessageCreate","id":"dm-2","text":"hi","sender_id":"55","dm_conversation_id":"c1","created_at":"2026-01-01T00:00:00Z"}}`)
	msgs, err := ParseInbound(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].ID != "dm-2" || msgs[0].SenderID != "55" || msgs[0].Text != "hi" {
		t.Fatalf("unexpected parse: %#v", msgs)
	}
}

func TestSendTextAndInteractive(t *testing.T) {
	t.Parallel()
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/2/dm_conversations/with/123/messages" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if gotAuth := r.Header.Get("Authorization"); gotAuth != "Bearer token" {
			t.Fatalf("unexpected auth: %s", gotAuth)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"data":{"dm_event_id":"1"}}`))
	}))
	defer srv.Close()

	client := New(srv.URL, "token", "", "", "", "", "secret", "bot")
	if err := client.SendText(context.Background(), "123", "hello"); err != nil {
		t.Fatal(err)
	}
	if got["text"] != "hello" {
		t.Fatalf("unexpected payload: %#v", got)
	}
	if err := client.SendInteractive(context.Background(), ports.InteractiveMessage{To: "123", Body: "Pick", Buttons: []ports.InteractiveButton{{ID: "a", Title: "A"}}}); err != nil {
		t.Fatal(err)
	}
	text, _ := got["text"].(string)
	if text == "" || text == "Pick" {
		t.Fatalf("expected interactive fallback text, got %#v", got)
	}
}
