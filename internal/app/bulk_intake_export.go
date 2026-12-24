package app

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/xuri/excelize/v2"
)

// merchantIntakeSubmissionsExport downloads the filtered staging queue as an
// Excel workbook with the identity fields decrypted for the records role.
func (a *App) merchantIntakeSubmissionsExport(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	linkID := uuid.Nil
	if raw := strings.TrimSpace(r.URL.Query().Get("link")); raw != "" {
		if parsed, err := uuid.Parse(raw); err == nil {
			linkID = parsed
		}
	}
	subs, err := a.store.BulkIntakeSubmissionsForExport(r.Context(), merchantID, status, linkID, 50000)
	if err != nil {
		http.Error(w, "intake submissions unavailable", http.StatusInternalServerError)
		return
	}
	links, _ := a.store.ListBulkIntakeLinks(r.Context(), merchantID, 500)
	linkLabels := map[uuid.UUID]string{}
	for _, l := range links {
		label := strings.TrimSpace(l.Label)
		if label == "" {
			label = l.TokenPrefix
		}
		linkLabels[l.ID] = label
	}

	header := []string{
		"Submission ID", "Created", "Phone", "Name", "BVN", "NIN", "VIN",
		"Account number", "Bank", "Bank code", "Account name", "Association/Cooperative/Group",
		"Reported Association/Cooperative/Group", "State", "LGA",
		"Ward", "Polling unit", "Link", "Status", "Duplicate of",
		"Promoted recipient", "Review note", "Notes",
	}
	rows := make([][]any, 0, len(subs))
	for _, sub := range subs {
		linkLabel := ""
		if sub.LinkID != nil {
			linkLabel = linkLabels[*sub.LinkID]
		}
		duplicateOf := ""
		if sub.DuplicateOf != nil {
			duplicateOf = sub.DuplicateOf.String()
		}
		promoted := ""
		if sub.PromotedRecipient != nil {
			promoted = sub.PromotedRecipient.String()
		}
		rows = append(rows, []any{
			sub.ID.String(),
			sub.CreatedAt.UTC().Format("2006-01-02 15:04:05"),
			sub.PhoneE164,
			sub.DisplayName,
			sub.BVN,
			sub.NIN,
			sub.VIN,
			sub.AccountNumber,
			sub.BankName,
			sub.BankCode,
			sub.AccountName,
			sub.GroupTitle,
			sub.ReportedGroupName,
			sub.State,
			sub.LGA,
			sub.Ward,
			sub.PollingUnit,
			linkLabel,
			sub.CleaningStatus,
			duplicateOf,
			promoted,
			sub.ReviewNote,
			strings.Join(sub.CleaningErrors, ", "),
		})
	}

	filename := fmt.Sprintf("intake-submissions-%s.xlsx", time.Now().UTC().Format("20060102-150405"))
	if err := writeIntakeXLSX(w, filename, "Submissions", header, rows); err != nil {
		a.logger.ErrorContext(r.Context(), "export intake submissions failed", "error", err)
		return
	}
	a.audit(r, "merchant.records.intake_submissions_exported", "bulk_intake_submission", "", map[string]any{
		"status": status,
		"link":   uuidFilterString(linkID),
		"rows":   len(rows),
	})
}

// merchantIntakeLinksExport downloads the merchant's intake links as an Excel
// workbook. Raw link URLs are not stored and therefore cannot be included.
func (a *App) merchantIntakeLinksExport(w http.ResponseWriter, r *http.Request) {
	merchantID := merchantIDFromContext(r.Context())
	links, err := a.store.ListBulkIntakeLinks(r.Context(), merchantID, 500)
	if err != nil {
		http.Error(w, "intake links unavailable", http.StatusInternalServerError)
		return
	}
	header := []string{
		"Label", "Prefix", "Status", "Submissions", "Max submissions",
		"Unlimited", "Expires", "Created",
	}
	rows := make([][]any, 0, len(links))
	for _, l := range links {
		unlimited := ""
		if l.MaxSubmissions == 0 {
			unlimited = "yes"
		}
		rows = append(rows, []any{
			l.Label,
			l.TokenPrefix,
			l.Status,
			l.SubmissionCount,
			l.MaxSubmissions,
			unlimited,
			l.ExpiresAt.UTC().Format("2006-01-02 15:04:05"),
			l.CreatedAt.UTC().Format("2006-01-02 15:04:05"),
		})
	}
	filename := fmt.Sprintf("intake-links-%s.xlsx", time.Now().UTC().Format("20060102-150405"))
	if err := writeIntakeXLSX(w, filename, "Links", header, rows); err != nil {
		a.logger.ErrorContext(r.Context(), "export intake links failed", "error", err)
		return
	}
	a.audit(r, "merchant.records.intake_links_exported", "bulk_intake_link", "", map[string]any{
		"rows": len(rows),
	})
}

func uuidFilterString(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func intakeSubmissionsExportURL(status string, linkID uuid.UUID) string {
	values := url.Values{}
	if s := strings.TrimSpace(status); s != "" {
		values.Set("status", s)
	}
	if linkID != uuid.Nil {
		values.Set("link", linkID.String())
	}
	if encoded := values.Encode(); encoded != "" {
		return "/merchant/records/intake-submissions/export?" + encoded
	}
	return "/merchant/records/intake-submissions/export"
}

func writeIntakeXLSX(w http.ResponseWriter, filename, sheetName string, header []string, rows [][]any) error {
	book := excelize.NewFile()
	defer func() { _ = book.Close() }()
	if _, err := book.NewSheet(sheetName); err != nil {
		return err
	}
	_ = book.DeleteSheet("Sheet1")
	index, err := book.GetSheetIndex(sheetName)
	if err != nil {
		return err
	}
	book.SetActiveSheet(index)
	headerStyle, err := book.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return err
	}
	for col, title := range header {
		cell, err := excelize.CoordinatesToCellName(col+1, 1)
		if err != nil {
			return err
		}
		if err := book.SetCellValue(sheetName, cell, title); err != nil {
			return err
		}
		if err := book.SetCellStyle(sheetName, cell, cell, headerStyle); err != nil {
			return err
		}
		column, err := excelize.ColumnNumberToName(col + 1)
		if err != nil {
			return err
		}
		if err := book.SetColWidth(sheetName, column, column, 22); err != nil {
			return err
		}
	}
	for rowIndex, row := range rows {
		for colIndex, value := range row {
			cell, err := excelize.CoordinatesToCellName(colIndex+1, rowIndex+2)
			if err != nil {
				return err
			}
			if err := book.SetCellValue(sheetName, cell, value); err != nil {
				return err
			}
		}
	}
	buf, err := book.WriteToBuffer()
	if err != nil {
		return err
	}
	return writeIntakeXLSXBytes(w, filename, buf.Bytes())
}

func writeIntakeXLSXBytes(w http.ResponseWriter, filename string, data []byte) error {
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, err := w.Write(data)
	return err
}
