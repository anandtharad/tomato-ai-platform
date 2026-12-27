package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tomato/gateway/internal/llm"
)

// Error is a classified upstream failure.
type Error struct {
	Outcome    string // short label for traces, e.g. http_429, timeout
	Status     int    // upstream HTTP status, 0 if none
	Message    string
	RetryAfter time.Duration
	// Unhealthy failures count against the circuit breaker.
	Unhealthy bool
	// Transient failures are worth another try on the same model.
	Transient bool
	// Refused calls cannot be on anybody's bill: they never reached the provider, or it
	// said no before doing any work. Every other failure may be on it. A 500 is not a
	// refusal: the provider broke, and nobody knows how far it had got.
	Refused bool
}

func (e *Error) Error() string { return e.Outcome + ": " + e.Message }

func netError(err error) *Error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return &Error{Outcome: "timeout", Message: "provider timed out", Unhealthy: true, Transient: true}
	}
	var op *net.OpError
	never := errors.As(err, &op) && op.Op == "dial"
	return &Error{Outcome: "network", Message: "connection to provider failed", Unhealthy: true, Transient: true, Refused: never}
}

func statusError(status int, body []byte, h http.Header) *Error {
	e := &Error{Outcome: "http_" + strconv.Itoa(status), Status: status, Message: errorMessage(body)}
	if s, err := strconv.ParseFloat(h.Get("Retry-After"), 64); err == nil && s > 0 && s < 3600 {
		e.RetryAfter = time.Duration(s * float64(time.Second))
	}
	e.Refused = status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != 499
	switch {
	case ownBadJSON(body): // it wrote an answer, and then found it wrong
		return badJSON(e.Message)
	case status == 429 || status == 408 || status >= 500:
		e.Unhealthy, e.Transient = true, true
	case status == 401 || status == 402 || status == 403 || status == 404:
		// Our key, our quota or our catalog is wrong: an operator problem.
		e.Unhealthy = true
	}
	return e
}

// Groq checks JSON itself, and calls it a bad request when its own model gets it wrong.
// The request was fine: the same model may manage at the next try, and another one now.
func ownBadJSON(body []byte) bool {
	return bytes.Contains(body, []byte("json_validate_failed")) || bytes.Contains(body, []byte("failed_generation"))
}

func badJSON(msg string) *Error {
	return &Error{Outcome: "bad_json", Status: http.StatusBadGateway, Message: msg, Transient: true}
}

func errorMessage(body []byte) string {
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' { // Gemini wraps errors in an array
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) == nil && len(arr) > 0 {
			body = arr[0]
		}
	}
	var v struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &v) == nil && len(v.Error) > 0 {
		var o struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(v.Error, &o) == nil && o.Message != "" {
			return clip(o.Message)
		}
		var s string
		if json.Unmarshal(v.Error, &s) == nil && s != "" {
			return clip(s)
		}
	}
	return "provider returned an error"
}

func clip(s string) string {
	if r := []rune(s); len(r) > 400 {
		return string(r[:400]) + "…"
	}
	return s
}

// streamError classifies an error event delivered inside a 200 stream.
func streamError(raw []byte) *Error {
	low := strings.ToLower(string(raw))
	e := &Error{Outcome: "stream_error", Status: 502, Message: errorMessage(raw), Unhealthy: true, Transient: true}
	switch {
	case ownBadJSON(raw):
		return badJSON(e.Message)
	case strings.Contains(low, "rate_limit"):
		e.Outcome, e.Status = "http_429", 429
	case strings.Contains(low, "overloaded"):
		e.Outcome, e.Status = "http_529", 529
	}
	return e
}

type Client struct{ HTTP *http.Client }

func NewClient() *Client {
	return &Client{HTTP: &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   3 * time.Second,
		MaxIdleConns:          4000,
		MaxIdleConnsPerHost:   2000, // matters only for providers without HTTP/2
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
		ExpectContinueTimeout: time.Second,
	}}}
}

// Open starts a request. It always streams upstream, even for non-streaming
// callers, so a hung provider is noticed at first token. Cancel ctx to abort.
func (c *Client) Open(ctx context.Context, m *Model, r *llm.Request) (llm.Stream, error) {
	path, body, stream := "/chat/completions", map[string]any(nil), true
	if m.Provider.Protocol == "anthropic" {
		b, err := anthropicBody(m, r)
		if err != nil {
			return nil, &Error{Outcome: "bad_request", Status: 400, Message: err.Error(), Refused: true}
		}
		path, body = "/messages", b
	} else {
		stream = !(m.Provider.SchemaNoStream && r.ResponseFormat != nil && r.ResponseFormat.Type == "json_schema")
		body = openAIBody(m, r, stream)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{Outcome: "bad_request", Status: 400, Message: "request could not be encoded", Refused: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Provider.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if m.Provider.Protocol == "anthropic" {
		req.Header.Set("x-api-key", m.Provider.key)
		req.Header.Set("anthropic-version", "2026-10-21")
	} else {
		req.Header.Set("Authorization", "Bearer "+m.Provider.key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, netError(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, statusError(resp.StatusCode, b, resp.Header)
	}
	if m.Provider.Protocol == "anthropic" {
		return &anthropicStream{body: resp.Body, sse: llm.NewSSE(resp.Body), toolIndex: map[int]int{}}, nil
	}
	if !stream {
		defer resp.Body.Close()
		return readWhole(resp.Body)
	}
	return &openAIStream{body: resp.Body, sse: llm.NewSSE(resp.Body), fixer: newToolFixer()}, nil
}
