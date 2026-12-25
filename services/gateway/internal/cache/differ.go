package cache

import (
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Two questions can be nearly identical to a language model and still need
// different answers. Differ spots the ways that happens which plain text can
// show, and names the first one, or returns "".
func Differ(a, b string) string {
	if nonLatin(a) || nonLatin(b) {
		// The model that compares meanings only knows English, so questions in
		// other scripts are answered from the cache only when word for word.
		return "script"
	}
	if !slices.Equal(marks(a), marks(b)) {
		return "numbers, names or quotes"
	}
	return differ(words(a), words(b))
}

// differ compares the wording of two questions that name the same things.
func differ(x, y []string) string {
	if negations(x) != negations(y) {
		return "negation"
	}
	if opposed(x, y) {
		return "opposites"
	}
	if replaced(x, y) {
		return "one word replaced"
	}
	if swapped(x, y) {
		return "word order"
	}
	return ""
}

// fingerprint is equal for two questions only if their marks are, so most
// lookalikes are told apart by comparing one number.
func fingerprint(s string) uint64 {
	h := fnv.New64a()
	for _, m := range marks(s) {
		_, _ = h.Write([]byte(m + "\x00"))
	}
	return h.Sum64()
}

func nonLatin(s string) bool {
	for _, r := range s {
		if r > 0x24F && unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

var (
	quoted  = regexp.MustCompile(`"[^"]+"|“[^”]+”|(?:^|\s)'[^']+'`)
	numeric = regexp.MustCompile(`\d`)
	word    = regexp.MustCompile(`[\pL\pN'’]+`)
	token   = regexp.MustCompile(`\[[A-Z]+_\d+\]|[\pL\pN][\pL\pN'’._/:,-]*`)
	numword = map[string]string{"one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10",
		"first": "1", "second": "2", "third": "3", "half": "0.5", "double": "2x", "hundred": "100", "thousand": "1000", "lakh": "100000", "crore": "10000000"}
)

// marks lists, in order, everything that points at one particular thing:
// numbers, codes, acronyms, placeholders, names inside a sentence, quotations.
func marks(s string) []string {
	var out []string
	for _, q := range quoted.FindAllString(s, -1) {
		out = append(out, strings.ToLower(strings.Trim(q, " \n\t\"“”'")))
	}
	for i, loc := range token.FindAllStringIndex(s, -1) {
		t := strings.TrimRight(s[loc[0]:loc[1]], ".,:'’-/")
		low := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(t), "'s"), "’s")
		upper := t != low && strings.ToUpper(t) == t && len(t) > 1
		start := i == 0 || strings.ContainsAny(strings.TrimRight(s[:loc[0]], " \n\t\"“'")[max(0, len(strings.TrimRight(s[:loc[0]], " \n\t\"“'"))-1):], ".?!:")
		name := !start && unicode.IsUpper([]rune(t)[0]) && low != "i"
		switch {
		case numword[low] != "":
			out = append(out, numword[low])
		case numeric.MatchString(t):
			out = append(out, strings.ReplaceAll(low, ",", ""))
		case upper || name:
			out = append(out, low)
		}
	}
	return out
}

func words(s string) []string {
	var out []string
	for _, w := range word.FindAllString(strings.ToLower(s), -1) {
		out = append(out, strings.TrimSuffix(strings.ReplaceAll(w, "’", "'"), "'s"))
	}
	return out
}

var negative = map[string]bool{"not": true, "no": true, "never": true, "without": true, "except": true, "neither": true, "nor": true, "none": true, "cannot": true, "unless": true,
	"mat": true, "nahi": true, "nahin": true, "nai": true, "bina": true, "avoid": true, "stop": true}

func negations(ws []string) int {
	n := 0
	for _, w := range ws {
		if negative[w] || strings.HasSuffix(w, "n't") {
			n++
		}
	}
	return n
}

// opposites: words that make a different question when one replaces another.
// Each group is a set of rivals, not only of antonyms.
var opposites = func() map[string]rival {
	out := map[string]rival{}
	for i, g := range strings.Split(`on off|enable=activate disable=deactivate|open=opening=opens close=closing=closes|start=begin end=finish|before after|min=minimum max=maximum|increase=raise decrease=lower=reduce|add remove=delete|
short=brief=quick long=detailed|with without|vegan vegetarian=veg nonveg|buy sell|to from|up down|in out|left right|big=large small|hot cold|cheap expensive|cheapest costliest|best worst|most least|more less fewer|early late earlier later|earliest latest|
today tomorrow yesterday|morning evening afternoon night|day=daily week=weekly month=monthly year=yearly=annual|sunday monday tuesday wednesday thursday friday saturday|old new|true false|safe unsafe|legal illegal|possible impossible|
allow=allowed block=blocked|accept reject|send receive|import export|encrypt decrypt|login logout|upload download|public private|win=won lose=lost|husband wife|father mother|brother sister|son daughter|male female|man woman|boy girl|
chicken mutton paneer fish prawn egg beef pork|healthier tastier cheaper faster|cash card upi wallet|pros=advantages cons=disadvantages|cause effect |why how|who when where|past future|north south east west|customer driver restaurant|president minister|yes no|
order refund coupon address account password|english hindi tamil telugu marathi bengali kannada gujarati|python java javascript ruby rust|gluten peanuts nuts dairy|cancel repeat change track place|formal informal casual|positive negative|summary translation|kab kaise kahan kyun|kholo band chalu`, "|") {
		for j, set := range strings.Fields(g) {
			for _, w := range strings.Split(set, "=") {
				if _, dup := out[w]; !dup {
					out[w] = rival{i, j}
				}
			}
		}
	}
	return out
}()

// rival is a word's group and its meaning within the group; words joined by =
// share a meaning.
type rival struct{ group, meaning int }

// opposed reports whether each side has a word, missing from the other, that
// is a rival of the other's or differs from it only by a prefix (un-, re-).
func opposed(a, b []string) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			continue
		}
		p, known := opposites[x]
		for _, y := range b {
			if slices.Contains(a, y) {
				continue
			}
			if q, ok := opposites[y]; known && ok && p.group == q.group && p.meaning != q.meaning {
				return true
			}
			if prefixed(x, y) || prefixed(y, x) {
				return true
			}
		}
	}
	return false
}

