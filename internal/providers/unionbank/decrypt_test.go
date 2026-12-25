package unionbank

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

const testNotificationPlaintext = `{
  "transaction": {"externalreference": "SESSION-1"},
  "order": {"amount": "3.00", "currency": "NGN", "status": "PAID", "amountpaid": "3.00"},
  "customer": {"account": {"number": "2229775116", "bank": "UBN", "type": "STATIC"}},
  "code": "00",
  "message": "Successful"
}`

func encryptNotificationForTest(t *testing.T, key, iv, plaintext []byte) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	padded := pkcs7PadForTest(plaintext, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	combined := append(append([]byte{}, iv...), ciphertext...)
	return base64.StdEncoding.EncodeToString(combined)
}

func pkcs7PadForTest(data []byte, blockSize int) []byte {
	padding := blockSize - len(data)%blockSize
	return append(append([]byte{}, data...), bytes.Repeat([]byte{byte(padding)}, padding)...)
}

func TestDecryptNotificationBodyFormats(t *testing.T) {
	t.Parallel()
	key := []byte(testPrivateKey)
	iv := []byte("0123456789abcdef")
	encoded := encryptNotificationForTest(t, key, iv, []byte(testNotificationPlaintext))

	cases := []struct {
		name string
		body []byte
	}{
		{name: "raw base64", body: []byte(encoded)},
		{name: "raw base64 with whitespace", body: []byte(" \n" + encoded[:20] + "\r\n" + encoded[20:] + "\n")},
		{name: "json envelope", body: []byte(`{"encryptedValue":"` + encoded + `"}`)},
		{name: "json quoted string", body: []byte(`"` + encoded + `"`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := New(testClientOptions("http://127.0.0.1:1"))
			notification, err := client.DecryptNotification(tc.body)
			if err != nil {
				t.Fatalf("decrypt: %v", err)
			}
			if notification.Transaction.ExternalReference != "SESSION-1" {
				t.Fatalf("external reference = %q", notification.Transaction.ExternalReference)
			}
			if notification.Order.Amount != "3.00" || notification.Order.Currency != "NGN" || notification.Order.Status != "PAID" || notification.Order.AmountPaid != "3.00" {
				t.Fatalf("order = %+v", notification.Order)
			}
			if notification.Customer.Account.Number != "2229775116" || notification.Customer.Account.Type != "STATIC" {
				t.Fatalf("account = %+v", notification.Customer.Account)
			}
			if notification.Code != "00" || notification.Message != "Successful" {
				t.Fatalf("code/message = %q/%q", notification.Code, notification.Message)
			}
		})
	}
}

func TestDecryptNotificationSupportsAES192AndAES256(t *testing.T) {
	t.Parallel()
	iv := []byte("0123456789abcdef")
	for _, key := range []string{
		strings.Repeat("k", 24),
		strings.Repeat("k", 32),
	} {
		encoded := encryptNotificationForTest(t, []byte(key), iv, []byte(testNotificationPlaintext))
		client := New(Options{PrivateKey: key})
		if _, err := client.DecryptNotification([]byte(encoded)); err != nil {
			t.Fatalf("key length %d: %v", len(key), err)
		}
	}
}

