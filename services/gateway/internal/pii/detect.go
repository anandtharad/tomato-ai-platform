// Package pii finds personal data in text and swaps it for placeholders such as
// [PHONE_1] before anything leaves the gateway or is recorded.
package pii

import (
	"bytes"
	"regexp"
	"slices"
	"sort"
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
	money     = regexp.MustCompile(`(?i)(?:₹|\brs\.?|\binr|\brupees|\bbudget|\bsalary|\bprice|\bcost|\bbetween|\bfrom|\brange)[^\d\n]{0,12}$`)
	panWord   = regexp.MustCompile(`(?i)(?:\bpan\b|पैन)[^\d]{0,24}$`)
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

func capitals(s []byte) bool {
	for _, c := range s {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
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

// gap is what people put between the groups of a number.
const gap = `(?: ?[.\-/] ?| {1,3})`

// amounts are two round numbers, or two with money mentioned: "65000 - 75000".
func amounts(t []byte, s, e int) bool {
	a, b := t[s:min(s+5, e)], t[max(s, e-5):e]
	return e-s > 10 && (bytes.HasSuffix(a, []byte("00")) && bytes.HasSuffix(b, []byte("00")) || money.Match(before(t, s, 24)))
}

// years are what three groups of four digits may also be: "2023 2024 2025".
func years(d string) bool {
	for i := 0; i+4 <= len(d); i += 4 {
		if d[i:i+2] != "19" && d[i:i+2] != "20" {
			return false
		}
	}
	return true
}

// rules run in order; text claimed by one is hidden from the rest. Aadhaar and
// PAN deliberately have no checksum test: a mistyped number is still private,
// and a false alarm costs less than a leak.
var rules = []rule{
	{kind: "SECRET", re: regexp.MustCompile(`(?i)(?:otp|cvv2?|mpin|one[ \-]?time (?:password|code)|(?:upi|atm|card) pin|ओटीपी)(?:[^\d\n]{0,20}\D)?(\d{3,8})`), part: true, ok: func(t []byte, s, e int) bool {
		return !digit(t, s-1) && !digit(t, e) && !letter(t, e)
	}},
	{kind: "EMAIL", re: regexp.MustCompile(`[\p{L}\p{M}\p{N}._%+\-]+@(?:[\p{L}\p{M}\p{N}\-]+\.)+[\p{L}\p{M}]{2,}`), ok: func([]byte, int, int) bool { return true }},
	{kind: "UPI", re: regexp.MustCompile(`(?i)[a-z0-9._\-]{2,}@(?:[a-z]*(?:axis|axisb|icici|hdfc|hdfcbank|sbi|bank)|ybl|ibl|axl|paytm|yes[a-z]+|upi|apl|yapl|rapl|fbl|kotak|barodampay|freecharge|airtel|ikwik|amazonpay|pingpay|pnb|boi|cnrb|mahb|uboi|idbi|uco|iob|cboi|kvb|sib|indus|federal|rbl|dbs|hsbc|jio)\b`), ok: func(t []byte, _, e int) bool {
		return !(e < len(t) && t[e] == '.' && letter(t, e+1)) // that is a web address
	}},
	{kind: "GSTIN", re: regexp.MustCompile(`(?i)\d{2}[a-z]{5}\d{4}[a-z][a-z\d]z[a-z\d]`), ok: word},
	{kind: "PAN", re: regexp.MustCompile(`(?i)(?:[a-z][ .\-/]?){5}(?:\d[ .\-/]?){4}[a-z]`), ok: func(t []byte, s, e int) bool {
		// Written with gaps, it must be in capitals or be called a PAN: "order 1234 a" is not one.
		return word(t, s, e) && (e-s == 10 || panWord.Match(before(t, s, 40)) || capitals(t[s:s+5]) && capitals(t[e-1:e]) && !reference.Match(t[:s+5]))
	}},
	{kind: "CARD", re: regexp.MustCompile(`\d{4}[ \-]?\d{4}[ \-]?\d{4}[ \-]?\d{4}|3[47]\d{2}[ \-]?\d{6}[ \-]?\d{5}|[3-6]\d{12,18}`), ok: func(t []byte, s, e int) bool {
		// A mistyped card is still private. The check digit only settles cases that
		// neither the usual grouping nor a word nearby makes clear.
		return alone(t, s, e) && (luhn(onlyDigits(t[s:e])) || grouped.Match(t[s:e]) || cardWord.Match(before(t, s, 40)))
	}},
	{kind: "PHONE", re: regexp.MustCompile(`\+\d{1,3}(?:` + gap + `?\(?\d{2,5}\)?){2,5}`), ok: func(t []byte, s, e int) bool {
		n := len(onlyDigits(t[s:e]))
		return n >= 8 && n <= 15 && !digit(t, e)
	}},
	{kind: "AADHAAR", re: regexp.MustCompile(`\d{4}` + gap + `\d{4}` + gap + `\d{4}`), ok: func(t []byte, s, e int) bool {
		rest := bytes.TrimLeft(t[e:min(e+7, len(t))], " .-/")
		sixteen := len(rest) < len(t[e:min(e+7, len(t))]) && len(rest) >= 4 && len(onlyDigits(rest[:4])) == 4 && !digit(rest, 4)
		return alone(t, s, e) && !sixteen && !years(onlyDigits(t[s:e]))
	}},
	{kind: "PHONE", re: regexp.MustCompile(`(?:91[ .\-]*|0)?(?:\(?[6-9]\d{4}\)?` + gap + `?\d{5}|[6-9]\d{2}[ .\-]\d{3}[ .\-]\d{4}|[6-9]\d{3}[ .\-]\d{3}[ .\-]\d{3}|[6-9]\d{3}[ .\-]\d{6}|[6-9]\d(?:[ .\-]\d{2}){4})`), ok: func(t []byte, s, e int) bool {
		return bareNumber(t, s, e) && !amounts(t, s, e)
	}},
	{kind: "PHONE", re: regexp.MustCompile(`0\d{2,4}[ \-]\d{6,8}`), ok: bareNumber},
	{kind: "AADHAAR", re: regexp.MustCompile(`\d{12}`), ok: func(t []byte, s, e int) bool {
		return alone(t, s, e) && (aadhaar.Match(before(t, s, 80)) || bareNumber(t, s, e))
	}},
}

var firstPhone = slices.IndexFunc(rules, func(r rule) bool { return r.kind == "PHONE" })

// Find returns the personal data in s, in order and without overlaps.
func Find(s string) []Span {
	t, pos := normalise(s)
	var out []Span
	hasAt, written := bytes.IndexByte(t, '@') >= 0, enoughDigits(s)
	take := func(kind string, start, end int) int {
		if kind == "PHONE" || kind == "AADHAAR" {
			end = tail(t, start, end)
			if start > 0 && t[start-1] == '+' {
				start--
			}
		}
		out = append(out, Span{kind, pos[start], pos[end]})
		clear(t[start:end])
		return end
	}
	aloud := func(kind string, start, end int) { take(kind, start, end) }
	for i, r := range rules {
		if i == firstPhone && written { // before the rules that would take a part of such a number
			readMixed(t, aloud)
		}
		if address := r.kind == "EMAIL" || r.kind == "UPI"; address && !hasAt || !address && !written {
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
			from = take(r.kind, a, b)
		}
	}
	emailsAloud(t, aloud)
	readAloud(t, aloud)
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
