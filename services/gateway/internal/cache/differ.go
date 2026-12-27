package cache

import (
	_ "embed"
	"encoding/json"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Two questions can be nearly identical to a language model and still need
// different answers. Differ spots the ways that happens which plain text can
// show, and names the first one, or returns "".
func Differ(a, b string) string {
	if !slices.Equal(marks(a), marks(b)) {
		return "numbers or quotes"
	}
	if why := differNames(a, b); why != "" {
		return why
	}
	if indian(a) || indian(b) {
		return differIndian(words(a), words(b))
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

// differIndian is differ for Indian languages. Their words change form and order
// freely without changing the question, so those two rules would mostly refuse
// good matches.
func differIndian(x, y []string) string {
	if (negations(x) > 0) != (negations(y) > 0) {
		return "negation"
	}
	if opposed(x, y) {
		return "opposites"
	}
	a, b := forms(x), forms(y)
	if replacedIndian(a, b) {
		return "one word replaced"
	}
	if detail(a, b) || detail(b, a) {
		return "a detail only one has"
	}
	return ""
}

// Words that carry no detail, learned from the requests people make in each language:
// they turn up in requests of every kind, seldom inside a time, place or name, and do not
// point to one kind of request, as "on" and "off" do. Made by testdata/languages.py.
//
//go:embed unimportant.json
var unimportantJSON []byte

var unimportant = func() map[string]bool {
	var lists map[string]string
	if err := json.Unmarshal(unimportantJSON, &lists); err != nil {
		panic(err)
	}
	out := map[string]bool{}
	for _, l := range lists {
		for _, w := range strings.Fields(l) {
			out[w] = true
		}
	}
	return out
}()

// form is a word in the shapes it is compared in, worked out once.
type form struct {
	word, root string
	letters    []rune
	polite     bool // it is one of a few words that never matter, or a number, which has been compared already
	minor      bool // that, or a word learned to carry no detail
	group      int  // of words with one meaning; -1 for none
}

func forms(ws []string) []form {
	out := make([]form, len(ws))
	for i, w := range ws {
		r := root(w)
		g, ok := alike[r]
		if !ok {
			g = -1
		}
		p := small[w] || filler[w] || numword[w] != "" || numeric.MatchString(digits(w))
		out[i] = form{w, r, []rune(w), p, p || unimportant[w] || hinglish[w], g}
	}
	return out
}

// detail reports a word of a that means something and has no counterpart in b, as
// "kitchen" in "turn off the light in the kitchen". In a language nobody has made a list
// for, every word is a detail, so only the order and endings may differ.
func detail(a, b []form) bool {
	return slices.ContainsFunc(a, func(x form) bool {
		return !x.minor && !slices.ContainsFunc(b, func(y form) bool { return x.is(y) })
	})
}

// is: endings change freely in these languages, so words count as one if they begin alike.
func (x form) is(y form) bool {
	if x.root == y.root || x.group >= 0 && x.group == y.group {
		return true
	}
	n := 0
	for n < min(len(x.letters), len(y.letters)) && x.letters[n] == y.letters[n] {
		n++
	}
	return n >= 3 && 10*n >= 6*max(len(x.letters), len(y.letters))
}

// replacedIndian is replaced for Indian languages: every meaningful word is the
// same but one on each side. Endings are ignored, and so is politeness.
func replacedIndian(a, b []form) bool {
	alone := func(from, in []form) (out []form) {
		for _, x := range from {
			same := func(y form) bool { return x.root == y.root }
			if !x.polite && !slices.ContainsFunc(in, same) && !slices.ContainsFunc(out, same) {
				out = append(out, x)
			}
		}
		return out
	}
	x, y := alone(a, b), alone(b, a)
	return len(x) == 1 && len(y) == 1 && (x[0].group < 0 || x[0].group != y[0].group)
}

// root drops the vowel signs and nasal marks a Devanagari word ends in, which is
// where gender, number and politeness show: करो, करें and करना share a root.
func root(w string) string {
	w = strings.ReplaceAll(w, "\u093c", "") // the dot under some borrowed letters is often left out
	for {
		t := w
		for _, end := range []string{"ना", "ने", "नी", "ता", "ते", "ती", "इए", "एं", "एँ", "ओं", "यों", "ओ", "ए", "यी", "या", "ये"} {
			if u, ok := strings.CutSuffix(t, end); ok && utf8.RuneCountInString(u) >= 2 {
				t = u
				break
			}
		}
		for t != "" {
			last, size := utf8.DecodeLastRuneInString(t)
			if !unicode.Is(unicode.M, last) || utf8.RuneCountInString(t) <= 2 {
				break
			}
			t = t[:len(t)-size]
		}
		if t == w {
			return w
		}
		w = t
	}
}

var small = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`का की के को से में पर ने है हैं हूं हूँ हो था थी थे और या भी ही तो कि जो यह ये वह वो इस उस इसे उसे एक मुझे मुझको मेरा मेरी मेरे मैं हम हमें हमारा हमारे आप आपका आपके तुम कृपया प्लीज ज़रा जरा क्या कोई कुछ अब अभी रहा रही रहे गया गई गए दिया दी दिए
दो दें दे देना दीजिए करो करें कर करना करिए कीजिए सकता सकते सकती चाहिए चाहता चाहती होगा होगी होंगे हुआ हुई हुए लिए ओली सिरी ओके गूगल अलेक्सा हेलो नमस्ते बताओ बताएं बताइए बता दिखाओ दिखाएं तक पास प्राप्त तुम्हारी तुम्हारे तुम्हारा तुम्हें कैसा कैसी जांचें जाँचें निर्धारित हैलो सुनाओ सुनाएं
ka ki ke ko se mein me par ne hai hain hoon ho tha thi the aur ya bhi hi to toh ki jo yeh ye woh wo is us ek mujhe mujhko mera meri mere main hum aap aapka tum please plz zara kya koi kuch ab abhi raha rahi rahe gaya gayi diya do de dena karo karein kare kar karna kijiye sakta sakte chahiye hoga hogi hua hui liye batao bataye bata dikhao tak paas sunao kaisa kaisi`) {
		out[w] = true
	}
	return out
}()

// alike: Hindi words that may stand in for one another.
var alike = func() map[string]int {
	out := map[string]int{}
	for i, g := range strings.Split(`बत्ती बत्तियाँ बत्तियां लाइट लाइट्स रोशनी लाइटें|गाना गाने संगीत म्यूजिक म्यूज़िक|मीटिंग बैठक|खबर ख़बर खबरें समाचार न्यूज़ न्यूज|शयनकक्ष बेडरूम|रसोई रसोईघर किचन kitchen|स्नानघर बाथरूम|आवाज़ आवाज वॉल्यूम volume|सूची सूचियाँ सूचियां लिस्ट list|चलाओ बजाओ चलाएं बजाएं खेलें खेलो शुरू चालू सुनना ऑन प्ले play|खरीदो खरीदना खरीदें बुक आरक्षित book reserve|भेजो बुलाओ मंगाओ|शेयर स्टॉक|चलो शुरू|समय टाइम वक्त वक़्त|तारीख दिनांक|ईमेल मेल|कार्यक्रम इवेंट ईवेंट आयोजन event|नया नए नई नवीनतम ताजा ताज़ा हालिया latest new|उत्तर जवाब reply|ट्रेन रेलगाड़ी रेल train|एपिसोड प्रकरण episode|रेडियो radio|टैक्सी taxi cab|हटाओ रद्द डिलीट मिटाओ|
खाना भोजन|पैसा पैसे रकम|वापस रिटर्न|मदद सहायता|पता एड्रेस|फ़ोन फोन मोबाइल|बदलो बदलें चेंज अपडेट|देर लेट देरी|जल्दी शीघ्र|कब कितने|सेट लगाओ बनाओ जोड़ो जोड़ें|आएगा मिलेगा पहुंचेगा|aayega milega|khana order|paisa paise refund|तेज ऊँचा ऊंचा`, "|") {
		for _, w := range strings.Fields(g) {
			if _, dup := out[root(w)]; !dup {
				out[root(w)] = i
			}
		}
	}
	return out
}()

// fingerprint is equal for two questions only if their marks are, so most
// lookalikes are told apart by comparing one number.
func fingerprint(s string) uint64 {
	h := fnv.New64a()
	for _, m := range marks(s) {
		_, _ = h.Write([]byte(m + "\x00"))
	}
	return h.Sum64()
}

// indian reports whether a question is in an Indian language, in its own script
// or typed in English letters. Such questions are compared by the multilingual
// model, and English ones by the English one.
func indian(s string) bool {
	if nonLatin(s) {
		return true
	}
	n := 0
	for _, w := range words(s) {
		if hinglish[w] {
			n++
		}
	}
	return n >= 2 || n == 1 && len(words(s)) <= 3
}

var hinglish = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`hai hain hoon kya kyu kyun kyon kab kahan kahaan kaise kaisa kaun kitna kitne kitni mera meri mere mujhe mujhko hum humein aap aapka tum nahi nahin nai mat karo karna karein kare kar karu karun ka ki ke ko se mein par aur
raha rahi rahe gaya gayi gaye diya diye liya tha thi the hoga hogi milega milegi aayega aayegi aaya aayi chahiye batao bataye bataiye dikhao wala wali abhi aaj kal bhi toh yeh woh iska uska paisa paise khana accha theek jaldi wapas band chalu lagao hatao bhejo sakta sakte sakti hua hui`) {
		out[w] = true
	}
	for _, w := range []string{"the", "par", "se", "band", "kar", "ka", "ko"} { // also English, or too short to be sure
		delete(out, w)
	}
	return out
}()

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
	word    = regexp.MustCompile(`[\pL\pM\pN'’]+`)
	token   = regexp.MustCompile(`\[[A-Z]+_\d+\]|[\pL\pN][\pL\pM\pN'’._/:,-]*`)
	numword = map[string]string{"one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10",
		"first": "1", "second": "2", "third": "3", "half": "0.5", "double": "2x", "hundred": "100", "thousand": "1000", "lakh": "100000", "crore": "10000000"}
)

