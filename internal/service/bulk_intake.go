package service

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/store"
)

// Intake field length caps. The public form is unauthenticated, so every
// value is bounded before it reaches validation or the database.
const (
	IntakeMaxNameLen = 120
	IntakeMaxTextLen = 120
)

var (
	intakeNigeriaE164 = regexp.MustCompile(`^\+234\d{10}$`)
	intakeDigitsOnly  = regexp.MustCompile(`^\d+$`)
	intakeVIN         = regexp.MustCompile(`^[A-Z0-9]{13,19}$`)
)

// IntakeValidation is the pure, database-free outcome of validating and
// normalizing one public intake submission (or one staged upload row).
type IntakeValidation struct {
	Input       store.BulkIntakeSubmissionInput
	FieldErrors map[string]string
	Errors      []string
}

// Valid reports whether every required field satisfied its rule.
func (v IntakeValidation) Valid() bool { return len(v.FieldErrors) == 0 }

// NormalizeIntakeVIN removes formatting whitespace and uppercases a VIN before validation or confirmation.
func NormalizeIntakeVIN(vin string) string {
	return strings.ToUpper(strings.Join(strings.Fields(vin), ""))
}

// ValidateIntakeSubmission trims and canonicalizes the parity fields and
// requires every one of them. It does no I/O, so the same function guards the
// public form and a reviewer's re-check before promotion.
func ValidateIntakeSubmission(in store.BulkIntakeSubmissionInput) IntakeValidation {
	in.PhoneE164 = strings.TrimSpace(in.PhoneE164)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.BVN = strings.TrimSpace(in.BVN)
	in.NIN = strings.TrimSpace(in.NIN)
	in.VIN = NormalizeIntakeVIN(in.VIN)
	in.AccountNumber = strings.TrimSpace(in.AccountNumber)
	in.BankName = strings.TrimSpace(in.BankName)
	in.BankCode = strings.TrimSpace(in.BankCode)
	in.AccountName = strings.TrimSpace(in.AccountName)
	in.State = strings.TrimSpace(in.State)
	in.LGA = strings.TrimSpace(in.LGA)
	in.Ward = strings.TrimSpace(in.Ward)
	in.PollingUnit = strings.TrimSpace(in.PollingUnit)

	out := IntakeValidation{
		Input:       in,
		FieldErrors: map[string]string{},
	}
	fail := func(field, message string) {
		out.FieldErrors[field] = message
		out.Errors = append(out.Errors, message)
	}
	required := func(field, value, label string, maxLen int) bool {
		if value == "" {
			fail(field, label+" is required.")
			return false
		}
		if len(value) > maxLen {
			fail(field, label+" is too long.")
			return false
		}
		return true
	}

	if in.PhoneE164 == "" {
		fail("phone", "Phone number is required.")
	} else {
		canonical := domain.CanonicalE164Phone(in.PhoneE164)
		if !intakeNigeriaE164.MatchString(canonical) {
			fail("phone", "Enter a valid Nigerian phone number, e.g. 08012345678.")
		} else {
			out.Input.PhoneE164 = canonical
		}
	}

	required("name", in.DisplayName, "Full name", IntakeMaxNameLen)

	if required("bvn", in.BVN, "BVN", 11) {
		if len(in.BVN) != 11 || !intakeDigitsOnly.MatchString(in.BVN) {
			fail("bvn", "BVN must be exactly 11 digits.")
		}
	}
	if required("nin", in.NIN, "NIN", 11) {
		if len(in.NIN) != 11 || !intakeDigitsOnly.MatchString(in.NIN) {
			fail("nin", "NIN must be exactly 11 digits.")
		}
	}
	if required("vin", in.VIN, "VIN", 19) {
		if !intakeVIN.MatchString(in.VIN) {
			fail("vin", "VIN must be 13 to 19 letters and digits.")
		}
	}
	if required("account_number", in.AccountNumber, "Account number", 10) {
		if len(in.AccountNumber) != 10 || !intakeDigitsOnly.MatchString(in.AccountNumber) {
			fail("account_number", "Account number must be exactly 10 digits.")
		}
	}
	required("bank_name", in.BankName, "Bank name", IntakeMaxNameLen)
	required("account_name", in.AccountName, "Account name", IntakeMaxNameLen)
	required("state", in.State, "State", IntakeMaxTextLen)
	required("lga", in.LGA, "LGA", IntakeMaxTextLen)
	required("ward", in.Ward, "Ward", IntakeMaxTextLen)
	required("polling_unit", in.PollingUnit, "Polling unit", IntakeMaxTextLen)

	return out
}

// CleanIntakeBank resolves the submitted bank name (or an optional Bank Code
// supplied by an upload) against the directory, filling the canonical BankCode
// and BankName in place. A name that is unknown or matches several banks is
// not a hard error: it leaves BankCode empty and returns human-readable
// cleaning notes for the reviewer's bank picker.
func CleanIntakeBank(ctx context.Context, st *store.Store, in *store.BulkIntakeSubmissionInput) ([]string, error) {
	if st == nil {
		return nil, errors.New("bank directory unavailable")
	}
	var notes []string
	if code := strings.TrimSpace(in.BankCode); code != "" {
		bank, err := st.BankByCode(ctx, code)
		if err == nil {
			in.BankCode = bank.Code
			in.BankName = bank.Name
			return nil, nil
		}
		if !errors.Is(err, store.ErrBankNotFound) {
			return nil, err
		}
		in.BankCode = ""
		notes = append(notes, "Bank code was not recognized; confirm the bank from the directory.")
	}
	name := strings.TrimSpace(in.BankName)
	if name == "" {
		return notes, nil
	}
	res, err := ResolveBank(ctx, st, name)
	switch {
	case err == nil:
		// If the only issue was a stale/unknown code plus a resolvable name,
		// the resolved directory entry replaces that note.
		in.BankCode = res.Code
		in.BankName = res.Name
		return nil, nil
	case errors.Is(err, ErrBankNotFound):
		in.BankCode = ""
		notes = append(notes, "Bank name could not be matched to the bank directory; select the bank during review.")
		return notes, nil
	case errors.Is(err, ErrBankAmbiguous):
		in.BankCode = ""
		notes = append(notes, "Bank name matches several banks; select the bank during review.")
		return notes, nil
	default:
		return nil, err
	}
}
