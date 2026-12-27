package console

import (
	_ "embed"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
)

//go:embed start.html
var startHTML string

var startPage = template.Must(template.New("start").Parse(startHTML))

// start is the page at the bare address, for somebody who was given only that. It says what
// there is, and how to sign in where a password was made to be published.
func (c *Console) start(w http.ResponseWriter, r *http.Request) {
	base := "http://" + r.Host
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		base = "https://" + r.Host
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := startPage.Execute(w, map[string]string{"Agent": c.Agent, "Judge": judge.Email, "Password": c.Demo, "Base": base}); err != nil {
		slog.Warn("start page", "err", err)
	}
}

// appAddress reads AGENT_URL, which people paste with or without https://.
func appAddress(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		return s
	}
	return "https://" + s
}