// Number words in Hindi, in both scripts. "ek" is left out: it is also "a".
func init() {
	for n, group := range strings.Split(`दो do|तीन teen|चार char chaar|पांच पाँच paanch panch|छह छः छे chhah chheh|सात saat|आठ aath|नौ nau|दस das|ग्यारह gyarah|बारह barah baarah|पंद्रह पन्द्रह pandrah|बीस bees|पच्चीस pachees|तीस tees|चालीस chalis chaalis|पचास pachas pachaas|साठ saath60|सौ sau|हज़ार हजार hazaar hazar|लाख|करोड़ karod|आधा आधे aadha aadhe|डेढ़ dedh`, "|") {
		value := []string{"2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "15", "20", "25", "30", "40", "50", "60", "100", "1000", "100000", "10000000", "0.5", "1.5"}[n]
		for _, w := range strings.Fields(group) {
			numword[w] = value
		}
	}
	delete(numword, "do") // "do" is also "give" and, in English, "do"
}

// digits turns any script's digits into 0 to 9.
func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if r > 127 && unicode.IsDigit(r) {
			for zero := r; ; zero-- { // every script's digits run from its zero
				if !unicode.IsDigit(zero-1) || r-zero == 9 {
					return '0' + r - zero
				}
			}
		}
		return r
	}, s)
}

