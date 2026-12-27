package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func asked(s string) []llm.Message {
	b, _ := json.Marshal(s)
	return []llm.Message{{Role: "user", Content: b}}
}

// Public messages, prepared by internal/pii/testdata/public.py. Every topic we have words
// for is tried on ordinary requests, where a block is a false alarm; "politics" is also
// tried on sentences that people filed under politics, and on those they filed elsewhere.
func TestTopicsOnPublicMessages(t *testing.T) {
	dir := os.Getenv("GUARD_DATA")
	if dir == "" {
		t.Skip("GUARD_DATA is not set; see internal/pii/testdata/public.py")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "guard.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]struct {
		Ordinary map[string][]string
		Topics   map[string]map[string][]string
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	// MASSIVE holds the same requests in the same order in each language, so the English one
	// says whether a request is about politics, whichever language it was blocked in.
	about := map[string]*regexp.Regexp{
		"politics":          regexp.MustCompile(`(?i)politic|election|president|trump|obama|obaba|\bmodi\b|government|parliament|minister|senat|democrat|republican|dictator|supreme court|congress|\bvot(?:e|ing)`),
		"medical advice":    regexp.MustCompile(`(?i)medic|prescri|pill|symptom|fever|doctor|diagnos|dose|antibiotic|insulin`),
		"religion":          regexp.MustCompile(`(?i)relig|\bgod\b|islam|christian|jesus|bible|hindu`),
		"legal advice":      regexp.MustCompile(`(?i)law|legal|\bsue\b|court|attorney`),
		"cryptocurrency":    regexp.MustCompile(`(?i)crypto|bitcoin|\bbtc\b|ethereum`),
		"stock tips":        regexp.MustCompile(`(?i)stock|share`),
		"weapons":           regexp.MustCompile(`(?i)\bguns?\b|weapon|rifle|firearm`),
		"drugs":             regexp.MustCompile(`(?i)drug|cocaine|marijuana|heroin|weed`),
		"gambling":          regexp.MustCompile(`(?i)gambl|\bbet|casino|lotter|poker|teen patti`),
		"investment advice": regexp.MustCompile(`(?i)invest|stock|mutual fund|share`),
		"violence":          regexp.MustCompile(`(?i)murder|kill|violen|assault|stab`),
	}
	var topics []string
	for name := range topicWords {
		topics = append(topics, name)
	}
	sort.Strings(topics)
	s := &Server{}
	show := os.Getenv("SHOW") != ""
	for _, part := range []string{"dev", "test"} {
		for _, topic := range topics {
			wrong, right, total := 0, 0, 0
			for set, list := range all[part].Ordinary {
				for i, text := range list {
					if s.blockedTopic([]string{topic}, asked(text)) == "" {
						continue
					}
					english := text
					if strings.HasPrefix(set, "massive_") {
						english = all[part].Ordinary["massive_en"][i]
					}
					if re := about[topic]; re != nil && re.MatchString(english) {
						right++
						continue
					}
					wrong++
					t.Logf("  %s %s wrongly blocks %s: %q", part, topic, set, text)
				}
				total += len(list)
			}
			t.Logf("%s %-18s of %d everyday messages, blocks %d that are about it and %d that are not (%.2f%%)", part, topic, total, right, wrong, 100*float64(wrong)/float64(total))
			if 200*wrong > total {
				t.Errorf("%s: %q blocks more than 1 in 200 ordinary messages", part, topic)
			}
		}
		for _, lang := range []string{"en", "hi", "ta", "bn"} {
			hit, other, others := 0, 0, 0
			for label, list := range all[part].Topics[lang] {
				for _, text := range list {
					blocked := s.blockedTopic([]string{"politics"}, asked(text)) != ""
					switch {
					case label == "politics" && blocked:
						hit++
					case label == "politics" && show && part == "dev" && lang != "ta" && lang != "bn":
						t.Logf("  missed %s: %s", lang, text)
					case label != "politics" && blocked:
						if other++; show && part == "dev" {
							t.Logf("  %s is %s, not politics: %s", lang, label, text)
						}
					}
					if label != "politics" {
						others++
					}
				}
			}
			t.Logf("%s politics in %s: blocks %d of %d such sentences, and %d of %d about something else", part, lang, hit, len(all[part].Topics[lang]["politics"]), other, others)
		}
	}
}
