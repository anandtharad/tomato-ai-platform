package cache

import (
	"regexp"
	"strings"
)

// Some questions have an answer that belongs to one person or one moment: "where is my
// order", "has my refund been processed", "what is my balance". Another caller of the same
// team may ask the very same words and be owed another answer. They are left out before
// anything is looked up, so no model can overrule it.
//
// This is not a list of such questions. It asks what a question is about, and how it asks:
//
//	a thing that changes (order, refund, payment, balance…)
//	+ somebody's own, or one that is named (my, our, OD-77341)
//	+ asked for its state (where, when, has it, status, why is it late), not for how things work
//
// "How do I cancel my order?" and "What is your refund policy?" ask how things work.

func set(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}

var (
	things = set(`order orders refund refunds payment payments delivery deliveries parcel package shipment courier rider driver food meal item items booking bookings reservation ticket complaint claim request application
transfer transfers transaction transactions deposit withdrawal cash money cashback salary paycheck card cards account accounts wallet balance points rewards miles credit subscription membership plan bill invoice statement loan coupon voucher
flight luggage baggage appointment application pin passcode top-up topup top
ऑर्डर आर्डर रिफंड रिफ़ंड पेमेंट भुगतान डिलीवरी पार्सल पैकेज राइडर खाना सामान बुकिंग टिकट शिकायत पैसा पैसे रकम खाता खाते अकाउंट कार्ड बैलेंस वॉलेट कैशबैक पॉइंट्स बिल कूपन
khana saman samaan paisa paise shikayat khata refund`)
	owners = set(`my mine our ours i i've i'm we we've me us मेरा मेरी मेरे मुझे मुझको हमारा हमारी हमारे हमें मैंने mera meri mere mujhe mujhko maine mainey hamara hamari hamare humein`)
	states = set(`where where's status track tracking when arrived arrive arrives arriving delivered dispatched shipped processed approved confirmed pending received receive reached stuck late delayed missing lost showing shown show
went gone through still yet already ago yesterday today charged deducted debited credited declined failed cancelled canceled reverted reversed expired blocked happened wrong
कहां कहाँ कब स्टेटस पहुंचा पहुंची पहुँचा मिला मिली आया आई आए आएगा आएगी हुआ हुई गया गई अटका लेट अभी अब तक क्यों कटा कट
kahan kahaan kab kidhar status pahuncha pahunchi pahuncha mila mili aaya aayi aayega aayegi hua hui gaya gayi atka late abhi kyun kyu kata kat`)
	// What one has: asked for, it is a figure of one's own.
	holdings = set(`balance points rewards miles credit credits limit spending spend spent bill statement salary cashback transactions transaction address number plan बैलेंस पॉइंट्स बिल balance`)
	asking   = set(`what what's how show tell check see view give much many कितना कितनी कितने बताओ बताइए दिखाओ क्या kitna kitni kitne batao dikhao kya`)

	// What people put in front of a question. It says nothing about the question.
	polite = regexp.MustCompile(`(?i)^\W*(?:(?:hi|hello|hey|please|kindly|ok|so|sir|and|but|also)\b\W*|(?:can|could|would|will) you (?:please |kindly |just )?(?:tell|check|see|find out|look up|look|confirm|show|give|update|let)(?: me| us)?(?: know)?(?: if| whether| on| into)?\b\W*|(?:can|could|may) (?:i|we) (?:please )?(?:know|check|see|ask)(?: if| whether)?\b\W*|(?:i|we)(?:'d| would)? (?:want|need|like) to (?:know|check|see|ask)(?: if| whether)?\b\W*|do you know(?: if| whether)?\b\W*|(?:please )?(?:tell|let) me(?: know)?(?: if| whether)?\b\W*)+`)
	// How a question about the way things work begins, in English and Hindi.
	general      = regexp.MustCompile(`(?i)^\W*(?:how (?:do|can|could|should|would|to|does|long does|long do|much does|much do you|many days)|what (?:happens|if|should|do i do|do i need|are the|is the (?:process|procedure|policy|best|difference|fee|charge|minimum|maximum)|is your|are your|kind|type)|where (?:can|do|should|could) (?:i|we)|can (?:i|you|we)|could (?:i|you)|will i|is it possible|is there (?:a|any)|are there|do (?:you|i need)|does|may i|i (?:want|would like|need) to|help me)\b`)
	generalHindi = regexp.MustCompile(`(?i)\b(?:kaise|kese|tarika|niti|policy)\b|कैसे|तरीका|नीति|पॉलिसी|नियम`)
	// Asked for a fact about oneself, whatever it is about: "was my leave approved", "do I
	// have a limit", "what did I ask you". Why and how are left out: they ask for reasons.
	oneself = regexp.MustCompile(`(?i)^\W*(?:(?:is|are|was|were|has|have|did|does|when(?:'s| is| are| was| will| did| does| do)|where(?:'s| is| are| was| did)|what(?:'s| is| was| are| were))\b[^?!.]{0,60}\b(?:my|our)\b|(?:did|have|am|was) i\b|do i (?:have|owe|still)\b|will i (?:get|receive|be paid)\b|when (?:do|did|will|is the next time) i\b|what (?:did|have) i\b|how (?:much|many)\b[^?!.]{0,40}\b(?:did|have) i\b)`)
	// "What is the best way to clean my oven" is about ovens.
	advisory = regexp.MustCompile(`(?i)\b(?:best|better|good|normal|safe|healthy|possible|necessary|legal|okay|ok|worth|difference|meaning|way|ways|should|could|can i|steps|tips)\b`)
	// One thing in particular: by its number, or as "the order" that somebody asks after.
	reference = regexp.MustCompile(`\b[A-Z]{2,}-?\d{3,}\b|#\s?\d{3,}|(?i:\b(?:order|booking|ticket|refund|transaction|invoice|complaint)\s+(?:id|no|number)?\W{0,3}\d{3,})`)
	askedFor  = regexp.MustCompile(`(?i)\b(?:where(?:'s| is| are)|when(?:'s| is| will| did)|has|have|did|status of|track|what happened to)\s+(?:the|this|that)\s+(?:\w+\s+)?(?:order|refund|payment|delivery|parcel|package|shipment|rider|driver|food|booking|ticket|complaint|transfer|money|amount)\b`)
	itsState  = regexp.MustCompile(`(?i)\b(?:has|have|hasn't|haven't|did|didn't|was|wasn't|is|isn't|are|aren't|will|won't)\b[^.?!]{0,40}\b(?:my|our)\b|\b(?:my|our)\b[^.?!]{0,60}\b(?:has|have|hasn't|haven't|is|isn't|was|wasn't|did|didn't|does not|doesn't|never|not)\b`)
	// "refund kab aayega" and "ऑर्डर कहाँ है" leave out whose it is.
	hindiState = regexp.MustCompile(`(?i)(?:कहां|कहाँ|कब|स्टेटस|\b(?:kahan|kahaan|kidhar|kab|status)\b).*(?:है|आएगा|आएगी|मिलेगा|मिलेगी|आया|आई|\b(?:hai|aayega|aayegi|aaega|ayega|milega|milegi|aaya|aayi|pahunchega)\b)`)
	habit      = regexp.MustCompile(`(?i)(?:ता|ते|ती) (?:है|हैं)|\b\w+t[aei] ha(?:i|in)\b`)
)

// Personal says why the answer belongs to one person or moment, or returns "".
func Personal(text string) string {
	if len(text) > 4*maxChars { // a document, not a question
		return ""
	}
	text = polite.ReplaceAllString(text, "")
	ws := words(text)
	var thing, owner, state, holding, ask bool
	for _, w := range ws {
		thing = thing || things[w]
		owner = owner || owners[w]
		state = state || states[w]
		holding = holding || holdings[w]
		ask = ask || asking[w]
	}
	if oneself.MatchString(text) && !advisory.MatchString(text) {
		return "personal"
	}
	if !thing && !holding {
		return ""
	}
	works := general.MatchString(text) || generalHindi.MatchString(text)
	switch {
	case reference.MatchString(text) && !works:
		return "personal"
	case works:
		return ""
	case thing && owner && (state || itsState.MatchString(text)):
		return "personal"
	case holding && ask && (owner || timely.MatchString(text)):
		return "personal"
	case thing && (askedFor.MatchString(text) || len(ws) <= 8 && hindiState.MatchString(text) && !habit.MatchString(text)):
		return "personal"
	}
	return ""
}