// marks lists, in order, everything that points at one particular thing and can be
// written in only one way: numbers, codes, placeholders, quotations.
func marks(s string) []string {
	out, _ := pointers(s)
	return out
}

// differNames compares the names in two questions. People write "SAP HANA" and "sap hana",
// so a capital letter says that a word is a name, and the other question must have the
// same word, however it writes it, and in the same order.
func differNames(a, b string) string {
	_, x := pointers(a)
	_, y := pointers(b)
	if len(x) == 0 && len(y) == 0 {
		return ""
	}
	p, q := words(a), words(b)
	for i := range p {
		p[i] = stem(p[i])
	}
	for i := range q {
		q[i] = stem(q[i])
	}
	named := map[string]bool{}
	for _, side := range []struct{ names, other []string }{{x, q}, {y, p}} {
		for _, n := range side.names {
			for _, w := range words(n) { // "Coca-Cola" is two words
				if w = stem(w); !slices.Contains(side.other, w) {
					return "names"
				}
				named[w] = true
			}
		}
	}
	order := func(ws []string) (out []string) {
		for _, w := range ws {
			if named[w] && !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
		return out
	}
	if !slices.Equal(order(p), order(q)) {
		return "word order"
	}
	return ""
}

// needed is how sure one must be that two questions are the same. A name that one of them
// writes with a capital and the other without is a weaker sign than the same word twice,
// so half the doubt is allowed: 95% where a team asks for 90%.
func needed(a, b string, sure float64) float64 {
	_, x := pointers(a)
	_, y := pointers(b)
	if slices.Equal(x, y) {
		return sure
	}
	return 1 - (1-sure)/2
}

// pointers separates what must match to the letter from the names, which need not.
func pointers(s string) (out, names []string) {
	s = digits(s)
	for _, q := range quoted.FindAllString(s, -1) {
		out = append(out, strings.ToLower(strings.Trim(q, " \n\t\"“”'")))
	}
	all := token.FindAllStringIndex(s, -1)
	for i, loc := range all {
		t := strings.TrimRight(s[loc[0]:loc[1]], ".,:'’-/")
		low := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(t), "'s"), "’s")
		upper := t != low && strings.ToUpper(t) == t && len(t) > 1
		start := i == 0 || strings.ContainsAny(strings.TrimRight(s[:loc[0]], " \n\t\"“'")[max(0, len(strings.TrimRight(s[:loc[0]], " \n\t\"“'"))-1):], ".?!:")
		name := !start && unicode.IsUpper([]rune(t)[0]) && low != "i"
		switch {
		case low == "दो" && i == len(all)-1: // "give" at the end of a request, "two" elsewhere
		case numword[low] != "":
			out = append(out, numword[low])
		case numeric.MatchString(t):
			out = append(out, strings.ReplaceAll(low, ",", ""))
		case upper || name:
			names = append(names, low)
		}
	}
	return out, names
}

