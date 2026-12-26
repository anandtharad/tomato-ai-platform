// Package pii finds personal data in text and swaps it for placeholders such as
// [PHONE_1] before anything leaves the gateway or is recorded.
package pii

import (
	"bytes"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type Span struct {
	Kind       string
	Start, End int // byte offsets in the original text
}

// zeros are the digit-zero code points of scripts used in India, plus fullwidth.
var zeros = []rune{0x0966, 0x09E6, 0x0A66, 0x0AE6, 0x0B66, 0x0BE6, 0x0C66, 0x0CE6, 0x0D66, 0x0660, 0x06F0, 0xFF10}

// normalise maps digits of any script, odd spaces and dashes to ASCII and drops
// zero-width characters, so "९८७६५…" and "98765\u200b43210" look like phone
// numbers. pos[i] is the original offset of byte i.
func normalise(s string) ([]byte, []int) {
	b := make([]byte, 0, len(s))
	pos := make([]int, 0, len(s)+1)
	for i, r := range s {
		switch {
		case r < utf8.RuneSelf:
		case r == 0x200B || r == 0x200C || r == 0x200D || r == 0x2060 || r == 0xFEFF:
			continue
		case r == 0x00A0 || (r >= 0x2000 && r <= 0x200A) || r == 0x202F || r == 0x3000:
			r = ' '
		case r >= 0x2010 && r <= 0x2015 || r == 0x2212:
			r = '-'
		case r == 0xFF20:
			r = '@'
		case r == 0xFF0B:
			r = '+'
		default:
			for _, z := range zeros {
				if r >= z && r <= z+9 {
					r = '0' + r - z
					break
				}
			}
		}
		n := len(b)
		b = utf8.AppendRune(b, r)
		for ; n < len(b); n++ {
			pos = append(pos, i)
		}
	}
	return b, append(pos, len(s))
}

type rule struct {
	kind string
	re   *regexp.Regexp
	ok   func(text []byte, start, end int) bool
	part bool // hide only the first group; the rest is context
}

var (
	// An id right after one of these words is a reference, not a person.
	reference = regexp.MustCompile(`(?i)\b(?:order|booking|txn|transaction|invoice|tracking|awb|utr|ticket|ref|reference)\s*(?:id|no|num|number)?\s*(?:is|[.:#=-])*\s*$`)
	aadhaar   = regexp.MustCompile(`(?i)(?:aadh?aa?r|uidai|आधार)[^\d]{0,30}$`)
	uuidHead  = regexp.MustCompile(`(?i)[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}$`)
	grouped   = regexp.MustCompile(`^\d{4}[ \-]\d{4}[ \-]\d{4}[ \-]\d{4}$`)
	cardWord  = regexp.MustCompile(`(?i)\b(?:credit|debit|card|visa|mastercard|rupay|amex)\b[^\d]{0,24}$`)
	phoneWord = regexp.MustCompile(`(?i)(?:mob|mobile|ph|phone|tel|call|contact|whatsapp|no|num|number)$`)
)

// before returns up to n bytes of text ahead of i.
func before(t []byte, i, n int) []byte { return t[max(0, i-n):i] }

func digit(t []byte, i int) bool { return i >= 0 && i < len(t) && t[i] >= '0' && t[i] <= '9' }
func letter(t []byte, i int) bool {
	return i >= 0 && i < len(t) && (t[i]|0x20 >= 'a' && t[i]|0x20 <= 'z')
}

// alone rejects matches inside a longer number, a decimal, or a word.
func alone(t []byte, s, e int) bool {
	if digit(t, s-1) || digit(t, e) || letter(t, e) || (letter(t, s-1) && !phoneWord.Match(before(t, s, 12))) {
		return false
	}
	if s > 0 && t[s-1] == '-' && uuidHead.Match(before(t, s, 24)) {
		return false
	}
	return !(s > 1 && t[s-1] == '.' && digit(t, s-2)) && !(e < len(t) && t[e] == '.' && digit(t, e+1))
}

func word(t []byte, s, e int) bool {
	return !digit(t, s-1) && !letter(t, s-1) && !digit(t, e) && !letter(t, e)
}

func onlyDigits(s []byte) string {
	b := make([]byte, 0, len(s))
	for i := range len(s) {
		if digit(s, i) {
			b = append(b, s[i])
		}
	}
	return string(b)
}

func luhn(d string) bool {
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

func bareNumber(t []byte, s, e int) bool {
	return alone(t, s, e) && !reference.Match(before(t, s, 48)) && !bytes.HasSuffix(bytes.TrimRight(before(t, s, 6), " "), []byte("₹"))
}

// rules run in order; text claimed by one is hidden from the rest. Aadhaar and
// PAN deliberately have no checksum test: a mistyped number is still private,
// and a false alarm costs less than a leak.
var rules = []rule{
	{kind: "SECRET", re: regexp.MustCompile(`(?i)(?:otp|cvv2?|mpin|one[ \-]?time (?:password|code)|(?:upi|atm|card) pin|ओटीपी)(?:[^\d\n]{0,20}\D)?(\d{3,8})`), part: true, ok: func(t []byte, s, e int) bool {
		return !digit(t, s-1) && !digit(t, e) && !letter(t, e)
	}},
	{kind: "EMAIL", re: regexp.MustCompile(`[A-Za-z0-9._%+\-]+@(?:[A-Za-z0-9\-]+\.)+[A-Za-z]{2,}`), ok: func([]byte, int, int) bool { return true }},
	{kind: "UPI", re: regexp.MustCompile(`(?i)[a-z0-9._\-]{2,}@(?:ok(?:axis|sbi|hdfcbank|icici)|ybl|ibl|axl|paytm|pt(?:yes|axis|hdfc|sbi)|upi|apl|yapl|fbl|sbi|hdfcbank|icici|axisbank|kotak|barodampay|jupiteraxis|freecharge|airtel|postbank)\b`), ok: func([]byte, int, int) bool { return true }},
	{kind: "GSTIN", re: regexp.MustCompile(`(?i)\d{2}[a-z]{5}\d{4}[a-z][a-z\d]z[a-z\d]`), ok: word},
	{kind: "PAN", re: regexp.MustCompile(`(?i)[a-z]{5}[ \-]?\d{4}[ \-]?[a-z]`), ok: word},
	{kind: "CARD", re: regexp.MustCompile(`\d{4}[ \-]?\d{4}[ \-]?\d{4}[ \-]?\d{4}|3[47]\d{2}[ \-]?\d{6}[ \-]?\d{5}|[3-6]\d{12,18}`), ok: func(t []byte, s, e int) bool {
		// A mistyped card is still private. The check digit only settles cases that
		// neither the usual grouping nor a word nearby makes clear.
		return alone(t, s, e) && (luhn(onlyDigits(t[s:e])) || grouped.Match(t[s:e]) || cardWord.Match(before(t, s, 40)))
	}},
	{kind: "PHONE", re: regexp.MustCompile(`\+\d{1,3}(?:[ .\-]?\(?\d{2,5}\)?){2,5}`), ok: func(t []byte, s, e int) bool {
		n := len(onlyDigits(t[s:e]))
		return n >= 8 && n <= 15 && !digit(t, e)
	}},
	{kind: "AADHAAR", re: regexp.MustCompile(`\d{4}([ \-.])\d{4}[ \-.]\d{4}`), ok: func(t []byte, s, e int) bool {
		sixteen := e+5 <= len(t) && (t[e] == ' ' || t[e] == '-') && len(onlyDigits(t[e+1:e+5])) == 4 && !digit(t, e+5)
		return alone(t, s, e) && !sixteen
	}},
	{kind: "PHONE", re: regexp.MustCompile(`(?:91[ .\-]*|0)?(?:\(?[6-9]\d{4}\)?[ .\-]?\d{5}|[6-9]\d{2}[ .\-]\d{3}[ .\-]\d{4}|[6-9]\d{3}[ .\-]\d{3}[ .\-]\d{3}|[6-9]\d{3}[ .\-]\d{6}|[6-9]\d(?:[ .\-]\d{2}){4})`), ok: bareNumber},
	{kind: "PHONE", re: regexp.MustCompile(`0\d{2,4}[ \-]\d{6,8}`), ok: bareNumber},
	{kind: "AADHAAR", re: regexp.MustCompile(`\d{12}`), ok: func(t []byte, s, e int) bool {
		return alone(t, s, e) && (aadhaar.Match(before(t, s, 80)) || bareNumber(t, s, e))
	}},
}

// Find returns the personal data in s, in order and without overlaps.
func Find(s string) []Span {
	if !strings.ContainsAny(s, "@＠") && !enoughDigits(s) {
		return nil
	}
	t, pos := normalise(s)
	var out []Span
	hasAt := bytes.IndexByte(t, '@') >= 0
	for _, r := range rules {
		if !hasAt && (r.kind == "EMAIL" || r.kind == "UPI") {
			continue
		}
		for from := 0; from < len(t); {
			loc := r.re.FindSubmatchIndex(t[from:])
			if loc == nil {
				break
			}
			a, b := from+loc[0], from+loc[1]
			if r.part {
				a, b = from+loc[2], from+loc[3]
			}
			if !r.ok(t, a, b) {
				_, w := utf8.DecodeRune(t[a:])
				from = a + w
				continue
			}
			out = append(out, Span{r.kind, pos[a], pos[b]})
			clear(t[a:b])
			from = b
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// enoughDigits: the shortest digit pattern, a PAN, has four.
func enoughDigits(s string) bool {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' || r >= 0x0660 && r <= 0x0D6F || r >= 0xFF10 && r <= 0xFF19 {
			if n++; n >= 4 {
				return true
			}
		}
	}
	return false
}
