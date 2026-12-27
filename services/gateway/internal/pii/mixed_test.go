package pii

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// anyhow writes the digits of d in a random mix: groups of any length, in figures of either
// script or in words of any language, with spaces or dashes between.
func anyhow(r *rand.Rand, d string, words bool) string {
	var out strings.Builder
	for i := 0; i < len(d); {
		if i > 0 {
			out.WriteString([]string{" ", " ", " ", "-", "  "}[r.IntN(5)])
		}
		n := min(1+r.IntN(5), len(d)-i)
		part := d[i : i+n]
		switch pick := r.IntN(6); {
		case words && pick < 3:
			out.WriteString(say(part, [][]string{english, hinglish, hindi}[pick]))
		case pick == 3:
			out.WriteString(hindiDigits(part))
		default:
			out.WriteString(part)
		}
		i += n
	}
	return out.String()
}

var saysPhone = []string{"Mera mobile %s hai", "my phone number is %s", "मेरा नंबर %s है", "Mera dusra number %s hai.", "call me on %s", "whatsapp: %s, thanks", "Grammar theek karo: Mera mobile %s hai, mera naam Asha hai."}

// What is left of a number when only a part of it was hidden.
var leftover = regexp.MustCompile(`[0-9०-९]|(?i)\b(?:` + strings.Join(append(append([]string{}, english...), hinglish...), "|") + `)\b|` + strings.Join(hindi, "|"))

func TestNumbersInAnyMix(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, c := range []struct {
		name  string
		words bool
		write func(d string) string
	}{
		{"ten digits", true, func(d string) string { return d }},
		{"ten digits, no words", false, func(d string) string { return d }},
		{"one too many at the end", true, func(d string) string { return d + fmt.Sprint(r.IntN(10)) }},
		{"a zero too many", true, func(d string) string { return d + "0" }},
		{"a zero before", true, func(d string) string { return "0" + d }},
		{"91 before", true, func(d string) string { return "91" + d }},
	} {
		const tries = 3000
		missed, example := 0, ""
		for range tries {
			d := fmt.Sprintf("%d%09d", 6+r.IntN(4), r.IntN(1e9))
			frame := saysPhone[r.IntN(len(saysPhone))]
			s := fmt.Sprintf(frame, anyhow(r, c.write(d), c.words))
			got := NewVault().Redact(s)
			if rest := strings.ReplaceAll(got, "_1]", "]"); leftover.MatchString(rest) {
				missed++
				if example == "" || r.IntN(missed) == 0 {
					example = s + " -> " + got
				}
			}
		}
		t.Logf("%-24s hidden whole: %d of %d", c.name, tries-missed, tries)
		if missed > 0 {
			t.Errorf("%s: %d of %d, such as %q", c.name, missed, tries, example)
		}
	}
}

// The same shapes, where they are not a phone number.
func TestRowsOfNumbersAreLeftAlone(t *testing.T) {
	for _, s := range []string{
		"average of 8 7 9 6 8 7 9 8 7 8 please", "marks: 9 8 7 6 5 4 3 2 1 0",
		"sum 750 600 500 and 20", "sizes 6 7 8 9 10 11 12", "Order number 98765 4321 shunya", "order no 9 8 7 6 5 4 3 2 1 0",
		"invoice 98765 432 10 is due", "the number of people was 700 in 2024 and 900 in 2025",
		"mujhe 75000 6000 do", "₹98765 4321 0", "pay between 65000 75000",
		"call at 9 30 on 12 12 2026", "table of 7 14 21 28 35 42", "9.8 7.6 5.4 3.2 1.0",
	} {
		if got := NewVault().Redact(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
	for in, want := range map[string]string{ // a number, and then a count of something
		"call 98765 43210 two times":                                "call [PHONE_1] two times",
		"call me on 9876543210 2 baar":                              "call me on [PHONE_1] 2 baar",
		"9876543210 ko 5 baje call karna":                           "[PHONE_1] ko 5 baje call karna",
		"phone 9876543210, 2 orders":                                "phone [PHONE_1], 2 orders",
		"nau aath saat chhe paanch chaar teen do ek shunya do baar": "[PHONE_1] do baar",
		"phone 9876543210 9:30":                                     "phone [PHONE_1] 9:30",
		"9876543210 0\n9123456780 5":                                "[PHONE_1] 0\n[PHONE_2] 5",
		"9876543210 9123456780":                                     "[PHONE_1] [PHONE_2]",
		"mobile 98765 4321 shunya aur 91234 5678 shunya":            "mobile [PHONE_1] aur [PHONE_2]",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}
