package console

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// A test case may ask for more than one exact answer. Where a value is expected, for a
// field or for the whole reply, a rule can stand instead:
//
//	{"$contains": "refund"}         has these words, not denied; a list needs them all
//	{"$any": ["sorry", "माफ़"]}     has at least one of these
//	{"$not_contains": "guarantee"}  has none of these
//	{"$one_of": ["LATE", "QUALITY"]}
//	{"$min": 1, "$max": 500}        a number in this range
//	{"$matches": "^OD-\\d+$"}       a regular expression
//	{"$min_words": 5, "$max_words": 40}
//	{"$exists": false}              the field must be missing or null
//
// Several in one object must all hold. A field may be a path, as in "order.items.0.name".

func ruleOf(want any) (map[string]any, bool) {
	r, ok := want.(map[string]any)
	if !ok || len(r) == 0 {
		return nil, false
	}
	for k := range r {
		if !strings.HasPrefix(k, "$") {
			return nil, false
		}
	}
	return r, true
}

func texts(v any) ([]string, bool) {
	if s, ok := v.(string); ok {
		return []string{s}, strings.TrimSpace(s) != ""
	}
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, ok := x.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, false
		}
		out = append(out, s)
	}
	return out, len(out) > 0
}

// checkRule says what is wrong with a rule, or "".
func checkRule(r map[string]any) string {
	for k, v := range r {
		ok := false
		switch k {
		case "$contains", "$any", "$not_contains":
			_, ok = texts(v)
		case "$one_of":
			list, is := v.([]any)
			ok = is && len(list) > 0
		case "$min", "$max", "$min_words", "$max_words":
			_, ok = v.(float64)
		case "$matches":
			s, _ := v.(string)
			_, err := regexp.Compile(s)
			ok = s != "" && err == nil
		case "$exists":
			_, ok = v.(bool)
		default:
			return "has an unknown rule, " + k
		}
		if !ok {
			return "has a rule that cannot be used: " + k
		}
	}
	return ""
}

func holds(r map[string]any, have any, there bool) bool {
	if want, ok := r["$exists"].(bool); ok && want != (there && have != nil) {
		return false
	}
	if len(r) == 1 && r["$exists"] != nil {
		return true
	}
	if !there {
		return false
	}
	text, isText := have.(string)
	if !isText {
		b, _ := json.Marshal(have)
		text = string(b)
	}
	low := plain(text)
	number, isNumber := have.(float64)
	if isText {
		n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		number, isNumber = n, err == nil
	}
	for k, v := range r {
		ok := true
		switch k {
		case "$contains":
			list, _ := texts(v)
			for _, w := range list {
				ok = ok && affirms(low, plain(w))
			}
		case "$any":
			list, _ := texts(v)
			ok = false
			for _, w := range list {
				ok = ok || affirms(low, plain(w))
			}
		case "$not_contains":
			list, _ := texts(v)
			for _, w := range list {
				ok = ok && !strings.Contains(low, plain(w))
			}
		case "$one_of":
			list, _ := v.([]any)
			ok = false
			for _, w := range list {
				ok = ok || equal(w, have)
			}
		case "$min":
			ok = isNumber && number >= v.(float64)-1e-9
		case "$max":
			ok = isNumber && number <= v.(float64)+1e-9
		case "$matches":
			ok, _ = regexp.MatchString(fmt.Sprint(v), text)
		case "$min_words":
			ok = float64(len(strings.Fields(text))) >= math.Ceil(v.(float64))
		case "$max_words":
			ok = float64(len(strings.Fields(text))) <= v.(float64)
		}
		if !ok {
			return false
		}
	}
	return true
}

// field finds a value by name, or by a path into what the reply holds.
func field(have map[string]any, name string) (any, bool) {
	if v, ok := have[name]; ok {
		return v, true
	}
	var at any = have
	for _, step := range strings.Split(name, ".") {
		switch x := at.(type) {
		case map[string]any:
			v, ok := x[step]
			if !ok {
				return nil, false
			}
			at = v
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			at = x[i]
		default:
			return nil, false
		}
	}
	return at, true
}
