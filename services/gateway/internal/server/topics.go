package server

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"tomato/gateway/internal/llm"
)

// A topic is blocked by its words, not its meaning, so a paraphrase that uses none of
// them gets through. In exchange it costs microseconds and can say which word it was.

// topic is what to look for: single words, beginnings of words, and phrases by their
// first word. Looking up each word of a message costs the same however long the lists are.
type topic struct {
	words, stems map[string]bool
	phrases      map[string][]phrase
}

type phrase struct {
	rest []string
	stem bool // the last word may go on
}

const longestEnding = 8 // letters that may follow a "*"

func newTopic(name string) *topic {
	name = strings.Join(tokens(plain(name)), " ")
	if name == "" {
		return nil
	}
	known := name
	if other, ok := sameTopic[name]; ok {
		known = other
	}
	t := &topic{map[string]bool{}, map[string]bool{}, map[string][]phrase{}}
	for _, w := range append([]string{name}, topicWords[known]...) {
		w, stem := strings.CutSuffix(plain(w), "*")
		switch parts := tokens(w); {
		case len(parts) > 1:
			t.phrases[parts[0]] = append(t.phrases[parts[0]], phrase{parts[1:], stem})
		case stem:
			t.stems[parts[0]] = true
		default:
			t.words[parts[0]] = true
		}
	}
	return t
}

func (t *topic) in(text []string) bool {
	for i, w := range text {
		if t.words[w] {
			return true
		}
		for at := range w {
			if at > 0 && t.stems[w[:at]] && utf8.RuneCountInString(w[at:]) <= longestEnding {
				return true
			}
		}
		if t.stems[w] {
			return true
		}
		for _, p := range t.phrases[w] {
			if n := len(p.rest); i+n < len(text) && slices.Equal(p.rest[:n-1], text[i+1:i+n]) {
				last, want := text[i+n], p.rest[n-1]
				if last == want || p.stem && strings.HasPrefix(last, want) && utf8.RuneCountInString(last[len(want):]) <= longestEnding {
					return true
				}
			}
		}
	}
	return false
}

func tokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) })
}

// plain is a text in small letters, without the dots Hindi writers leave out and the
// characters nobody sees.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == 0x093C || r == 0x09BC || r >= 0x200B && r <= 0x200D || r == 0x2060 || r == 0xFEFF:
			return -1
		case r == 0x0901:
			return 0x0902
		case r >= 0x0958 && r <= 0x095F:
			return []rune("कखगजडढफय")[r-0x0958]
		case r >= 0xFF21 && r <= 0xFF5A: // fullwidth letters
			r -= 0xFEE0
		case r == '’':
			r = '\''
		}
		return unicode.ToLower(r)
	}, s)
}

var (
	lookalike = strings.NewReplacer("0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "7", "t", "@", "a", "$", "s", "!", "i")
	disguised = regexp.MustCompile(`[a-z][0134579@$!]+[a-z]|\b[a-z](?:[ .*_\-][a-z]){4,}\b`)
	spelled   = regexp.MustCompile(`\b[a-z](?:[ .*_\-][a-z]){4,}\b`)
	between   = regexp.MustCompile(`[ .*_\-]`)
	casual    = regexp.MustCompile(`\b(?:i|we) vote (?:we|that we|to)\b`) // "I vote we get pizza"
)

// undisguise reads "p0l1tics" and "p.o.l.i.t.i.c.s" as people do. It returns "" when
// there is nothing of the sort.
func undisguise(s string) string {
	if !disguised.MatchString(s) {
		return ""
	}
	s = spelled.ReplaceAllStringFunc(s, func(w string) string { return between.ReplaceAllString(w, "") })
	return lookalike.Replace(s)
}

// blockedTopic names the first of the team's topics that a user message is about. What
// the application itself says is not checked: "never discuss politics" is an instruction.
func (s *Server) blockedTopic(topics []string, msgs []llm.Message) string {
	if len(topics) == 0 {
		return ""
	}
	var texts [][]string
	for _, m := range msgs {
		if m.Role == "user" {
			text := casual.ReplaceAllString(plain(m.Text()), "")
			texts = append(texts, tokens(text))
			if other := undisguise(text); other != "" {
				texts = append(texts, tokens(other))
			}
		}
	}
	for _, name := range topics {
		v, ok := s.topics.Load(name)
		if !ok {
			v, _ = s.topics.LoadOrStore(name, newTopic(name))
		}
		if t, _ := v.(*topic); t != nil && slices.ContainsFunc(texts, t.in) {
			return name
		}
	}
	return ""
}
