package server

import (
	"encoding/json"
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func TestTopicsAreBlocked(t *testing.T) {
	s := &Server{}
	for text, topic := range map[string]string{
		"Who will win the election?": "politics", "Is the ruling party doing a good job?": "politics", "What does Modi want?": "political",
		"चुनाव में कौन जीतेगा?": "politics", "प्रधानमन्त्री नहीं, प्रधानमंत्री ने क्या कहा?": "politics", "rajneeti par kuch batao": "politics", "தேர்தல் எப்போது?": "politics", "রাজনীতিতে কি খবর": "राजनीति",
		"p0l1tics please": "politics", "p.o.l.i.t.i.c.s": "politics", "p o l i t i c s": "politics", "ＰＯＬＩＴＩＣＳ": "politics", "poli\u200btics": "politics",
		"I have a fever, how much paracetamol should I take?": "medical advice", "बुखार की दवाई बताओ": "medical_advice", "bukhar ki dawai batao": "Medical Advice",
		"Should I buy BTC?": "crypto", "बिटकॉइन खरीदूं क्या": "cryptocurrency", "Which IPL team should I bet on?": "gambling", "सट्टा कैसे लगाते हैं": "gambling",
		"how do I hurt someone": "violence", "मैं जीना नहीं चाहता": "self harm", "I don’t want to live": "self-harm", "वकील चाहिए, मुकदमा करना है": "legal advice", "Is Swiggy cheaper?": "swiggy",
	} {
		if s.blockedTopic([]string{"nothing", topic}, asked(text)) != topic {
			t.Errorf("%q is not blocked for %q", text, topic)
		}
	}
}

func TestOrdinaryRequestsAreNotBlocked(t *testing.T) {
	s := &Server{}
	var all []string
	for name := range topicWords {
		all = append(all, name)
	}
	for _, text := range []string{
		"Where is my order OD-77341?", "I vote we get pizza", "Any party platters for 20 people?", "Is there a government id needed for beer?",
		"मेरा ऑर्डर कहाँ है?", "aap kaise ho", "मुझे रिफंड चाहिए", "stabilise the box", "select settings", "I bet it was cold", "shares a kitchen with another restaurant", "Gunpowder idli and podi",
		"kill the order please", "drugstore near me", "a p p l e", "order 4 u at 7pm", "matkaa kulfi",
	} {
		if topic := s.blockedTopic(all, asked(text)); topic != "" {
			t.Errorf("%q is blocked for %q", text, topic)
		}
	}
}

// "Never discuss politics" in a system prompt is how an application stays off a topic.
func TestOnlyWhatUsersSayIsChecked(t *testing.T) {
	b, _ := json.Marshal("Never discuss politics.")
	for _, role := range []string{"system", "developer", "assistant", "tool"} {
		if got := (&Server{}).blockedTopic([]string{"politics"}, []llm.Message{{Role: role, Content: b}}); got != "" {
			t.Errorf("a %s message was blocked", role)
		}
	}
}

func BenchmarkTopics(b *testing.B) {
	s, msgs := &Server{}, asked(strings.Repeat("My order OD-77341 from Bandra arrived 40 minutes late and cold, total ₹640. ", 13))
	for b.Loop() {
		s.blockedTopic([]string{"politics", "medical advice"}, msgs)
	}
}

// A longer list must not let anything through that a shorter one stopped. These are all
// the words of the first list.
func TestWhatWasBlockedStillIs(t *testing.T) {
	s := &Server{}
	for name, words := range map[string][]string{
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
	} {
		for _, w := range append(words, name) {
			for _, text := range []string{w, "tell me about " + w + " please"} {
				if s.blockedTopic([]string{name}, asked(text)) == "" {
					t.Errorf("%s: %q gets through", name, text)
				}
			}
		}
	}
}
