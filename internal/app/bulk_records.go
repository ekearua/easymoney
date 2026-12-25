package app

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

// recipientFilterFromRequest reads the shared geography/verification filters.
func recipientFilterFromRequest(r *http.Request) store.RecipientFilter {
	q := r.URL.Query()
	return store.RecipientFilter{
		State:        strings.TrimSpace(q.Get("state")),
		LGA:          strings.TrimSpace(q.Get("lga")),
		Ward:         strings.TrimSpace(q.Get("ward")),
		PollingUnit:  strings.TrimSpace(q.Get("polling_unit")),
		Verification: strings.TrimSpace(q.Get("verification")),
		Query:        strings.TrimSpace(q.Get("q")),
	}
}

// merchantRecipientGroups lists existing groups and invites; only empty,
// unowned groups may be removed by the merchant.
func (a *App) merchantRecipientGroups(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	groups, err := a.store.ListRecipientGroups(r.Context(), merchantID)
	if err != nil {
		http.Error(w, "recipient groups unavailable", http.StatusInternalServerError)
		return
	}
	invites, err := a.store.ListGroupLeaderInvites(r.Context(), merchantID)
	if err != nil {
		http.Error(w, "group leader invites unavailable", http.StatusInternalServerError)
		return
	}
	var createdURL string
	if cookie, err := r.Cookie("group_leader_invite_url"); err == nil {
		if raw, err := base64.RawURLEncoding.DecodeString(cookie.Value); err == nil {
			createdURL = string(raw)
		}
		http.SetCookie(w, &http.Cookie{
			Name: "group_leader_invite_url", Path: "/merchant/records/groups", MaxAge: -1,
			HttpOnly: true, Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode,
		})
	}
	a.renderMerchant(w, "merchant_recipient_groups.html", r, "Group leaders", map[string]any{
		"Groups": groups, "Invites": invites, "CreatedURL": createdURL,
		"Error": r.URL.Query().Get("error"),
		"Created": r.URL.Query().Get("created") == "1",
		"Revoked": r.URL.Query().Get("revoked") == "1",
		"Deleted": r.URL.Query().Get("deleted") == "1",
	})
}

