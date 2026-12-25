package cache

import (
	"encoding/json"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// wordPiece is the BERT tokenizer: lower-cased words split into known pieces.
type wordPiece struct{ vocab map[string]int }

func readTokenizer(path string, into any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &struct {
		Model any `json:"model"`
	}{into})
}

func newWordPiece(path string) (*wordPiece, error) {
	var m struct {
		Vocab map[string]int `json:"vocab"`
	}
	err := readTokenizer(path, &m)
	return &wordPiece{m.Vocab}, err
}

// encode returns known pieces only; words with an unknown part are left out.
func (w *wordPiece) encode(s string) []int {
	var ids []int
	var word []rune
	flush := func() {
		ids = append(ids, w.pieces(word)...)
		word = word[:0]
	}
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r): // accents
		case unicode.IsSpace(r) || unicode.IsControl(r):
			flush()
		case unicode.IsPunct(r) || (r < 128 && !unicode.IsLetter(r) && !unicode.IsDigit(r)):
			flush()
			ids = append(ids, w.pieces([]rune{r})...)
		default:
			word = append(word, r)
		}
	}
	flush()
	return ids
}

func (w *wordPiece) pieces(word []rune) []int {
	if len(word) == 0 || len(word) > 100 {
		return nil
	}
	var ids []int
	for at := 0; at < len(word); {
		end, id := len(word), -1
		for ; end > at; end-- {
			p := string(word[at:end])
			if at > 0 {
				p = "##" + p
			}
			if n, ok := w.vocab[p]; ok {
				id = n
				break
			}
		}
		if id < 0 {
			return nil
		}
		ids = append(ids, id)
		at = end
	}
	return ids
}

// bytePair is the GPT-2 / RoBERTa tokenizer.
type bytePair struct {
	vocab map[string]int64
	rank  map[[2]string]int
	char  [256]string
}

func newBytePair(path string) (*bytePair, error) {
	var m struct {
		Vocab  map[string]int64  `json:"vocab"`
		Merges []json.RawMessage `json:"merges"`
	}
	if err := readTokenizer(path, &m); err != nil {
		return nil, err
	}
	t := &bytePair{vocab: m.Vocab, rank: make(map[[2]string]int, len(m.Merges))}
	for i, raw := range m.Merges { // either "a b" or ["a", "b"], by file version
		var pair [2]string
		var joined string
		if json.Unmarshal(raw, &joined) == nil {
			pair[0], pair[1], _ = strings.Cut(joined, " ")
		} else if err := json.Unmarshal(raw, &pair); err != nil {
			return nil, err
		}
		t.rank[pair] = i
	}
	// Every byte gets a printable character; the unprintable ones move past 255.
	next := rune(256)
	for b := range 256 {
		if (b >= '!' && b <= '~') || (b >= 0xA1 && b <= 0xAC) || b >= 0xAE {
			t.char[b] = string(rune(b))
		} else {
			t.char[b] = string(next)
			next++
		}
	}
	return t, nil
}

func (t *bytePair) encode(s string) []int64 {
	var ids []int64
	for _, w := range splitWords(strings.Join(strings.Fields(s), " ")) {
		parts := make([]string, len(w))
		for i := range len(w) {
			parts[i] = t.char[w[i]]
		}
		for len(parts) > 1 {
			best, at := len(t.rank), -1
			for i := range len(parts) - 1 {
				if r, ok := t.rank[[2]string{parts[i], parts[i+1]}]; ok && r < best {
					best, at = r, i
				}
			}
			if at < 0 {
				break
			}
			pair := [2]string{parts[at], parts[at+1]}
			out := parts[:0:0]
			for i := 0; i < len(parts); i++ {
				if i+1 < len(parts) && parts[i] == pair[0] && parts[i+1] == pair[1] {
					out = append(out, pair[0]+pair[1])
					i++
				} else {
					out = append(out, parts[i])
				}
			}
			parts = out
		}
		for _, p := range parts {
			ids = append(ids, t.vocab[p])
		}
	}
	return ids
}

// splitWords follows GPT-2's pattern for text whose spaces are already single:
// contractions, then runs of letters, digits or symbols, each with its space.
func splitWords(s string) []string {
	kind := func(r rune) int {
		switch {
		case unicode.IsLetter(r):
			return 1
		case unicode.IsNumber(r):
			return 2
		case r == ' ':
			return 0
		}
		return 3
	}
	var out []string
	for i := 0; i < len(s); {
		if s[i] == '\'' {
			if n := contraction(s[i:]); n > 0 {
				out, i = append(out, s[i:i+n]), i+n
				continue
			}
		}
		j := i
		if s[j] == ' ' {
			j++
		}
		first, _ := utf8.DecodeRuneInString(s[j:])
		for j < len(s) {
			r, w := utf8.DecodeRuneInString(s[j:])
			if kind(r) != kind(first) {
				break
			}
			j += w
		}
		out, i = append(out, s[i:j]), j
	}
	return out
}

func contraction(s string) int {
	for _, c := range []string{"'s", "'t", "'re", "'ve", "'m", "'ll", "'d"} {
		if strings.HasPrefix(s, c) {
			return len(c)
		}
	}
	return 0
}
