package pii

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// People read numbers out, and speech-to-text writes down what it hears: "nau aath
// saat…", "nine eight double seven", "अट्ठानवे सतहत्तर". This file reads such runs as
// digits, so that they can be judged like any other number.
//
// What a word is worth matters less than how many digits it stands for: a number is
// private because it has ten digits, not because of which ones.

// hindiNumbers are 0 to 99, with "/" between spellings. Dots under letters are left
// out and ँ is written ं, as plain does to the text.
var hindiNumbers = strings.Fields(`
शून्य/जीरो/सिफर एक दो तीन चार पांच/पाच छह/छः/छ/छे/छै सात आठ नौ
दस ग्यारह बारह तेरह चौदह पंद्रह/पन्द्रह सोलह सत्रह/सतरह अठारह/अट्ठारह उन्नीस
बीस इक्कीस बाईस/बाइस तेईस/तेइस चौबीस पच्चीस छब्बीस सत्ताईस/सत्ताइस अट्ठाईस/अट्ठाइस/अठ्ठाईस/अठाईस उनतीस/उन्तीस
तीस इकतीस/इकत्तीस बत्तीस तैंतीस/तेंतीस चौंतीस पैंतीस छत्तीस सैंतीस अडतीस उनतालीस/उन्तालीस/उनचालीस
चालीस इकतालीस बयालीस तैंतालीस/तेंतालीस चौवालीस/चवालीस पैंतालीस छियालीस सैंतालीस अडतालीस उनचास/उन्चास
पचास इक्यावन बावन तिरपन/तिरेपन चौवन पचपन छप्पन सत्तावन अट्ठावन/अठावन उनसठ
साठ इकसठ बासठ तिरसठ/तिरेसठ चौंसठ/चौसठ पैंसठ छियासठ सडसठ अडसठ उनहत्तर
सत्तर इकहत्तर बहत्तर तिहत्तर चौहत्तर पचहत्तर छिहत्तर सतहत्तर अठहत्तर उनासी/उन्यासी
अस्सी इक्यासी बयासी तिरासी चौरासी पचासी छियासी सत्तासी अट्ठासी/अठासी नवासी
नब्बे इक्यानवे/इक्यानबे बानवे/बानबे तिरानवे/तिरानबे चौरानवे/चौरानबे पचानवे/पंचानवे/पचानबे छियानवे/छियानबे सत्तानवे/सत्तानबे अट्ठानवे/अठानवे/अट्ठानबे निन्यानवे/निन्यानबे`)

const (
	digitWords = `zero=0 oh=0 one=1 two=2 three=3 four=4 five=5 six=6 seven=7 eight=8 nine=9
ten=10 eleven=11 twelve=12 thirteen=13 fourteen=14 fifteen=15 sixteen=16 seventeen=17 eighteen=18 nineteen=19
shunya=0 shoonya=0 sunya=0 ziro=0 jiro=0 ek=1 do=2 teen=3 tin=3 char=4 chaar=4 paanch=5 panch=5 paach=5 pach=5
chhe=6 chhah=6 chhai=6 chah=6 che=6 chha=6 cheh=6 saat=7 sat=7 saath=7 aath=8 aat=8 ath=8 nau=9 nou=9
das=10 gyarah=11 barah=12 baarah=12 terah=13 chaudah=14 pandrah=15 solah=16 satrah=17 atharah=18 athara=18 unnis=19
bees=20 tees=30 chalis=40 chaalis=40 pachas=50 pachaas=50 sattar=70 assi=80 nabbe=90
जीरो=0 ओह=0 वन=1 टू=2 थ्री=3 फोर=4 फाइव=5 सिक्स=6 सेवन=7 एट=8 नाइन=9`
	tensWords  = `twenty=2 thirty=3 forty=4 fourty=4 fifty=5 sixty=6 seventy=7 eighty=8 ninety=9`
	twiceWords = `double=2 dabal=2 triple=3 tripal=3 tripple=3 डबल=2 ट्रिपल=3`
	// Heard between the parts of a number, and worth nothing.
	joinWords = `and aur then phir dash hyphen और फिर डैश`
)

var (
	numbers = map[string]string{} // word -> its digits
	tens    = map[string]string{} // "twenty" -> "2", which a unit may complete
	twice   = map[string]int{}
	joins   = map[string]bool{}
	sounds  = map[string]string{} // the consonants of a Hindi number of two digits -> its digits
)

