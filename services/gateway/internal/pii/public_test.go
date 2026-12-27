package pii

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Public is what testdata/public.py prepares.
type public struct {
	Ordinary map[string][]string
	Topics   map[string]map[string][]string
}

func readPublic(t *testing.T) map[string]public {
	dir := os.Getenv("GUARD_DATA")
	if dir == "" {
		t.Skip("GUARD_DATA is not set; see testdata/public.py")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "guard.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]public
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	return all
}

// Ordinary messages hold no personal data worth hiding, but for a few addresses read
// aloud ("john at gmail dot com"). Any other change is a false alarm.
var address = regexp.MustCompile(`(?i)(?:@| at |एट |ऐट |அட் |এট ).*(?:dot com|डॉट कॉम|டாட் காம|ডট কম)`)

func TestPublicMessagesAreLeftAlone(t *testing.T) {
	const most = 1.0 / 1000
	for _, part := range []string{"dev", "test"} {
		all := readPublic(t)[part]
		names := make([]string, 0, len(all.Ordinary))
		for name := range all.Ordinary {
			names = append(names, name)
		}
		sort.Strings(names)
		changed, total, real := 0, 0, 0
		for _, name := range names {
			n := 0
			for _, s := range all.Ordinary[name] {
				if got := NewVault().Redact(s); got != s {
					if address.MatchString(s) {
						real++
						continue
					}
					n++
					t.Logf("%s %s: %q became %q", part, name, s, got)
				}
			}
			t.Logf("%s %-10s %d of %d changed", part, name, n, len(all.Ordinary[name]))
			changed, total = changed+n, total+len(all.Ordinary[name])
		}
		t.Logf("%s all: %d of %d changed for no reason, and %d addresses hidden", part, changed, total, real)
		if float64(changed) > most*float64(total) {
			t.Errorf("%s: more than 1 in 1,000 ordinary messages were changed", part)
		}
	}
}

// ways to write a number down. Each is tried with many random numbers.
var ways = []struct {
	name, kind string
	write      func(d string) string
}{
	{"plain digits", "PHONE", func(d string) string { return "call " + d }},
	{"+91, spaced", "PHONE", func(d string) string { return "+91 " + d[:5] + " " + d[5:] }},
	{"spaced dash", "PHONE", func(d string) string { return "call " + d[:5] + " - " + d[5:] }},
	{"slash", "PHONE", func(d string) string { return "my number is " + d[:5] + "/" + d[5:] }},
	{"Hindi digits", "PHONE", func(d string) string { return "मेरा नंबर " + hindiDigits(d) + " है" }},
	{"English words", "PHONE", func(d string) string { return "my number is " + say(d, english) }},
	{"Hinglish words", "PHONE", func(d string) string { return "mera number " + say(d, hinglish) + " hai" }},
	{"Hindi words", "PHONE", func(d string) string { return "मेरा नंबर " + say(d, hindi) + " है" }},
	{"English in Hindi letters", "PHONE", func(d string) string { return "नंबर नोट कीजिए " + say(d, englishInHindi) }},
	{"Hindi pairs", "PHONE", func(d string) string { return "मेरा नंबर " + pairs(d) + " है" }},
	{"words with double", "PHONE", func(d string) string { return "it is " + doubled(d, english, "double ") }},
	{"digits, then words", "PHONE", func(d string) string { return "mera number " + d[:5] + " " + say(d[5:], hinglish) }},
	{"Aadhaar, spaced", "AADHAAR", func(d string) string { return "aadhaar " + d[:4] + " " + d[4:8] + " " + d[8:] + "21" }},
	{"Aadhaar, slashes", "AADHAAR", func(d string) string { return "aadhaar " + d[:4] + "/" + d[4:8] + "/" + d[8:] + "21" }},
	{"Aadhaar, Hindi words", "AADHAAR", func(d string) string { return "मेरा आधार " + say(d+"21", hindi) + " है" }},
}

var (
	english        = strings.Fields("zero one two three four five six seven eight nine")
	hinglish       = strings.Fields("shunya ek do teen chaar paanch chhe saat aath nau")
	hindi          = strings.Fields("शून्य एक दो तीन चार पांच छह सात आठ नौ")
	englishInHindi = strings.Fields("जीरो वन टू थ्री फोर फाइव सिक्स सेवन एट नाइन")
)

func say(d string, words []string) string {
	out := make([]string, len(d))
	for i := range len(d) {
		out[i] = words[d[i]-'0']
	}
	return strings.Join(out, " ")
}

func doubled(d string, words []string, twice string) string {
	var out []string
	for i := 0; i < len(d); i++ {
		w := words[d[i]-'0']
		if i+1 < len(d) && d[i] == d[i+1] {
			w, i = twice+w, i+1
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

func pairs(d string) string {
	var out []string
	for i := 0; i < len(d); i += 2 {
		if d[i] == '0' {
			out = append(out, hindi[0], hindi[d[i+1]-'0'])
			continue
		}
		out = append(out, strings.Split(hindiNumbers[int(d[i]-'0')*10+int(d[i+1]-'0')], "/")[0])
	}
	return strings.Join(out, " ")
}

func hindiDigits(d string) string {
	return strings.Map(func(r rune) rune { return r - '0' + 0x966 }, d)
}

func TestNumbersHoweverWritten(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, w := range ways {
		const tries = 400
		missed, example := 0, ""
		for range tries {
			d := fmt.Sprintf("%d%09d", 6+r.IntN(4), r.IntN(1e9))
			if w.kind == "AADHAAR" {
				d = fmt.Sprintf("%d%09d", 2+r.IntN(4), r.IntN(1e9))
			}
			if s := w.write(d); !strings.Contains(NewVault().Redact(s), "["+w.kind+"_1]") {
				missed++
				example = s + " -> " + NewVault().Redact(s)
			}
		}
		t.Logf("%-26s hidden %d of %d", w.name, tries-missed, tries)
		if missed > 0 {
			t.Errorf("%s: %d of %d got through, such as %q", w.name, missed, tries, example)
		}
	}
}
