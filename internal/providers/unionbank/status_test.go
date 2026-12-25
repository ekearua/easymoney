package unionbank

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func newStatusServer(t *testing.T, response any) (*httptest.Server, *url.Values) {
	t.Helper()
	var captured url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ubn-pwbt-mw/v1/merchant/authenticate":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "token", "expires_in": 1800, "code": "00",
			})
		case "/ubn-pwbt-mw/v1/merchant/account/transaction":
			if r.Method != http.MethodGet {
				t.Fatalf("status method = %s", r.Method)
			}
			captured = r.URL.Query()
			_ = json.NewEncoder(w).Encode(response)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &captured
}

func TestQueryTransactionsByLinkingReference(t *testing.T) {
	t.Parallel()
	srv, query := newStatusServer(t, map[string]any{
		"transactions": []any{
			map[string]any{
				"transaction": map[string]any{
					"reference":         "PAY-1",
					"linkingreference":  "LINK-1",
					"externalreference": "SESSION-1",
					"date":              "2026-12-23 10:11:12 -0700",
				},
				"order": map[string]any{"amount": "1234.56", "description": "Order", "currency": "NGN"},
				"customer": map[string]any{"account": map[string]any{
					"number": "2229775116", "bank": "UBN", "name": "XEGO",
					"senderbankcode": "011", "senderbankname": "First Bank",
					"senderaccountnumber": "0123456789", "sendername": "ADA OKAFOR",
				}},
				"code":    "00",
				"message": "Successful",
			},
		},
		"_metadata": map[string]any{"page": 1, "perpage": 25, "pagecount": 1, "totalcount": 1},
		"code":      "SUCCESS",
		"message":   "Successful",
	})
	client := New(testClientOptions(srv.URL))
	page, err := client.QueryTransactions(context.Background(), TransactionQuery{LinkingReference: "LINK-1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if got := query.Get("linkingreference"); got != "LINK-1" {
		t.Fatalf("linkingreference = %q", got)
	}
	if query.Has("externalreference") || query.Has("accountnumber") || query.Has("page") || query.Has("perpage") {
		t.Fatalf("unexpected extra query params: %v", *query)
	}
	if len(page.Transactions) != 1 {
		t.Fatalf("transactions = %d", len(page.Transactions))
	}
	item := page.Transactions[0]
	want := TransactionItem{
		Reference: "PAY-1", LinkingReference: "LINK-1", ExternalReference: "SESSION-1",
		Date: "2026-12-23 10:11:12 -0700", Amount: "1234.56", Currency: "NGN", Description: "Order",
		AccountNumber: "2229775116", BankName: "UBN", AccountName: "XEGO",
		SenderBankCode: "011", SenderBankName: "First Bank", SenderAccountNumber: "0123456789", SenderName: "ADA OKAFOR",
		Code: "00", Message: "Successful",
	}
	if item != want {
		t.Fatalf("item = %+v, want %+v", item, want)
	}
	if page.Code != "SUCCESS" || page.Metadata.Page != 1 || page.Metadata.PerPage != 25 || page.Metadata.TotalCount != 1 {
		t.Fatalf("unexpected page metadata: %+v", page)
	}
}

func TestQueryTransactionsByAccountNumberDefaultsPagination(t *testing.T) {
	t.Parallel()
	srv, query := newStatusServer(t, map[string]any{
		"transactions": []any{}, "_metadata": map[string]any{"page": 1, "perpage": 25}, "code": "SUCCESS",
	})
	client := New(testClientOptions(srv.URL))
	if _, err := client.QueryTransactions(context.Background(), TransactionQuery{AccountNumber: "2229775116"}); err != nil {
		t.Fatalf("query: %v", err)
	}
	if got := query.Get("accountnumber"); got != "2229775116" {
		t.Fatalf("accountnumber = %q", got)
	}
	if got := query.Get("page"); got != "1" {
		t.Fatalf("page = %q, want 1", got)
	}
	if got := query.Get("perpage"); got != "25" {
		t.Fatalf("perpage = %q, want 25", got)
	}
	if query.Has("linkingreference") || query.Has("externalreference") {
		t.Fatalf("unexpected identifiers in %v", *query)
	}

	srv2, query2 := newStatusServer(t, map[string]any{"transactions": []any{}, "code": "SUCCESS"})
	client2 := New(testClientOptions(srv2.URL))
	if _, err := client2.QueryTransactions(context.Background(), TransactionQuery{AccountNumber: "2229775116", Page: 3, PerPage: 50}); err != nil {
		t.Fatalf("query with paging: %v", err)
	}
	if query2.Get("page") != "3" || query2.Get("perpage") != "50" {
		t.Fatalf("paging = %v", *query2)
	}
}

func TestQueryTransactionsByExternalReference(t *testing.T) {
	t.Parallel()
	srv, query := newStatusServer(t, map[string]any{"transactions": []any{}, "code": "SUCCESS"})
	client := New(testClientOptions(srv.URL))
	if _, err := client.QueryTransactions(context.Background(), TransactionQuery{ExternalReference: "SESSION-1"}); err != nil {
		t.Fatalf("query: %v", err)
	}
	if got := query.Get("externalreference"); got != "SESSION-1" {
		t.Fatalf("externalreference = %q", got)
	}
	if query.Has("linkingreference") || query.Has("accountnumber") {
		t.Fatalf("unexpected identifiers in %v", *query)
	}
}

func TestQueryTransactionsS404ReturnsEmptyPageAndErrNotFound(t *testing.T) {
	t.Parallel()
	srv, _ := newStatusServer(t, map[string]any{
		"transactions": []any{},
		"_metadata":    map[string]any{"pagecount": 0, "totalcount": 0},
		"code":         "S404",
		"message":      "No transaction found for 5062701344",
	})
	client := New(testClientOptions(srv.URL))
	page, err := client.QueryTransactions(context.Background(), TransactionQuery{AccountNumber: "5062701344"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
	if len(page.Transactions) != 0 || page.Code != "S404" {
		t.Fatalf("unexpected page: %+v", page)
	}
}

func TestQueryTransactionsRejectsInvalidQueries(t *testing.T) {
	t.Parallel()
	client := New(testClientOptions("http://127.0.0.1:1"))
	ctx := context.Background()
	if _, err := client.QueryTransactions(ctx, TransactionQuery{}); err == nil {
		t.Fatal("expected missing identifier error")
	}
	if _, err := client.QueryTransactions(ctx, TransactionQuery{LinkingReference: "L", ExternalReference: "E"}); err == nil {
		t.Fatal("expected multiple identifiers error")
	}
	if _, err := client.QueryTransactions(ctx, TransactionQuery{AccountNumber: "1", Page: -1}); err == nil {
		t.Fatal("expected negative page error")
	}
	if _, err := client.QueryTransactions(ctx, TransactionQuery{AccountNumber: "1", PerPage: -1}); err == nil {
		t.Fatal("expected negative perpage error")
	}
}

func TestMapStatus(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"00":   "success",
		"0":    "success",
		" 00 ": "success",
		"S12":  "failed",
		"S12 ": "failed",
		"":     "pending",
		"S10":  "pending",
		"01":   "pending",
		"PAID": "pending",
		"00X":  "pending",
		"s12":  "pending",
	}
	for code, want := range cases {
		if got := MapStatus(code); got != want {
			t.Errorf("MapStatus(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestValidateTransaction(t *testing.T) {
	t.Parallel()
	valid := TransactionItem{AccountNumber: "2229775116", Currency: "NGN", Amount: "1234.56"}
	if err := ValidateTransaction(valid, " 2229775116 ", "NGN", 123_456); err != nil {
		t.Fatalf("valid transaction rejected: %v", err)
	}
	if err := ValidateTransaction(valid, "2229775116", "", 123_456); err != nil {
		t.Fatalf("empty expected currency should default to NGN: %v", err)
	}
	if err := ValidateTransaction(TransactionItem{AccountNumber: "111", Currency: "NGN", Amount: "1234.56"}, "2229775116", "NGN", 123_456); err == nil {
		t.Fatal("expected account mismatch")
	}
	if err := ValidateTransaction(TransactionItem{AccountNumber: "2229775116", Currency: "USD", Amount: "1234.56"}, "2229775116", "NGN", 123_456); err == nil {
		t.Fatal("expected currency mismatch")
	}
	if err := ValidateTransaction(TransactionItem{AccountNumber: "2229775116", Currency: "NGN", Amount: "1234.57"}, "2229775116", "NGN", 123_456); err == nil {
		t.Fatal("expected amount mismatch")
	}
	if err := ValidateTransaction(TransactionItem{AccountNumber: "2229775116", Currency: "NGN", Amount: "bad"}, "2229775116", "NGN", 123_456); err == nil {
		t.Fatal("expected invalid amount error")
	}
	if err := ValidateTransaction(TransactionItem{AccountNumber: "2229775116", Currency: "NGN", Amount: "1234.56"}, "", "NGN", 123_456); err != nil {
		t.Fatalf("empty expected account should skip account check: %v", err)
	}
}
