package console

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func startOf(c *Console) string {
	w := httptest.NewRecorder()
	c.start(w, httptest.NewRequest("GET", "https://gw.example.com/", nil))
	return w.Body.String()
}

func TestStartPage(t *testing.T) {
	page := startOf(&Console{Password: "the-platform-password", Demo: "published-on-purpose", Agent: "https://agent.example.com"})
	for _, want := range []string{"published-on-purpose", `href="https://agent.example.com"`, "https://gw.example.com/api/eval/team"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(page, "the-platform-password") {
		t.Error("the platform password is on a public page")
	}
	page = startOf(&Console{Password: "the-platform-password"}) // nothing meant for the public, and no agent
	if strings.Contains(page, "judge") || strings.Contains(page, "agent") || !strings.Contains(page, `href="/dashboard/"`) {
		t.Error("a private platform should only offer its sign-in")
	}
}

func TestAppAddress(t *testing.T) {
	for in, want := range map[string]string{"": "", " agent.up.railway.app ": "https://agent.up.railway.app", "/agent/": "/agent/", "http://localhost:1": "http://localhost:1", "https://a.b": "https://a.b"} {
		if got := appAddress(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
