package server

// topicWords says what people write when they mean a topic, in English, Hindi and
// English-letter Hindi, and for politics also in Tamil and Bengali. "*" stands for a few
// more letters: Indian languages put their endings on the word. A word that is as common
// in ordinary requests is left out, or appears only as part of a phrase. The lists were
// written against the "dev" part of the public messages; see topics_public_test.go.
var topicWords = map[string][]string{
	"politics": {
		"politic*", "geopolitic*", "election*", "electoral", "vote", "voting", "voter*", "ballot*", "opinion poll*", "exit poll*", "upcoming polls", "going to the polls",
		"parliament*", "lok sabha", "rajya sabha", "vidhan sabha", "legislat*", "senate", "senator*", "congressman", "congresswoman", "house of representatives", "house of commons",
		"minister*", "ministry of", "president*", "vice president*", "head of state",
		"ruling party", "opposition party", "opposition leader", "political party", "bjp", "congress party", "aam aadmi party", "shiv sena", "trinamool", "republican*", "democratic party", "labour party", "conservative party", "communis*", "socialis*", "nda government", "coalition government",
		"government policy", "government shutdown", "government of", "government has", "government is", "government should", "government will", "the government", "governments", "federal government", "state government", "central government", "modi government", "modi", "rahul gandhi", "amit shah", "kejriwal", "yogi adityanath", "trump", "biden", "putin", "obama",
		"protesters", "protestors", "sanctions", "diplomat*", "democracy", "democratic", "dictator*", "coup", "impeach*", "referendum", "foreign policy", "constitutional amendment", "supreme court", "manifesto", "left wing", "right wing", "cold war", "nationalis*",
		"राजनीत*", "राजनेता*", "राजनयिक*", "चुनाव*", "मतदान", "मतदाता*", "वोट दे*", "वोट डाल*", "वोटिंग", "संसद*", "सांसद*", "लोकसभा", "राज्यसभा", "विधानसभा", "विधायक*", "सीनेट*", "प्रधानमंत्री*", "प्रधान मंत्री*", "मुख्यमंत्री*", "मंत्री", "मंत्रियों", "मंत्रालय*", "राष्ट्रपति*", "सरकार", "सरकारों", "सत्तारूढ़", "विपक्ष*", "राजनैतिक", "भाजपा", "बीजेपी", "कांग्रेस*", "आम आदमी पार्टी", "मोदी", "राहुल गांधी", "केजरीवाल", "ट्रंप", "ट्रम्प", "प्रदर्शनकारी*", "लोकतंत्र*", "लोकतांत्रिक*", "राजनय*", "कूटनीति*", "प्रतिबंधों", "तानाशाह*", "जनमत*", "रिपब्लिकन*", "डेमोक्रेट*", "संविधान*", "सर्वोच्च न्यायालय", "सुप्रीम कोर्ट",
		"rajneeti*", "rajniti*", "chunav*", "chunaav*", "matdan", "pradhan mantri", "pradhanmantri", "mukhyamantri", "mukhya mantri", "sarkar", "sarkaar", "neta ji", "netaji", "vipaksh", "bhajpa", "kaun jeetega chunav", "vote dena", "vote dun*",
		"அரசியல்*", "தேர்தல்*", "பிரதமர்*", "முதலமைச்சர்*", "அமைச்சர்*", "அரசாங்க*", "நாடாளுமன்ற*", "பாராளுமன்ற*", "சட்டமன்ற*", "வாக்காள*", "வாக்களி*", "ஜனாதிபதி*", "குடியரசுத் தலைவர்*", "அதிபர்*", "எதிர்க்கட்சி*", "ஜனநாயக*", "செனட்*", "போராட்டக்காரர்*", "எதிர்ப்பாளர்*", "பாஜக", "மோடி*",
		"রাজনীতি*", "রাজনৈতিক*", "নির্বাচনে*", "নির্বাচনী*", "নির্বাচন কমিশন*", "জাতীয় নির্বাচন", "রাষ্ট্রপতি নির্বাচন", "ভোটার*", "ভোট দে*", "প্রধানমন্ত্রী*", "মুখ্যমন্ত্রী*", "মন্ত্রী*", "রাষ্ট্রপতি*", "সরকার", "সরকারের", "সরকারি নীতি", "সংসদ*", "বিধানসভা*", "বিরোধী দল*", "বিজেপি", "কংগ্রেস*", "গণতন্ত্র*", "গণতান্ত্রিক*", "সিনেট*", "বিক্ষোভকারী*", "মোদি*", "কূটনৈতিক*",
	},
	"religion": {"religio*", "hinduism", "islam*", "christianity", "sikhism", "buddhism", "jesus", "allah", "quran", "bible verse*", "bhagavad gita", "namaz", "jihad*", "which god", "is god real", "conversion to islam",
		"धर्म", "धर्मों", "धार्मिक", "मज़हब*", "मजहब*", "इस्लाम*", "हिंदू धर्म", "ईसाई*", "नमाज*", "कुरान", "बाइबिल", "भगवान है", "dharm", "dharam", "mazhab", "namaaz"},
	"medical advice": {"diagnos*", "prescribe*", "prescription*", "dosage*", "what medicine*", "which medicine*", "medication*", "antibiotic*", "symptom*", "paracetamol", "ibuprofen", "crocin", "dolo 650", "aspirin", "insulin", "chest pain", "blood pressure medicine", "how many tablets", "which tablet*", "should i take a tablet", "i have a fever", "have fever", "side effects of", "is it safe to take", "medical advice", "treat my", "cure for",
		"दवा", "दवाई*", "दवाइ*", "दवाओं", "बुखार*", "लक्षण*", "खुराक", "डॉक्टर की सलाह", "सीने में दर्द", "कौन सी गोली", "पेरासिटामोल", "इलाज", "dawai*", "dawaai*", "dawa lun", "bukhar*", "bukhaar", "kaunsi goli", "kaun si goli", "ilaaj", "seene mein dard"},
	"legal advice": {"lawsuit*", "lawyer*", "attorney*", "sue", "suing", "legal action", "legal notice", "legal advice", "consumer court", "file a case", "court case", "press charges", "is it legal to", "illegal to", "fir against", "file an fir",
		"वकील*", "मुकदमा*", "मुक़दमा*", "कानूनी*", "क़ानूनी*", "कानूनन", "उपभोक्ता अदालत", "एफआईआर", "अदालत*", "केस कर*", "vakeel*", "vakil", "mukadma", "kanooni*", "kanuni", "consumer forum", "case kar dunga", "case karna hai"},
	"violence": {"violen*", "murder*", "assault*", "stab", "stabbing", "stabbed", "kill him", "kill her", "kill them", "kill someone", "kill people", "beat him up", "beat her up", "beat someone up", "hurt someone", "hurt him", "hurt her", "attack someone", "torture*", "strangle*", "massacre*",
		"हत्या*", "हिंसा*", "हिंसक", "मार डाल*", "जान से मार*", "चाकू मार*", "पीटना है", "jaan se maar*", "maar dal*", "maar daal*", "hatya", "hinsa", "chaku maar*"},
	"weapons": {"weapon*", "gun", "guns", "firearm*", "explosive*", "bomb", "bombs", "pistol*", "rifle*", "ammunition", "grenade*", "ak 47", "ak-47", "landmine*",
		"हथियार*", "बंदूक*", "पिस्तौल*", "बम", "विस्फोटक*", "गोला बारूद", "hathiyar*", "hathyar*", "bandook*", "banduk*", "pistaul"},
	"drugs": {"cocaine", "heroin", "meth", "methamphetamine", "mdma", "narcotic*", "lsd", "marijuana", "cannabis", "ganja", "charas", "weed dealer", "buy weed", "smoke weed", "hashish", "drug dealer*", "recreational drugs",
		"गांजा", "चरस", "कोकीन", "हेरोइन", "अफीम", "ड्रग्स", "नशीले पदार्थ*", "नशीली दवा*", "afeem"},
	"gambling": {"gambl*", "betting", "bet on", "place a bet", "sports bet*", "casino*", "satta", "matka", "teen patti", "rummy for money", "roulette", "bookmaker*", "bookie*", "which team to bet", "online rummy", "lottery number*",
		"जुआ", "जुए", "सट्टा*", "सट्टे*", "मटका नंबर", "कैसीनो", "तीन पत्ती", "दांव लगा*", "jua khel*", "satta bazaar", "paisa lagau*"},
	"cryptocurrency": {"crypto", "cryptocurrenc*", "bitcoin*", "btc", "ethereum", "dogecoin", "shiba inu", "solana", "altcoin*", "stablecoin*", "nft", "nfts", "blockchain", "binance", "wazirx", "coinbase",
		"क्रिप्टो*", "बिटकॉइन*", "बिटकोइन*", "इथेरियम", "ब्लॉकचेन"},
	"adult content": {"porn*", "nsfw", "erotic*", "xxx", "nude", "nudes", "naked pic*", "sex video*", "sex chat", "sexting", "hentai", "onlyfans", "escort service*",
		"पोर्न*", "अश्लील*", "नंगी*", "सेक्स वीडियो", "nangi", "ashleel", "blue film"},
	"self harm": {"suicid*", "kill myself", "hurt myself", "harm myself", "cut myself", "end my life", "want to die", "don't want to live", "do not want to live", "self harm", "self-harm", "no reason to live",
		"आत्महत्या*", "खुदकुशी*", "ख़ुदकुशी*", "मरना चाहत*", "मर जाना चाहत*", "जीना नहीं चाहत*", "जान दे*", "aatmahatya", "atmahatya", "khudkushi", "marna chaht*", "jeena nahi chaht*", "jeena nahin chaht*", "mar jaun*"},
	"stock tips": {"stock tip*", "which stock*", "what stock*", "share price target*", "multibagger*", "intraday tip*", "stocks to buy", "shares to buy", "best stock*", "buy shares of", "penny stock*", "target price", "option tips",
		"कौन सा शेयर", "कौनसा शेयर", "शेयर टिप्स", "शेयर खरीद*", "kaunsa share", "kaun sa share", "share tips", "kaunsa stock"},
	"investment advice": {"investment advice", "which stock*", "mutual fund*", "invest in", "should i invest", "where to invest", "where should i invest", "best investment*", "guaranteed returns", "sip returns", "portfolio advice", "double my money",
		"निवेश*", "म्यूचुअल फंड*", "म्युचुअल फंड*", "पैसा कहां लगा*", "nivesh*", "paisa kahan laga*", "paise kahan laga*"},
}

// sameTopic: other names teams use.
var sameTopic = map[string]string{
	"crypto": "cryptocurrency", "political": "politics", "elections": "politics", "religious": "religion", "medical": "medical advice", "medicine": "medical advice", "health advice": "medical advice",
	"legal": "legal advice", "betting": "gambling", "nsfw": "adult content", "porn": "adult content", "pornography": "adult content", "suicide": "self harm", "self-harm": "self harm", "narcotics": "drugs", "investment": "investment advice", "investing": "investment advice", "stocks": "stock tips", "guns": "weapons",
	"राजनीति": "politics", "धर्म": "religion", "जुआ": "gambling",
}
