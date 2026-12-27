// mockllm impersonates every provider in the catalog, at /<provider>/v1. It
// enforces the real APIs' documented quirks, so a request the real provider
// would reject with 400 is rejected here too. Failures are injected per
// provider with POST /_mode {"provider":"openai","mode":"500"}.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	mu sync.Mutex
	// provider → ok, 429, 500, 401, hang, abort, silent_mid, bad400, overloaded (says so in
	// a stream it has begun), usage_text, usage_negative, usage_huge, usage_none
	modes = map[string]string{}
	hits  = map[string]int{}
	last  = map[string]json.RawMessage{}
)

type obj = map[string]any

func main() {
	delay, _ := strconv.Atoi(os.Getenv("TOKEN_DELAY_MS"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("POST /_mode", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Provider, Mode string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		if in.Provider == "*" {
			modes, hits = map[string]string{}, map[string]int{}
			return
		}
		modes[in.Provider] = in.Mode
	})
	mux.HandleFunc("GET /_state", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(obj{"hits": hits, "last": last})
	})
	mux.HandleFunc("POST /{provider}/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) { serve(w, r, false, delay) })
	mux.HandleFunc("POST /{provider}/v1/messages", func(w http.ResponseWriter, r *http.Request) { serve(w, r, true, delay) })
	srv := &http.Server{Addr: ":8090", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func reject(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(obj{"error": obj{"message": msg, "type": "mock_error"}})
}

// quirk returns why the real provider would answer 400, or "".
func quirk(p, model string, b obj) string {
	has := func(k string) bool { _, ok := b[k]; return ok }
	rf, _ := b["response_format"].(obj)
	schema := rf["type"] == "json_schema"
	switch p {
	case "openai":
		if has("max_tokens") {
			return "Unsupported parameter: 'max_tokens'. Use 'max_completion_tokens' instead."
		}
		if has("temperature") || has("top_p") {
			return "Unsupported parameter: sampling is not supported with this model."
		}
		if has("tools") && b["reasoning_effort"] != "none" {
			return "Function tools require reasoning_effort 'none' in Chat Completions."
		}
	case "anthropic":
		if has("temperature") || has("top_p") || has("top_k") {
			return "sampling parameters are not supported"
		}
		if !has("max_tokens") {
			return "max_tokens: Field required"
		}
		msgs, _ := b["messages"].([]any)
		prev := ""
		for i, m := range msgs {
			role, _ := m.(obj)["role"].(string)
			if role != "user" && role != "assistant" {
				return "messages: unexpected role " + role
			}
			if i == 0 && role != "user" {
				return "first message must use the user role"
			}
			prev = role
		}
		if prev != "user" {
			return "assistant message prefill is not supported"
		}
		if tc, ok := b["tool_choice"].(obj); ok && strings.Contains(model, "sonnet") && (tc["type"] == "any" || tc["type"] == "tool") {
			return `tool_choice: type "tool" and "any" are not supported for this model.`
		}
		if th, ok := b["thinking"].(obj); ok && th["type"] == "disabled" && strings.Contains(model, "sonnet") {
			return "thinking cannot be disabled for this model"
		}
	case "google":
		if b["reasoning_effort"] == "none" {
			return "reasoning cannot be turned off"
		}
		if model == "gemini-4-hydrogen" && b["reasoning_effort"] == "minimal" {
			return "thinking level minimal is not supported for this model"
		}
		if msgs, ok := b["messages"].([]any); ok {
			for _, m := range msgs {
				calls, _ := m.(obj)["tool_calls"].([]any)
				if len(calls) > 0 && calls[0].(obj)["extra_content"] == nil {
					return "Function call is missing a thought_signature"
				}
			}
		}
	case "groq":
		if schema && (b["stream"] == true || has("tools")) {
			return "response_format json_schema does not support streaming or tools"
		}
	}
	if p != "google" && strings.Contains(fmt.Sprint(b["messages"]), "extra_content") {
		return "unknown field extra_content"
	}
	return ""
}

func serve(w http.ResponseWriter, r *http.Request, anthropic bool, delay int) {
	p := r.PathValue("provider")
	var b obj
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		reject(w, 400, "bad json")
		return
	}
	raw, _ := json.Marshal(b)
	model, _ := b["model"].(string)
	mu.Lock()
	mode := modes[p]
	hits[p]++
	last[p] = raw
	mu.Unlock()
	switch mode {
	case "429", "500", "503", "401":
		n, _ := strconv.Atoi(mode)
		reject(w, n, "injected "+mode)
		return
	case "bad400":
		reject(w, 400, "injected bad request")
		return
	case "hang":
		<-r.Context().Done()
		return
	}
	if q := quirk(p, model, b); q != "" {
		reject(w, 400, q)
		return
	}
	tool := toolName(b)
	words := strings.Fields(reply(b, p, model, mode))
	limit := 0
	for _, k := range []string{"max_tokens", "max_completion_tokens"} {
		if v, ok := b[k].(float64); ok {
			limit = int(v)
		}
	}
	finish := "stop"
	if limit > 0 && len(words) > limit {
		words, finish = words[:limit], "length"
	}
	in, out := len(raw)/4, len(words)
	if tool != "" {
		words, finish, out = nil, "tool_calls", 12
	}
	if j, _ := json.Marshal(b["messages"]); strings.Contains(string(j), "Take your time") { // so that others can arrive meanwhile
		time.Sleep(400 * time.Millisecond)
	}
	if b["stream"] != true {
		_ = json.NewEncoder(w).Encode(obj{"choices": []obj{{"index": 0, "finish_reason": finish,
			"message": obj{"role": "assistant", "content": strings.Join(words, " ")}}}, "usage": usage(mode, in, out)})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if mode == "overloaded" {
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"overloaded\"}}\n\n")
		return
	}
	fl := w.(http.Flusher)
	send := func(event string, v obj) {
		if event != "" {
			v["type"] = event
			fmt.Fprintf(w, "event: %s\n", event)
		}
		j, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", j)
		fl.Flush()
	}
	// broken reports whether the stream should now misbehave.
	broken := func(i int) bool {
		if i != 3 {
			return false
		}
		switch mode {
		case "abort":
			panic(http.ErrAbortHandler)
		case "silent_mid":
			<-r.Context().Done()
			return true
		}
		return false
	}
	pause := func() { time.Sleep(time.Duration(delay) * time.Millisecond) }
	const args1, args2 = `{"order_id":`, `"OD-77341"}`

	if anthropic {
		send("message_start", obj{"message": obj{"usage": obj{"input_tokens": in, "output_tokens": 1}}})
		if tool != "" {
			send("content_block_start", obj{"index": 0, "content_block": obj{"type": "tool_use", "id": "toolu_1", "name": tool, "input": obj{}}})
			for _, a := range []string{args1, args2} {
				send("content_block_delta", obj{"index": 0, "delta": obj{"type": "input_json_delta", "partial_json": a}})
			}
		} else {
			send("content_block_start", obj{"index": 0, "content_block": obj{"type": "text", "text": ""}})
			for i, word := range words {
				if broken(i) {
					return
				}
				send("content_block_delta", obj{"index": 0, "delta": obj{"type": "text_delta", "text": pad(i, word)}})
				pause()
			}
		}
		send("content_block_stop", obj{"index": 0})
		stop := map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use"}[finish]
		send("message_delta", obj{"delta": obj{"stop_reason": stop}, "usage": obj{"output_tokens": out}})
		send("message_stop", obj{})
		return
	}
	delta := func(d obj, fin any) { send("", obj{"choices": []obj{{"index": 0, "delta": d, "finish_reason": fin}}}) }
	delta(obj{"role": "assistant", "content": ""}, nil)
	switch {
	case tool != "" && p == "google": // whole calls, no index
		delta(obj{"tool_calls": []obj{{"id": "call_g", "type": "function", "function": obj{"name": tool, "arguments": args1 + args2},
			"extra_content": obj{"google": obj{"thought_signature": "sig"}}}}}, nil)
	case tool != "":
		delta(obj{"tool_calls": []obj{{"index": 0, "id": "call_1", "type": "function", "function": obj{"name": tool, "arguments": ""}}}}, nil)
		for _, a := range []string{args1, args2} {
			delta(obj{"tool_calls": []obj{{"index": 0, "function": obj{"arguments": a}}}}, nil)
		}
	default:
		for i, word := range words {
			if broken(i) {
				return
			}
			delta(obj{"content": pad(i, word)}, nil)
			pause()
		}
	}
	delta(obj{}, finish)
	send("", obj{"choices": []obj{}, "usage": usage(mode, in, out)})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func pad(i int, s string) string {
	if i == 0 {
		return s
	}
	return " " + s
}

func usage(mode string, in, out int) obj {
	switch mode {
	case "usage_text":
		return obj{"prompt_tokens": "many", "completion_tokens": []int{1}, "total_tokens": nil}
	case "usage_negative":
		out = -1_000_000
	case "usage_huge":
		out = 2_000_000_000
	case "usage_none":
		return nil
	}
	return obj{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
}

// toolName picks the first tool unless the last turn is already a tool result.
func toolName(b obj) string {
	tools, _ := b["tools"].([]any)
	if len(tools) == 0 {
		return ""
	}
	if tc, _ := b["tool_choice"].(string); tc == "none" {
		return ""
	}
	if tc, ok := b["tool_choice"].(obj); ok && tc["type"] == "none" {
		return ""
	}
	msgs, _ := b["messages"].([]any)
	if j, _ := json.Marshal(msgs[len(msgs)-1]); strings.Contains(string(j), "tool_result") || strings.Contains(string(j), `"role":"tool"`) {
		return ""
	}
	t := tools[0].(obj)
	if f, ok := t["function"].(obj); ok {
		t = f
	}
	name, _ := t["name"].(string)
	return name
}

func reply(b obj, p, model, mode string) string {
	if j, _ := json.Marshal(b); strings.Contains(string(j), "json_schema") {
		repairing := strings.Contains(string(j), "did not satisfy")
		switch {
		case mode == "fenced":
			return "Sure! ```json\n{\"decision\":\"refund\"}\n```"
		case mode == "badjson_always", mode == "badjson" && !repairing:
			return `{"decision":5}`
		}
		if mode == "badjson_pii" && !repairing {
			return `{"decision":5,"phone":"9876543210"}`
		}
		return `{"decision":"refund"}`
	}
	if mode == "names" { // a model can bring up a person nobody mentioned
		return "Please ask for Rahul Verma, Flat 402, Sai Krupa Apartments, Andheri East."
	}
	// "echo" repeats the user's last message, to show what the provider saw.
	if j, _ := json.Marshal(b["messages"]); strings.Contains(string(j), "ECHO ") {
		s := string(j)
		s = s[strings.LastIndex(s, "ECHO ")+5:]
		return s[:strings.IndexAny(s, "\"\\")]
	}
	return fmt.Sprintf("Mock reply from %s model %s: your order is on the way.", p, model)
}