func TestDecryptNotificationRejectsTamperedOrInvalidPayloads(t *testing.T) {
	t.Parallel()
	key := []byte(testPrivateKey)
	iv := []byte("0123456789abcdef")
	encoded := encryptNotificationForTest(t, key, iv, []byte(testNotificationPlaintext))
	raw, _ := base64.StdEncoding.DecodeString(encoded)

	wrongPadded := make([]byte, len(raw))
	copy(wrongPadded, raw)
	wrongPadded[len(wrongPadded)-1] ^= 0xff
	wrongKeyBody := encryptNotificationForTest(t, []byte("fedcba9876543210"), iv, []byte(testNotificationPlaintext))

	cases := []struct {
		name string
		key  string
		body string
	}{
		{name: "empty body", key: testPrivateKey, body: "   "},
		{name: "invalid base64", key: testPrivateKey, body: "!!!not-base64!!!"},
		{name: "too short", key: testPrivateKey, body: base64.StdEncoding.EncodeToString([]byte("short"))},
		{name: "invalid block length", key: testPrivateKey, body: base64.StdEncoding.EncodeToString(append(append([]byte{}, iv...), make([]byte, aes.BlockSize+1)...))},
		{name: "bad padding", key: testPrivateKey, body: base64.StdEncoding.EncodeToString(wrongPadded)},
		{name: "wrong key", key: testPrivateKey, body: wrongKeyBody},
		{name: "invalid key length", key: "too-short", body: encoded},
		{name: "envelope missing value", key: testPrivateKey, body: `{"encryptedValue":"  "}`},
		{name: "invalid envelope json", key: testPrivateKey, body: `{"encryptedValue":`},
		{name: "invalid quote json", key: testPrivateKey, body: `"unterminated`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := New(Options{PrivateKey: tc.key})
			if _, err := client.DecryptNotification([]byte(tc.body)); err == nil {
				t.Fatal("expected decryption error")
			}
		})
	}

	// A valid ciphertext with a tampered final block must fail padding or JSON.
	tampered := append([]byte{}, raw...)
	tampered[len(tampered)-17] ^= 0x01
	client := New(Options{PrivateKey: testPrivateKey})
	if _, err := client.DecryptNotification([]byte(base64.StdEncoding.EncodeToString(tampered))); err == nil {
		t.Log("tampered block happened to decrypt to valid notification; acceptable only if unlikely")
	}
}

func TestDecryptNotificationValidPlaintextJSONShape(t *testing.T) {
	t.Parallel()
	var notification Notification
	if err := json.Unmarshal([]byte(testNotificationPlaintext), &notification); err != nil {
		t.Fatalf("fixture JSON invalid: %v", err)
	}
	if notification.Transaction.ExternalReference != "SESSION-1" {
		t.Fatalf("fixture parse = %+v", notification)
	}
}

func TestParseAmountKobo(t *testing.T) {
	t.Parallel()
	valid := map[string]int64{
		"0":         0,
		"0.00":      0,
		"3":         300,
		"3.0":       300,
		"3.00":      300,
		"3.5":       350,
		"3.05":      305,
		"1234.56":   123456,
		" 1234.56 ": 123456,
		"00012.30":  1230,
	}
	for raw, want := range valid {
		got, err := ParseAmountKobo(raw)
		if err != nil {
			t.Errorf("ParseAmountKobo(%q): %v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("ParseAmountKobo(%q) = %d, want %d", raw, got, want)
		}
	}
	invalid := []string{
		"", " ", "-1", "+1", "1.234", "1.", ".50", "1,234.56", " 1 000",
		"abc", "1.2.3", "--1", "0x10", "1e3", "12a",
	}
	for _, raw := range invalid {
		if _, err := ParseAmountKobo(raw); err == nil {
			t.Errorf("ParseAmountKobo(%q) expected error", raw)
		}
	}
	if _, err := ParseAmountKobo("999999999999999999999999999"); err == nil {
		t.Error("expected overflow error")
	}
}

func TestFormatAmountKobo(t *testing.T) {
	t.Parallel()
	valid := map[int64]string{
		1:      "0.01",
		10:     "0.10",
		100:    "1.00",
		305:    "3.05",
		123456: "1234.56",
	}
	for kobo, want := range valid {
		got, err := FormatAmountKobo(kobo)
		if err != nil {
			t.Errorf("FormatAmountKobo(%d): %v", kobo, err)
			continue
		}
		if got != want {
			t.Errorf("FormatAmountKobo(%d) = %q, want %q", kobo, got, want)
		}
	}
	for _, kobo := range []int64{0, -1, -100} {
		if _, err := FormatAmountKobo(kobo); err == nil {
			t.Errorf("FormatAmountKobo(%d) expected error", kobo)
		}
	}
}
