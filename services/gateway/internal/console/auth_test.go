package console

import (
	"strings"
	"testing"
)

func TestPermissions(t *testing.T) {
	const get, post, put = "GET", "POST", "PUT"
	for _, c := range []struct {
		method, path string
		allowed      string // the roles that may
	}{
		{get, "api/overview", "admin builder viewer team"},
		{get, "api/traces/req_1", "admin builder viewer team"},
		{get, "api/teams", "admin builder viewer team"},
		{post, "api/teams", "admin"},
		{put, "api/teams/1/keys/2", "admin"},
		{get, "api/prompts", "admin builder viewer team"},
		{post, "api/prompts/x/versions", "admin builder team"},
		{post, "api/prompts/x/labels/production", "admin builder"},
		{put, "api/prompts/x/owner", "admin builder"},
		{get, "api/runs", "admin builder viewer"},
		{post, "api/runs", "admin builder"},
		{put, "api/datasets/x", "admin builder"},
		{get, "api/experiments", "admin builder viewer"},
		{post, "api/experiments/x/stop", "admin builder"},
		{get, "api/people", "admin"},
		{post, "api/people", "admin"},
		{post, "api/me/password", "admin builder viewer team"},
		{post, "mcp", "admin builder viewer"},
		{get, "api/something-new", "admin"},
	} {
		for _, role := range append([]string{""}, roles...) {
			want := role != "" && strings.Contains(" "+c.allowed+" ", " "+role+" ")
			if got := (user{Role: role}).may(c.method, "/dashboard/"+c.path); got != want {
				t.Errorf("%q %s %s: %v, want %v", role, c.method, c.path, got, want)
			}
		}
	}
}

func TestPasswordHashes(t *testing.T) {
	h := newHash("correct horse")
	if !checkHash(h, "correct horse") || checkHash(h, "Correct horse") || checkHash("", "x") || checkHash("pbkdf2$1$$", "") {
		t.Fatal("wrong answer")
	}
	if h == newHash("correct horse") || strings.Contains(h, "horse") {
		t.Fatal("hashes must be salted")
	}
}
