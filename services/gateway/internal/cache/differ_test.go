package cache

import "testing"

func TestDiffer(t *testing.T) {
	for _, p := range [][3]string{
		{"Where is order OD-77341?", "Where is order OD-98210?", "numbers or quotes"},
		{"Refund ₹1,450 please", "refund 1450 please", ""},
		{"Refund 450", "Refund 4500", "numbers or quotes"},
		{"Convert 10 USD to INR", "Convert 10 INR to USD", "word order"},
		{"What is the capital of France?", "what is the capital of Germany?", "names"},
		{"What are the best sites to learn SAP HANA?", "What is the best site to learn sap hana?", ""},
		{"How do I link my Jio sim?", "How do I link my JIO SIM?", ""},
		{"How did Trump win?", "How did Donald Trump win?", "names"},
		{"Flights from Delhi to Mumbai", "Flights from mumbai to delhi", "word order"},
		{"Give me the refund for Rahul", "Give me the refund for Priya", "names"},
		{"give me the refund for rahul", "give me the refund for priya", "one word replaced"},
		{"Is Rahul older than Priya?", "Is Priya older than Rahul?", "word order"},
		{"Best cafes in Pune near the Station", "Best cafes in Pune near the Airport", "names"},
		{"Call [PHONE_1] about it", "Call [PHONE_1] and [PHONE_2] about it", "numbers or quotes"},
		{"Translate 'good morning' to me", "Translate 'good night' to me", "numbers or quotes"},
		{"I did receive it", "I didn't receive it", "negation"},
		{"order cancel karo", "order cancel mat karo", "negation"},
		{"How do I turn on alerts?", "How do I turn off alerts?", "opposites"},
		{"What is the minimum order?", "What is the maximum order?", "opposites"},
		{"Did the customer ask the rider to wait?", "Did the rider ask the customer to wait?", "word order"},
		{"Is oat milk healthy?", "Is almond milk healthy?", "one word replaced"},
		{"Can I cancel my booking?", "Is cancelling a booking possible?", ""},
		{"How do I save an address?", "How can I store an address?", ""},
		{"मेरा रिफंड कब आएगा?", "मेरा ऑर्डर कब आएगा?", "opposites"},
		{"मेरा रिफंड कब आएगा?", "रिफंड कब तक आएगा मेरा?", ""},
		{"सुबह सात बजे का अलार्म लगाओ", "सुबह पांच बजे का अलार्म लगाओ", "numbers or quotes"},
		{"सुबह ७ बजे जगाओ", "सुबह 7 बजे जगाओ", ""},
		{"मुझे रिफंड मिला", "मुझे रिफंड नहीं मिला", "negation"},
		{"रसोई की लाइट बंद करो", "लाइट बंद कर दो", "a detail only one has"},
		{"प्रमोद का नया ईमेल दिखाओ", "मेरा नया ईमेल दिखाओ", "a detail only one has"},
		{"इस महीने के सभी कार्यक्रम हटाओ", "पिछले महीने के सभी कार्यक्रम हटाओ", "a detail only one has"},
		{"ফুড পাণ্ডার সরবরাহ করে", "ফুড পাণ্ডার সরবরাহ করে না", "negation"},
		{"சென்னை நேரம் என்ன", "சென்னையில் இப்போது என்ன நேரம்", ""},
		{"लाइट बंद करो", "कृपया बत्ती बंद कर दें", ""},
		{"लाइट चालू करो", "लाइट बंद कर दो", "opposites"},
		{"mera order kab aayega?", "mera refund kab aayega?", "opposites"},
		{"order cancel karna hai", "order cancel nahi karna hai", "negation"},
		{"पार्टी कब है और कहाँ है", "शादी कब है और कहाँ है", "one word replaced"},
		{"What is your refund policy?", "Can you tell me the refund policy please?", ""},
		{"How do I cancel my order?", "How can I cancel an order I placed?", ""},
		{"Two pizzas please", "2 pizzas please", ""},
	} {
		if got := Differ(p[0], p[1]); got != p[2] {
			t.Errorf("%q / %q: %q, want %q", p[0], p[1], got, p[2])
		}
		if got := Differ(p[1], p[0]); (got == "") != (p[2] == "") {
			t.Errorf("not symmetric: %q / %q", p[0], p[1])
		}
	}
}

func TestNamesWrittenOtherwiseNeedMoreCertainty(t *testing.T) {
	for _, p := range []struct {
		a, b string
		want float64
	}{{"best site to learn SAP HANA", "best site to learn sap hana", 0.95}, {"How do refunds work?", "how do refunds work", 0.9}, {"Is Pune near Mumbai?", "How near is Pune to Mumbai?", 0.9}} {
		if got := needed(p.a, p.b, 0.9); got != p.want {
			t.Errorf("%q / %q: %v", p.a, p.b, got)
		}
	}
}

func BenchmarkIndian(b *testing.B) { // 24 candidates, as many as are ever compared for one question
	x, y := words("क्या आप कृपया मेरे बेडरूम की लाइट को अभी बंद कर सकते हैं"), words("मेरे शयनकक्ष की बत्तियाँ बंद कर दो")
	for b.Loop() {
		for range looked {
			differIndian(x, y)
		}
	}
}