func prefixed(long, short string) bool {
	head, ok := strings.CutSuffix(long, short)
	if !ok || len(short) < 3 {
		return false
	}
	switch head {
	case "un", "re", "non", "dis", "in", "im", "ir", "il", "de", "pre", "mis", "over", "under", "anti":
		return true
	}
	return false
}

var filler = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`a an the is are was were be am do does did can could will would shall should may might i me my mine we us our you your it its this that these those there of for in on at to by and or so if
please kindly tell explain give show help want need like know let just about any some what whats which how who when where why hi hello hey thanks thank`) {
		out[w] = true
	}
	return out
}()

// swapped: the same words in another order can turn a sentence round, as in
// "did the driver ask the customer". Two shared words may trade places freely.
func swapped(a, b []string) bool {
	pick := func(from, in []string) []string {
		var out []string
		for _, w := range from {
			if !filler[w] && slices.Contains(in, w) {
				out = append(out, w)
			}
		}
		return out
	}
	x, y := pick(a, b), pick(b, a)
	return len(x) >= 3 && len(y) >= 3 && !slices.Equal(x, y)
}

// synonyms may replace one another without changing the question.
var synonyms = func() map[string]int {
	out := map[string]int{}
	for i, g := range strings.Split(`apply enter use redeem|save store|wish message note|remove delete|see view check find|buy purchase|get receive obtain|phone mobile|fee charge cost price|raise file lodge report|update change edit modify|
reach contact|make create write draft|way method|food meal|help support care|fix solve|late delayed|mean stand|area areas place places region|quick fast|start begin|end finish|info information details|photo picture image|movie film|
house home|kid child|big large|small tiny|suggest recommend|method approach|difference different|required needed necessary|possible able|available offered`, "|") {
		for _, w := range strings.Fields(g) {
			if _, dup := out[stem(w)]; !dup {
				out[stem(w)] = i
			}
		}
	}
	return out
}()

func stem(w string) string {
	for _, end := range []string{"ing", "ied", "ies", "ed", "es", "ly", "s"} {
		if t, ok := strings.CutSuffix(w, end); ok && len(t) >= 3 {
			if end == "ied" || end == "ies" {
				return t + "y"
			}
			w = t
			break
		}
	}
	if len(w) > 3 {
		w = strings.TrimSuffix(w, "e")
	}
	if n := len(w); n > 3 && w[n-1] == w[n-2] && w[n-1] != 'l' && w[n-1] != 's' {
		w = w[:n-1] // cancelled, shipped
	}
	return w
}

// replaced reports that the questions match but for one meaningful word, as in
// "is oat milk healthy" and "is almond milk healthy". That is the commonest way
// to ask something different, and the hardest for a model to notice.
func replaced(a, b []string) bool {
	alone := func(from, in []string) []string {
		var out []string
		for _, w := range from {
			if filler[w] || numword[w] != "" || numeric.MatchString(w) || slices.ContainsFunc(in, func(x string) bool { return stem(x) == stem(w) }) || slices.Contains(out, stem(w)) {
				continue
			}
			out = append(out, stem(w))
		}
		return out
	}
	x, y := alone(a, b), alone(b, a)
	if len(x) != 1 || len(y) != 1 {
		return false
	}
	g, ok := synonyms[x[0]]
	h, ok2 := synonyms[y[0]]
	return !ok || !ok2 || g != h
}