func init() {
	each := func(list string, put func(word, value string)) {
		for _, f := range strings.Fields(list) {
			w, v, _ := strings.Cut(f, "=")
			put(w, v)
		}
	}
	for n, spellings := range hindiNumbers {
		digits := string(rune('0' + n%10))
		if n >= 10 {
			digits = string(rune('0'+n/10)) + digits
		}
		for _, w := range strings.Split(spellings, "/") {
			numbers[w] = digits
			if s := sound(w); n > 10 && len(s) >= 3 {
				if _, taken := sounds[s]; !taken {
					sounds[s] = digits
				}
			}
		}
	}
	each(digitWords, func(w, v string) { numbers[w] = v })
	each(tensWords, func(w, v string) { tens[w] = v })
	each(twiceWords, func(w, v string) { twice[w] = int(v[0] - '0') })
	each(joinWords, func(w, _ string) { joins[w] = true })
}

// sound keeps the consonants of a word, so that the many ways to spell a Hindi number
// in English letters meet: athanve, atthaanave and अट्ठानवे are all "tnv". It is rough,
// and only trusted inside a run of other numbers.
func sound(w string) string {
	var b [16]byte
	n := 0
	put := func(c byte) {
		if n < len(b) && (n == 0 || b[n-1] != c) {
			b[n], n = c, n+1
		}
	}
	for i, r := range w {
		switch r {
		case 'क', 'ख', 'k', 'q', 'x':
			put('k')
		case 'g', 'ग':
			put('g')
		case 'c', 'च', 'छ':
			put('c')
		case 'j', 'z', 'ज':
			put('j')
		case 't', 'd', 'ट', 'ठ', 'ड', 'ढ', 'त', 'थ', 'द', 'ध':
			put('t')
		case 'n', 'm', 'न', 'ं', 'ण':
			put('n')
		case 'p', 'f', 'प', 'फ':
			put('p')
		case 'b', 'v', 'w', 'ब', 'व':
			put('v')
		case 'r', 'र':
			put('r')
		case 'l', 'ल':
			put('l')
		case 's', 'स', 'श':
			put('s')
		case 'a', 'e', 'i', 'o', 'u', 'अ', 'आ', 'इ', 'ई', 'उ', 'ऊ', 'ए', 'ओ':
			if i == 0 {
				put('a')
			}
		}
	}
	return string(b[:n])
}

// said is one step of a number read aloud: a word, or a short group of digits.
type said struct {
	start, end int
	digits     string
	word       bool
	rough      bool // known by its sound only
}

// plainWord writes a word in the one spelling the tables use. The result is only
// valid until the next call.
func plainWord(buf, w []byte) []byte {
	buf = buf[:0]
	for i := 0; i < len(w); {
		if c := w[i]; c < utf8.RuneSelf {
			buf = append(buf, c|0x20)
			i++
			continue
		}
		r, n := utf8.DecodeRune(w[i:])
		i += n
		switch {
		case r == 0x093C: // the dot under borrowed letters
			continue
		case r == 0x0901:
			r = 0x0902
		case r >= 0x0958 && r <= 0x095F: // the same letters with the dot built in
			r = []rune("कखगजडढफय")[r-0x0958]
		}
		buf = utf8.AppendRune(buf, r)
	}
	return buf
}

func wordRune(r rune) bool {
	return r|0x20 >= 'a' && r|0x20 <= 'z' || r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsMark(r))
}

