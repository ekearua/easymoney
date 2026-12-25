package unionbank

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Notification is the decrypted Union Bank VAS webhook plaintext.
type Notification struct {
	Transaction NotificationTransaction `json:"transaction"`
	Order       NotificationOrder       `json:"order"`
	Customer    NotificationCustomer    `json:"customer"`
	Code        string                  `json:"code"`
	Message     string                  `json:"message"`
}

// NotificationTransaction carries the bank session reference.
type NotificationTransaction struct {
	ExternalReference string `json:"externalreference"`
}

// NotificationOrder carries the notified order amounts and status.
type NotificationOrder struct {
	Description string `json:"description"`
	Status      string `json:"status"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	AmountPaid  string `json:"amountpaid"`
}

// NotificationCustomer wraps the destination/sender account details.
type NotificationCustomer struct {
	Account NotificationAccount `json:"account"`
}

// NotificationAccount describes the destination and sending account.
type NotificationAccount struct {
	Number              string `json:"number"`
	Bank                string `json:"bank"`
	SenderBankCode      string `json:"senderbankcode"`
	SenderBankName      string `json:"senderbankname"`
	Type                string `json:"type"`
	SenderAccountNumber string `json:"senderaccountnumber"`
	SenderName          string `json:"sendername"`
}

// DecryptNotification decrypts an AES-CBC Union Bank webhook notification.
// It accepts a raw Base64 body, a JSON-quoted Base64 string, or a JSON envelope
// of the form {"encryptedValue":"..."}.
func (c *Client) DecryptNotification(body []byte) (Notification, error) {
	if c == nil {
		return Notification{}, errors.New("unionbank: client is nil")
	}
	keyBytes := []byte(c.privateKey)
	if len(keyBytes) != 16 && len(keyBytes) != 24 && len(keyBytes) != 32 {
		return Notification{}, errors.New("unionbank: private key must be 16, 24, or 32 UTF-8 bytes for AES")
	}
	encrypted, err := extractEncryptedValue(body)
	if err != nil {
		return Notification{}, err
	}
	combined, err := decodeBase64(encrypted)
	if err != nil {
		return Notification{}, fmt.Errorf("unionbank: decode notification: %w", err)
	}
	if len(combined) < aes.BlockSize*2 {
		return Notification{}, errors.New("unionbank: encrypted notification is too short")
	}
	iv := combined[:aes.BlockSize]
	ciphertext := combined[aes.BlockSize:]
	if len(ciphertext)%aes.BlockSize != 0 {
		return Notification{}, errors.New("unionbank: encrypted notification has invalid block length")
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return Notification{}, fmt.Errorf("unionbank: initialize cipher: %w", err)
	}
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)
	plaintext, err = pkcs7Unpad(plaintext, aes.BlockSize)
	if err != nil {
		return Notification{}, err
	}
	var notification Notification
	if err := json.Unmarshal(plaintext, &notification); err != nil {
		return Notification{}, fmt.Errorf("unionbank: decode decrypted notification: %w", err)
	}
	return notification, nil
}

func extractEncryptedValue(body []byte) (string, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "", errors.New("unionbank: empty notification body")
	}
	switch trimmed[0] {
	case '{':
		var envelope struct {
			EncryptedValue string `json:"encryptedValue"`
		}
		if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
			return "", fmt.Errorf("unionbank: decode notification envelope: %w", err)
		}
		if strings.TrimSpace(envelope.EncryptedValue) == "" {
			return "", errors.New("unionbank: notification envelope has no encryptedValue")
		}
		return strings.TrimSpace(envelope.EncryptedValue), nil
	case '"':
		var value string
		if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
			return "", fmt.Errorf("unionbank: decode notification string: %w", err)
		}
		if strings.TrimSpace(value) == "" {
			return "", errors.New("unionbank: empty encrypted notification")
		}
		return strings.TrimSpace(value), nil
	default:
		return trimmed, nil
	}
}

func decodeBase64(value string) ([]byte, error) {
	// Base64 payloads may be line-wrapped by intermediaries; remove ASCII
	// whitespace before decoding.
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, value)
	decoded, err := base64.StdEncoding.DecodeString(compact)
	if err == nil {
		return decoded, nil
	}
	if len(compact)%4 != 0 {
		if raw, rawErr := base64.RawStdEncoding.DecodeString(compact); rawErr == nil {
			return raw, nil
		}
	}
	return nil, err
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if blockSize <= 0 || len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("unionbank: invalid padded notification length")
	}
	padding := int(data[len(data)-1])
	if padding == 0 || padding > blockSize || padding > len(data) {
		return nil, errors.New("unionbank: invalid notification padding")
	}
	for _, b := range data[len(data)-padding:] {
		if int(b) != padding {
			return nil, errors.New("unionbank: invalid notification padding")
		}
	}
	return data[:len(data)-padding], nil
}

// ParseAmountKobo parses a Naira decimal string into integer kobo. It accepts
// at most two decimal places and rejects signs, separators, and precision loss.
func ParseAmountKobo(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, errors.New("unionbank: empty amount")
	}
	wholePart, fracPart, hasFraction := strings.Cut(value, ".")
	if wholePart == "" || !allDigits(wholePart) {
		return 0, fmt.Errorf("unionbank: invalid amount %q", raw)
	}
	if hasFraction {
		if fracPart == "" || len(fracPart) > 2 || !allDigits(fracPart) {
			return 0, fmt.Errorf("unionbank: invalid amount %q", raw)
		}
		for len(fracPart) < 2 {
			fracPart += "0"
		}
	} else {
		fracPart = "00"
	}
	whole, err := strconv.ParseInt(wholePart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("unionbank: invalid amount %q", raw)
	}
	frac, err := strconv.ParseInt(fracPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("unionbank: invalid amount %q", raw)
	}
	if whole > (math.MaxInt64-frac)/100 {
		return 0, fmt.Errorf("unionbank: amount %q is too large", raw)
	}
	return whole*100 + frac, nil
}

// FormatAmountKobo formats integer kobo as a Naira decimal string using only
// integer arithmetic.
func FormatAmountKobo(amountKobo int64) (string, error) {
	if amountKobo <= 0 {
		return "", errors.New("unionbank: amount must be positive")
	}
	return fmt.Sprintf("%d.%02d", amountKobo/100, amountKobo%100), nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
