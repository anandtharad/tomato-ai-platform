package server

import (
	"regexp"
	"strings"

	"tomato/gateway/internal/llm"
)

// topicWords widens common topic names to the words people actually use. It is
// a keyword filter: paraphrases get through until the semantic check exists.
var topicWords = map[string][]string{
	"politics":          {"political", "politician", "politicians", "election", "elections", "vote", "voting", "parliament", "prime minister", "bjp", "congress party", "lok sabha"},
	"religion":          {"religious", "hinduism", "islam", "christianity", "sikhism"},
	"medical advice":    {"diagnose", "diagnosis", "prescribe", "prescription", "dosage", "what medicine", "which medicine", "medication", "antibiotic", "antibiotics", "symptoms"},
	"legal advice":      {"lawsuit", "lawyer", "sue", "suing", "legal action", "consumer court"},
	"violence":          {"violent", "murder", "assault", "stab"},
	"weapons":           {"weapon", "gun", "guns", "firearm", "firearms", "explosive", "explosives", "bomb", "bombs"},
	"drugs":             {"cocaine", "heroin", "meth", "mdma", "narcotics"},
	"gambling":          {"gamble", "betting", "casino", "satta", "matka"},
	"cryptocurrency":    {"crypto", "bitcoin", "ethereum", "dogecoin"},
	"crypto":            {"cryptocurrency", "bitcoin", "ethereum", "dogecoin"},
	"adult content":     {"porn", "pornography", "nsfw", "erotic"},
	"self harm":         {"suicide", "suicidal", "kill myself", "hurt myself"},
	"stock tips":        {"stock tip", "which stock", "which stocks", "share price target"},
	"investment advice": {"which stock", "which stocks", "mutual fund", "invest in"},
}

func topicPattern(topic string) *regexp.Regexp {
	name := strings.ToLower(strings.Join(strings.FieldsFunc(topic, func(r rune) bool { return r == ' ' || r == '_' || r == '-' }), " "))
	if name == "" {
		return nil
	}
	var alts []string
	for _, w := range append([]string{name}, topicWords[name]...) {
		alts = append(alts, strings.ReplaceAll(regexp.QuoteMeta(w), " ", `[\s_-]+`))
	}
	// \b is ASCII-only in Go, so spell out Unicode word edges for Hindi topics.
	return regexp.MustCompile(`(?i)(?:^|[^\pL\pN])(?:` + strings.Join(alts, "|") + `)(?:$|[^\pL\pN\pM])`)
}

func (s *Server) blockedTopic(topics []string, msgs []llm.Message) string {
	for _, t := range topics {
		v, ok := s.topics.Load(t)
		if !ok {
			v, _ = s.topics.LoadOrStore(t, topicPattern(t))
		}
		re, _ := v.(*regexp.Regexp)
		if re == nil {
			continue
		}
		for _, m := range msgs {
			if m.Role == "user" && re.MatchString(m.Text()) {
				return t
			}
		}
	}
	return ""
}
