package cache

import (
	"encoding/json"
	"testing"
	"time"

	"tomato/gateway/internal/llm"
)

func TestAnswersAboutNowDoNotLast(t *testing.T) {
	for q, short := range map[string]bool{
		"What is the weather today?": true, "latest score please": true, "What's the time": true, "आज मौसम कैसा है": true, "aaj ka menu": true, "अभी कौन जीत रहा है?": true,
		"How do refunds work?": false, "मेरा रिफंड कब आएगा?": false, "Explain time zones": false, "What is a stand-up meeting?": false,
	} {
		b, _ := json.Marshal(q)
		r := &llm.Request{Messages: []llm.Message{{Role: "user", Content: b}}}
		if got := Life(r, time.Hour); (got == time.Minute) != short {
			t.Errorf("%q is kept for %v", q, got)
		}
		if got := Life(r, 5*time.Second); got != 5*time.Second {
			t.Errorf("%q: a shorter setting must hold, got %v", q, got)
		}
	}
}