func words(s string) []string {
	var out []string
	for _, w := range word.FindAllString(strings.ToLower(s), -1) {
		out = append(out, strings.TrimSuffix(strings.ReplaceAll(w, "’", "'"), "'s"))
	}
	return out
}

var negative = map[string]bool{"not": true, "no": true, "never": true, "without": true, "except": true, "neither": true, "nor": true, "none": true, "cannot": true, "unless": true,
	"mat": true, "nahi": true, "nahin": true, "nai": true, "bina": true, "avoid": true, "stop": true,
	"नहीं": true, "नही": true, "मत": true, "न": true, "ना": true, "बिना": true, "बगैर": true,
	"नाही": true, "नको": true, "নয়": true, "না": true, "নেই": true, "ছাড়া": true, "இல்லை": true, "வேண்டாம்": true, "இல்லாமல்": true, "లేదు": true, "వద్దు": true, "కాదు": true, "లేకుండా": true,
	"ಇಲ್ಲ": true, "ಬೇಡ": true, "ಅಲ್ಲ": true, "ಇಲ್ಲದೆ": true, "ഇല്ല": true, "വേണ്ട": true, "അല്ല": true, "ഇല്ലാതെ": true, "نہیں": true, "نہ": true, "مت": true, "بغیر": true, "નથી": true, "નહીં": true, "ਨਹੀਂ": true, "ନାହିଁ": true}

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
order refund coupon address account password|english hindi tamil telugu marathi bengali kannada gujarati|python java javascript ruby rust|gluten peanuts nuts dairy|cancel repeat change track place|formal informal casual|positive negative|summary translation|kab kaise kahan kyun kaun kitna=kitne=kitni|kholo=chalu=चालू=chaalu=shuru=शुरू=जलाओ=जला=ऑन band=बंद=बन्द=बुझाओ=ऑफ बढ़ाओ=बढ़ाएं=बढ़ाएँ=बढ़ा=badhao कम=घटाओ=घटाएं=kam=ghatao=डिम|कब कैसे कहाँ=कहां क्यों कौन कितना=कितने=कितनी|
लगाओ=लगाएं=लगाएँ=लगा=सेट=जोड़ें=जोड़ो=जोड़=डालो=डालें=बनाओ=lagao=lagaen=set=jodo=jod हटाओ=हटाएं=हटाएँ=हटा=हटाना=रद्द=डिलीट=खाली=निकालो=निकालें=मिटाओ=मिटा=hatao=hataen=hata=radd=delete=cancel|
ज़्यादा=ज्यादा=अधिक=तेज़=तेज=ऊंचा=ऊँचा=zyada=jyada=tez धीमा=धीमी=धीरे=dhima=dhire|पहले=पूर्व=pehle=pahle बाद=पश्चात=baad|आज=aaj कल=kal परसों=parson हफ्ते=हफ़्ते=सप्ताह=hafte=saptah महीने=माह=mahine साल=वर्ष=saal मार्च जनवरी फरवरी अप्रैल मई जून जुलाई अगस्त सितंबर अक्टूबर नवंबर दिसंबर|
सुबह=सवेरे=subah दोपहर=dopahar शाम=shaam=sham रात=raat|सोमवार=somvar मंगलवार=mangalvar बुधवार=budhvar गुरुवार=guruvar शुक्रवार=shukravar शनिवार=shanivar रविवार=इतवार=ravivar|
अच्छा=अच्छी=अच्छे=पसंद=accha=pasand बुरा=बुरी=खराब=ख़राब=नापसंद=bura=kharab|सस्ता=सस्ती=सस्ते=sasta महंगा=महँगा=महंगी=mehnga|गरम=गर्म=garam ठंडा=ठंडी=thanda|नया=नई=नए=naya पुराना=पुरानी=पुराने=purana|खरीद=खरीदना=kharid बेच=बेचना=bech|भेजो=भेजें=भेज=bhejo मिला=मिली=आया=आई|
समर्थन=पक्ष खिलाफ=ख़िलाफ़=विरोध|अधिकतर=अधिकांश प्रत्येक=हर=सभी कुछ|जीत=जीता=जीती हार=हारा=हारी|वर्तमान भविष्य अतीत|उपस्थित=मौजूद अनुपस्थित|लाखों करोड़ों हजारों|संयुक्त अलग|नजदीकी=पास दूर|रिफंड=रिफ़ंड=refund ऑर्डर=आर्डर=order कूपन=coupon पता=address पासवर्ड=password|नाश्ता लंच डिनर`, "|") {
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