// runs calls yield with each unbroken run of number words and digit groups that has
// at least three words in it.
func runs(t []byte, yield func([]said)) {
	var run []said
	words, rough, times, open := 0, 0, 0, -1 // open: the last item is a "twenty" that a unit may complete
	from := -1                               // where a "double" that is still waiting for its digit began
	flush := func() {
		switch {
		case words < 3:
		case rough == 0 || 2*rough >= words:
			yield(run)
		default: // a word that only sounds like a number ends the run: "my sister nine eight…"
			at, n := 0, 0
			for i := 0; i <= len(run); i++ {
				if i == len(run) || run[i].rough {
					if n >= 3 {
						yield(run[at:i])
					}
					at, n = i+1, 0
				} else if run[i].word {
					n++
				}
			}
		}
		run, words, rough, times, open, from = nil, 0, 0, 0, -1, -1
	}
	add := func(s, e int, digits string, word bool) {
		if times > 0 {
			if len(digits) == 1 {
				digits, s = strings.Repeat(digits, times), from
			}
			times, from = 0, -1
		}
		if open >= 0 && word && len(digits) == 1 && digits != "0" {
			last := &run[len(run)-1]
			last.digits, last.end, open = last.digits[:1]+digits, e, -1
			return
		}
		open = -1
		run = append(run, said{s, e, digits, word, false})
		if word {
			words++
		}
	}
	buf := make([]byte, 0, 64)
	for i, gap := 0, 0; i < len(t); {
		c := t[i]
		switch {
		case c >= '0' && c <= '9':
			j := i
			for j < len(t) && digit(t, j) {
				j++
			}
			if j-i > 6 || letter(t, j) {
				flush()
			} else {
				open = -1
				add(i, j, string(t[i:j]), false)
			}
			i, gap = j, 0
			continue
		case c >= utf8.RuneSelf || c|0x20 >= 'a' && c|0x20 <= 'z':
			j := i
			for j < len(t) {
				r, n := rune(t[j]), 1
				if r >= utf8.RuneSelf {
					r, n = utf8.DecodeRune(t[j:])
				}
				if !wordRune(r) {
					break
				}
				j += n
			}
			if j == i { // a sign, not a letter: "।" and "…" may stand between numbers
				r, n := utf8.DecodeRune(t[i:])
				if gap++; gap > 4 || r != '।' && r != '…' {
					flush()
				}
				i += n
				continue
			}
			if j-i > 48 {
				flush()
				i, gap = j, 0
				continue
			}
			buf = plainWord(buf, t[i:j])
			if d, ok := numbers[string(buf)]; ok {
				add(i, j, d, true)
			} else if d, ok := tens[string(buf)]; ok {
				add(i, j, d+"0", true)
				open = len(run) - 1
			} else if n := twice[string(buf)]; n > 0 {
				times, from, open = n, i, -1
			} else if joins[string(buf)] {
				open = -1
			} else if d, ok := sounds[sound(string(buf))]; ok && len(buf) >= 5 && buf[0] < utf8.RuneSelf { // Hindi letters have one spelling
				add(i, j, d, true)
				run[len(run)-1].rough = true
				rough++
			} else {
				flush()
			}
			i, gap = j, 0
			continue
		case c == ' ' || c == '\t' || c == ',' || c == '-' || c == '.' || c == '/' || c == '+' || c == '(' || c == ')':
			if gap++; gap > 4 {
				flush()
			}
		default:
			flush()
		}
		i++
	}
	flush()
}

var (
	phoneCue  = regexp.MustCompile(`(?i)(?:phone|mobile|mob|number|call|contact|whatsapp|dial|reach me|फोन|फ़ोन|मोबाइल|नंबर|नम्बर|कॉल|व्हाट्सएप)[^\d]{0,40}$`)
	secretCue = regexp.MustCompile(`(?i)(?:\botp|\bcvv2?|\bmpin|one[ \-]?time (?:password|code)|(?:upi|atm|card) pin|ओटीपी|पिन)[^\d]{0,16}$`)
)

// readAloud finds the numbers in t that were written in words.
func readAloud(t []byte, found func(kind string, start, end int)) {
	runs(t, func(run []said) {
		all := join(run)
		start, end := run[0].start, run[len(run)-1].end
		ahead := before(t, start, 80)
		if reference.Match(before(t, start, 48)) || counting(run) {
			return
		}
		if len(all) >= 3 && len(all) <= 8 {
			if secretCue.Match(ahead) {
				found("SECRET", start, end)
			}
			return
		}
		isAadhaar := aadhaar.Match(ahead)
		if kind := numberKind(all, isAadhaar); kind != "" {
			found(kind, start, end)
			return
		}
		some := false
		for i := 0; i < len(run); i++ {
			if n, kind := numberAt(run[i:], isAadhaar); n > 0 {
				found(kind, run[i].start, run[i+n-1].end)
				some, i = true, i+n-1
			}
		}
		switch { // said wrongly, or heard wrongly, and still private
		case some || len(all) < 9 || len(all) > 14:
		case isAadhaar:
			found("AADHAAR", start, end)
		case phoneCue.Match(ahead):
			found("PHONE", start, end)
		}
	})
}

func join(run []said) string {
	var b strings.Builder
	for _, x := range run {
		b.WriteString(x.digits)
	}
	return b.String()
}

// numberKind says what d would be if it stood alone.
func numberKind(d string, isAadhaar bool) string {
	mobile := func(s string) bool { return len(s) == 10 && s[0] >= '6' }
	switch {
	case len(d) == 12 && (isAadhaar || d[:2] != "91" || !mobile(d[2:])):
		return "AADHAAR"
	case mobile(d), len(d) == 11 && d[0] == '0' && mobile(d[1:]), len(d) == 12:
		return "PHONE"
	}
	return ""
}

