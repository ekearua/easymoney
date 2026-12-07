package app

import (
	"bytes"
	"net/http"
	"strings"
)

// renderAdminFragment serves only the main region for htmx navigation. The
// sidebar is deliberately left in place so its state is not rebuilt on each
// click; normal browser requests still receive the full document.
func (a *App) renderAdminFragment(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := a.templates.ExecuteTemplate(&buf, name, data); err != nil {
		a.logger.Error("render admin fragment", "template", name, "error", err)
		http.Error(w, "dashboard render failed", http.StatusInternalServerError)
		return
	}
	fragment := adminMainFragment(buf.String())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(fragment))
}

// adminMainFragment extracts the first <main> element from a server-rendered
// admin page. The element itself is returned because htmx swaps it with
// outerHTML: page-specific classes (for example admin-metrics) then follow the
// new page instead of leaking from the previous one. If a template ever lacks
// a main landmark, the full page is returned rather than an empty swap.
func adminMainFragment(page string) string {
	open := strings.Index(page, "<main")
	if open < 0 {
		return page
	}
	end := strings.LastIndex(page, "</main>")
	if end < open {
		return page
	}
	return page[open : end+len("</main>")]
}