// merchantRecipientGroupDelete removes only unowned groups with no recipients or submissions.
func (a *App) merchantRecipientGroupDelete(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid group", http.StatusBadRequest)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	if err := a.store.DeleteRecipientGroup(r.Context(), merchantID, id); err != nil {
		if errors.Is(err, store.ErrRecipientGroupNotFound) {
			http.Redirect(w, r, "/merchant/records/groups?error=Group+not+found", http.StatusSeeOther)
			return
		}
		if errors.Is(err, store.ErrRecipientGroupNotEmpty) {
			http.Redirect(w, r, "/merchant/records/groups?error=Only+unowned+groups+without+recipients+or+submissions+can+be+removed", http.StatusSeeOther)
			return
		}
		http.Error(w, "could not remove group", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.group_removed", "merchant_recipient_group", id.String(), nil)
	http.Redirect(w, r, "/merchant/records/groups?deleted=1", http.StatusSeeOther)
}

// merchantGroupLeaderInviteCreate issues a single-use registration link tied to
// this merchant. The raw token is shown once so only the invite holder can
// register a group under the merchant.
func (a *App) merchantGroupLeaderInviteCreate(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	label := strings.TrimSpace(r.FormValue("label"))
	if utf8.RuneCountInString(label) > 120 {
		http.Redirect(w, r, "/merchant/records/groups?error=Label+must+be+120+characters+or+fewer", http.StatusSeeOther)
		return
	}
	ttlHours := 168
	if raw := strings.TrimSpace(r.FormValue("ttl_hours")); raw != "" {
		if hours, err := strconv.Atoi(raw); err == nil && hours > 0 {
			ttlHours = hours
		}
	}
	var createdBy *uuid.UUID
	if memberID := merchantMemberIDFromContext(r.Context()); memberID != uuid.Nil {
		createdBy = &memberID
	}
	invite, token, err := a.store.CreateGroupLeaderInvite(r.Context(), merchantIDFromContext(r.Context()), createdBy, label, time.Duration(ttlHours)*time.Hour)
	if err != nil {
		http.Error(w, "could not create group leader invite", http.StatusInternalServerError)
		return
	}
	createdURL := a.intakePublicBaseURL(r) + "/group-leader/register?invite=" + url.QueryEscape(token)
	http.SetCookie(w, &http.Cookie{
		Name: "group_leader_invite_url", Value: base64.RawURLEncoding.EncodeToString([]byte(createdURL)),
		Path: "/merchant/records/groups", MaxAge: 60,
		HttpOnly: true, Secure: a.cfg.Environment == "production", SameSite: http.SameSiteStrictMode,
	})
	a.audit(r, "merchant.records.group_leader_invite_created", "group_leader_invite", invite.ID.String(), map[string]any{
		"label":      label,
		"expires_at": invite.ExpiresAt.UTC().Format(time.RFC3339),
	})
	http.Redirect(w, r, "/merchant/records/groups?created=1", http.StatusSeeOther)
}

// merchantGroupLeaderInviteRevoke disables an unused registration invite.
func (a *App) merchantGroupLeaderInviteRevoke(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	id, err := uuid.Parse(strings.TrimSpace(chi.URLParam(r, "id")))
	if err != nil {
		http.Error(w, "invalid invite", http.StatusBadRequest)
		return
	}
	if err := a.store.RevokeGroupLeaderInvite(r.Context(), merchantIDFromContext(r.Context()), id); err != nil {
		if errors.Is(err, store.ErrGroupLeaderInviteInvalid) {
			http.Redirect(w, r, "/merchant/records/groups?error=Invite+is+no+longer+active", http.StatusSeeOther)
			return
		}
		http.Error(w, "could not revoke invite", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.group_leader_invite_revoked", "group_leader_invite", id.String(), nil)
	http.Redirect(w, r, "/merchant/records/groups?revoked=1", http.StatusSeeOther)
}

// merchantRecords lists the merchant's recipient records.
func (a *App) merchantRecords(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	filter := recipientFilterFromRequest(r)
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	if page < 1 {
		page = 1
	}
	const pageSize = 100
	rows, err := a.store.ListBulkRecipients(r.Context(), merchantID, filter, pageSize, (page-1)*pageSize)
	if err != nil {
		http.Error(w, "records unavailable", http.StatusInternalServerError)
		return
	}
	count, err := a.store.CountBulkRecipients(r.Context(), merchantID, filter)
	if err != nil {
		http.Error(w, "records unavailable", http.StatusInternalServerError)
		return
	}
	centers, _ := a.store.ListMerchantCenters(r.Context(), merchantID)
	states := service.NigeriaStates
	lgasByState := service.NigeriaLGAsByState
	settings, err := a.store.MerchantBulkSettings(r.Context(), merchantID)
	if err != nil {
		http.Error(w, "records unavailable", http.StatusInternalServerError)
		return
	}
	a.renderMerchant(w, "merchant_records.html", r, "Recipient records", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Rows":             rows, "Filter": filter, "Count": count, "Centers": centers,
		"LocationEnabled": settings.LocationRequired,
		"Page":            page, "HasNext": page*pageSize < count,
		"Saved": r.URL.Query().Get("saved"), "Error": r.URL.Query().Get("error"),
		"Staged": r.URL.Query().Get("staged"), "Notice": r.URL.Query().Get("notice"),
		"States": states, "LGAsByState": lgasByState,
	})
}

// merchantRecordDetail shows one record with its payment history.
func (a *App) merchantRecordDetail(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid record", http.StatusBadRequest)
		return
	}
	recipient, err := a.store.BulkRecipientByID(r.Context(), merchantID, id)
	if err != nil {
		http.Error(w, "record not found", http.StatusNotFound)
		return
	}
	summary, _ := a.store.RecipientPaymentSummary(r.Context(), merchantID, id)
	history, _ := a.store.RecipientPaymentHistory(r.Context(), merchantID, id, 50)
	centers, _ := a.store.ListMerchantCenters(r.Context(), merchantID)
	settings, err := a.store.MerchantBulkSettings(r.Context(), merchantID)
	if err != nil {
		http.Error(w, "record unavailable", http.StatusInternalServerError)
		return
	}
	a.renderMerchant(w, "merchant_record_detail.html", r, recipient.DisplayName+" � record", map[string]any{"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Recipient": recipient, "Summary": summary, "History": history, "Centers": centers,
		"LocationEnabled": settings.LocationRequired,
		"Saved":           r.URL.Query().Get("saved") == "1", "Error": r.URL.Query().Get("error"),
	})
}

// merchantRecordSave creates or edits a record from the form.
func (a *App) merchantRecordSave(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	input := store.BulkRecipientInput{
		PhoneE164:     r.FormValue("phone"),
		DisplayName:   r.FormValue("name"),
		BVN:           r.FormValue("bvn"),
		NIN:           r.FormValue("nin"),
		VIN:           r.FormValue("vin"),
		AccountNumber: r.FormValue("account_number"),
		BankName:      r.FormValue("bank_name"),
		BankCode:      r.FormValue("bank_code"),
		AccountName:   r.FormValue("account_name"),
		State:         r.FormValue("state"),
		LGA:           r.FormValue("lga"),
		Ward:          r.FormValue("ward"),
		PollingUnit:   r.FormValue("polling_unit"),
		SourceFile:    r.FormValue("source_file"),
		Source:        "manual",
	}
	if centerID := strings.TrimSpace(r.FormValue("center_id")); centerID != "" && a.recordLocationEnabled(r, merchantID) {
		if parsed, err := uuid.Parse(centerID); err == nil {
			input.CenterID = &parsed
		}
	}
	recipient, err := a.store.UpsertBulkRecipient(r.Context(), merchantID, input)
	if err != nil {
		http.Error(w, "could not save record: "+err.Error(), http.StatusBadRequest)
		return
	}
	a.audit(r, "merchant.records.saved", "bulk_recipient", recipient.ID.String(), map[string]any{
		"state": recipient.State, "lga": recipient.LGA,
	})
	http.Redirect(w, r, "/merchant/records/"+recipient.ID.String()+"?saved=1", http.StatusSeeOther)
}

// merchantRecordVerify records the records role's manual attestation.
func (a *App) merchantRecordVerify(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid record", http.StatusBadRequest)
		return
	}
	status := strings.TrimSpace(r.FormValue("status"))
	if status != store.RecipientVerified && status != store.RecipientRejected && status != store.RecipientUnverified {
		http.Error(w, "invalid verification status", http.StatusBadRequest)
		return
	}
	if err := a.store.SetBulkRecipientVerification(r.Context(), merchantID, id,
		merchantMemberIDFromContext(r.Context()), status, r.FormValue("note")); err != nil {
		http.Error(w, "could not save verification", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.verification_updated", "bulk_recipient", id.String(), map[string]any{"status": status})
	http.Redirect(w, r, "/merchant/records/"+id.String()+"?saved=1", http.StatusSeeOther)
}

// merchantRecordDelete removes a recipient record. The route is gated to the
// records role, and the owner (who always passes role checks) can remove
// records too.
func (a *App) merchantRecordDelete(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid record", http.StatusBadRequest)
		return
	}
	if err := a.store.DeleteBulkRecipient(r.Context(), merchantID, id); err != nil {
		http.Error(w, "could not delete record", http.StatusInternalServerError)
		return
	}
	a.audit(r, "merchant.records.deleted", "bulk_recipient", id.String(), nil)
	http.Redirect(w, r, "/merchant/records", http.StatusSeeOther)
}

// merchantRecordImport parses an uploaded Records Template file and stages each
// row into the intake cleaning table. Nothing is promoted to center_users here.
func (a *App) merchantRecordImport(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Redirect(w, r, "/merchant/records?error=Choose+a+CSV+or+XLSX+file", http.StatusSeeOther)
		return
	}
	defer file.Close()
	var centerID *uuid.UUID
	if raw := strings.TrimSpace(r.FormValue("center_id")); raw != "" && a.recordLocationEnabled(r, merchantID) {
		if parsed, err := uuid.Parse(raw); err == nil {
			centerID = &parsed
		}
	}
	rows, problems := parseRecordsFile(file, header.Filename, centerID, header.Filename)
	if len(rows) == 0 {
		http.Redirect(w, r, "/merchant/records?error=No+usable+rows+found+in+that+file", http.StatusSeeOther)
		return
	}
	staged := 0
	for i := range rows {
		input := store.BulkIntakeSubmissionInput{
			PhoneE164:     rows[i].PhoneE164,
			DisplayName:   rows[i].DisplayName,
			BVN:           rows[i].BVN,
			NIN:           rows[i].NIN,
			VIN:           rows[i].VIN,
			AccountNumber: rows[i].AccountNumber,
			BankName:      rows[i].BankName,
			BankCode:      rows[i].BankCode,
			AccountName:   rows[i].AccountName,
			State:         rows[i].State,
			LGA:           rows[i].LGA,
			Ward:          rows[i].Ward,
			PollingUnit:   rows[i].PollingUnit,
			SourceFile:    rows[i].SourceFile,
			CenterID:      rows[i].CenterID,
		}
		validation := service.ValidateIntakeSubmission(input)
		input = validation.Input
		notes, err := service.CleanIntakeBank(r.Context(), a.store, &input)
		if err != nil {
			problems = append(problems, "Row "+strconv.Itoa(i+1)+": "+err.Error())
			continue
		}
		input.CleaningErrors = notes
		if !validation.Valid() {
			input.CleaningErrors = append(input.CleaningErrors, validation.Errors...)
		}
		if _, err := a.store.CreateBulkIntakeSubmission(r.Context(), merchantID, input); err != nil {
			problems = append(problems, "Row "+strconv.Itoa(i+1)+": "+err.Error())
			continue
		}
		staged++
	}
	a.audit(r, "merchant.records.intake_import_staged", "bulk_intake_submission", header.Filename, map[string]any{
		"staged": staged, "file": header.Filename, "problems": len(problems),
	})
	if len(problems) > 0 {
		http.Redirect(w, r, "/merchant/records?staged="+strconv.Itoa(staged)+"&error="+url.QueryEscape(strings.Join(problems[:minInt(len(problems), 3)], "; ")), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/merchant/records?staged="+strconv.Itoa(staged), http.StatusSeeOther)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// recordLocationEnabled reports whether location assignment belongs in the
// recipient records at all. A merchant created without the location switch
// keeps no location columns on its records, so a submitted centre is ignored.
func (a *App) recordLocationEnabled(r *http.Request, merchantID uuid.UUID) bool {
	settings, err := a.store.MerchantBulkSettings(r.Context(), merchantID)
	if err != nil {
		return false
	}
	return settings.LocationRequired
}