// numberAt says how many steps from the start of a longer run make up a number: the
// longest that does. Digits alone are left to the ordinary rules.
func numberAt(run []said, isAadhaar bool) (steps int, kind string) {
	d, words := "", 0
	for i, x := range run {
		d += x.digits
		if x.word {
			words++
		}
		if len(d) > 12 {
			break
		}
		// Twelve digits in the middle of more could be anything, unless the text says so.
		if k := numberKind(d, isAadhaar); words >= 3 && (k == "PHONE" || k != "" && isAadhaar) {
			steps, kind = i+1, k
		}
	}
	return steps, kind
}

// counting is "one, two, three…": each step is one more than the last.
func counting(run []said) bool {
	value := func(s string) int {
		n := 0
		for i := range len(s) {
			n = n*10 + int(s[i]-'0')
		}
		return n
	}
	for i := 1; i < len(run); i++ {
		if value(run[i].digits) != value(run[i-1].digits)+1 {
			return false
		}
	}
	return true
}

// digitsIn is every digit of a number, whether written or said.
func digitsIn(s []byte) string {
	out := onlyDigits(s)
	runs(s, func(run []said) {
		out = join(run)
	})
	return out
}

// Emails read aloud: "rahul at gmail dot com". "at" and "dot" are ordinary words, so
// this needs a mail service people know, or a text that speaks of mail. "At the rate"
// and "(at)" need neither.
const (
	saidName = `[\p{L}\p{M}\p{N}][\p{L}\p{M}\p{N}._+\-]*(?: +(?:dot|underscore|डॉट|डाट) +[\p{L}\p{M}\p{N}]+){0,3}`
	saidAt   = `at|एट|ऐट|अट|அட்|ஏட்|এট|অ্যাট`
	saidSure = `(?: +at the rate(?: of)? +| +एट द रेट +| *[\(\[] *at *[\)\]] *)`
	saidDot  = ` *(?:\.|\bdot\b|[\(\[]dot[\)\]]|डॉट|डाट|டாட்|ডট) *`
	saidEnd  = `(?:com|co|in|org|net|कॉम|काम|इन|காம[\p{L}\p{M}]*|কম)(?:` + saidDot + `(?:in|uk|इन))?`
	services = `(?:g ?mail|yahoo|outlook|hotmail|rediff(?:mail)?|icloud|proton(?:mail)?|ymail|zoho|a\.? ?o\.? ?l\.?|जीमेल|याहू|आउटलुक|हॉटमेल|रेडिफ(?:मेल)?|ஜிமெயில்|ஹாட்மெயில்|யாஹூ|জিমেইল|হটমেইল|ইয়াহু)`
	domain   = `[\p{L}\p{M}\p{N}\-]+`
)

var (
	knownMail = regexp.MustCompile(`(?i)(` + saidName + `)(?: *@ *| +(?:` + saidAt + `) +|` + saidSure + `)` + services + saidDot + saidEnd)
	sureMail  = regexp.MustCompile(`(?i)(` + saidName + `)` + saidSure + domain + saidDot + saidEnd)
	otherMail = regexp.MustCompile(`(?i)(` + saidName + `) +(?:` + saidAt + `) +` + domain + saidDot + saidEnd)
	mailWord  = regexp.MustCompile(`(?i)\be-?mail\b|\bmail\b|ईमेल|मेल|மின்னஞ்சல்|ஈமெயில்|ইমেইল|ইমেল`)
	// "Reach me at gmail dot com" names no mailbox.
	noMailbox = regexp.MustCompile(`(?i)^(?:me|us|you|them|mail|email|here|is|are|it|this|that|account|login|sign|signup|website|site|in|on|up|look|looking|available|only|found|order|shop|sale|working|work|job)$`)
)

func emailsAloud(t []byte, found func(kind string, start, end int)) {
	dots := bytes.Contains(t, []byte("dot")) || bytes.Contains(t, []byte("Dot")) || bytes.Contains(t, []byte("DOT"))
	for _, w := range []string{"डॉट", "डाट", "டாட்", "ডট", "(at)", "[at]", "@"} {
		dots = dots || bytes.Contains(t, []byte(w))
	}
	if !dots {
		return
	}
	for _, re := range []*regexp.Regexp{knownMail, sureMail, otherMail} {
		if re == otherMail && !mailWord.Match(t) {
			continue
		}
		for _, m := range re.FindAllSubmatchIndex(t, -1) {
			if !noMailbox.Match(t[m[2]:m[3]]) {
				found("EMAIL", m[0], m[1])
			}
		}
	}
}
