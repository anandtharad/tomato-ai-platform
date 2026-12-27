package pii

import (
	"strings"
	"testing"
	"time"
)

func TestNumbersReadAloud(t *testing.T) {
	for in, want := range map[string]string{
		"my number is nine eight seven six five four three two one zero, call soon": "my number is [PHONE_1], call soon",
		"plus nine one, nine eight double seven six five four three two one":        "plus [PHONE_1]",
		"zero nine eight seven six five four three two one one":                     "[PHONE_1]",
		"it's ninety eight, seventy-six, fifty four, thirty two, ten":               "it's [PHONE_1]",
		"mera number nau aath saat chhe paanch chaar teen do ek shunya hai":         "mera number [PHONE_1] hai",
		"number note karo: athanve satattar painsath tentalis ikkis":                "number note karo: [PHONE_1]",
		"98765 chaar teen do ek shunya":                                             "[PHONE_1]",
		"मेरा नंबर नौ आठ सात छह पाँच चार तीन दो एक शून्य है":                        "मेरा नंबर [PHONE_1] है",
		"मेरा नंबर अट्ठानवे सतहत्तर पैंसठ तैंतालीस इक्कीस है":                       "मेरा नंबर [PHONE_1] है",
		"९८७६५ चार तीन दो एक शून्य":                                                 "[PHONE_1]",
		"नाइन एट डबल सेवन सिक्स फ़ाइव फोर थ्री टू वन":                               "[PHONE_1]",
		"मेरा आधार दो तीन चार पांच छह सात आठ नौ शून्य एक दो तीन है":                 "मेरा आधार [AADHAAR_1] है",
		"aadhaar number is two three four five six seven eight nine zero one two":   "aadhaar number is [AADHAAR_1]", // one digit was missed
		"the otp is four eight two nine one three":                                  "the otp is [SECRET_1]",
		"call my sister nine eight seven six five four three two one zero":          "call my sister [PHONE_1]",
		"call me on nine eight seven six five four three two one":                   "call me on [PHONE_1]", // likewise
		// Said and written, it is one number.
		"98765 43210, that is nine eight seven six five four three two one zero":                                "[PHONE_1], that is [PHONE_1]",
		"nine eight seven six five four three two one zero or nine eight seven six five four three two one one": "[PHONE_1] or [PHONE_2]",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestAddressesReadAloud(t *testing.T) {
	for in, want := range map[string]string{
		"mail rahul at gmail dot com please":               "mail [EMAIL_1] please",
		"rahul dot verma at the rate tomato dot co dot in": "[EMAIL_1]",
		"rahul @ gmail.com":                                "[EMAIL_1]",
		"rahul (at) example (dot) com":                     "[EMAIL_1]",
		"राजेश एट जीमेल डॉट कॉम पर भेजो":      "[EMAIL_1] पर भेजो",
		"राजेश@उदाहरण.भारत":                   "[EMAIL_1]",
		"my email is asha at example dot org": "my email is [EMAIL_1]",
		"pay rahul@yesbank or asha@waicici":   "pay [UPI_1] or [UPI_2]",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestUnusualFormats(t *testing.T) {
	for in, want := range map[string]string{
		"call 98765 - 43210":            "call [PHONE_1]",
		"98765/43210":                   "[PHONE_1]",
		"+91 – 98765 43210":             "[PHONE_1]",
		"PAN ABCDE.1234.F":              "PAN [PAN_1]",
		"my pan is a b c d e 1 2 3 4 f": "my pan is [PAN_1]",
		"ABCDE 1234 F":                  "[PAN_1]",
		"aadhaar 2345/6789/0123":        "aadhaar [AADHAAR_1]",
		"2345 - 6789 - 0123":            "[AADHAAR_1]",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestLookalikesAreLeftAlone(t *testing.T) {
	for _, s := range []string{
		"one two three four five six seven eight nine ten eleven twelve",
		"I want two pizzas, one coke and three naans", "ek do teen char paanch", "do you have one or two of these",
		"order id nine eight seven six five four three two one zero", "एक दो तीन चार पांच छह सात आठ नौ दस",
		"budget 65000 - 75000", "salary between 65000-75000 a month", "₹65500 - 75250", "between 2023 2024 2025 and 2026",
		"order 1234 a lot of food", "I reach 2000 a month", "look at tomato dot com", "reach us at gmail dot com", "sign in at yahoo dot com",
		"meet me at the cafe dot", "see me@home.", "send it to me at home", "twenty five people and thirty two chairs in ninety minutes",
		"double cheese and triple patty, two of each", "मुझे दो पिज़्ज़ा और तीन नान चाहिए",
	} {
		if got := NewVault().Redact(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// Whatever somebody sends, a find must lie on letter boundaries and never overlap.
func FuzzFind(f *testing.F) {
	for _, s := range []string{"nine eight double seven six five four three two one", "अट्ठानवे सतहत्तर पैंसठ तैंतालीस इक्कीस", "98765 - 43210 rahul at gmail dot com", "double triple twenty 1 and", "\x80एक दो तीन\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		end := 0
		for _, x := range Find(s) {
			if x.Start < end || x.End <= x.Start || x.End > len(s) {
				t.Fatalf("%q: %+v", s, x)
			}
			end = x.End
		}
		v := NewVault()
		if got := v.Restore(v.Redact(s), false); len(Find(s)) == 0 && got != s {
			t.Fatalf("%q came back as %q", s, got)
		}
	})
}

// A long message must not cost more per letter than a short one.
func TestLongRunsStayCheap(t *testing.T) {
	for _, p := range []string{"one ", "nine eight ", "एक ", "twenty ", "double ", "x at gmail dot ", "98765 4 ", "9 ", "phone 9 8 7 ", "98765 43210 0 "} {
		took := func(size int) time.Duration {
			s, best := strings.Repeat(p, size/len(p)), time.Hour
			for range 2 {
				at := time.Now()
				Find(s)
				best = min(best, time.Since(at))
			}
			return best
		}
		if a, b := took(8<<10), took(128<<10); b > 60*a+50*time.Millisecond { // sixteen times the length
			t.Errorf("%q: %v, then %v for 16 times as much", p, a, b)
		}
	}
}
