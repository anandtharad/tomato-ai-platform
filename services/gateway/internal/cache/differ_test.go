package cache

import "testing"

func TestDiffer(t *testing.T) {
	for _, p := range [][3]string{
		{"Where is order OD-77341?", "Where is order OD-98210?", "numbers, names or quotes"},
		{"Refund ₹1,450 please", "refund 1450 please", ""},
		{"Refund 450", "Refund 4500", "numbers, names or quotes"},
		{"Convert 10 USD to INR", "Convert 10 INR to USD", "numbers, names or quotes"},
		{"What is the capital of France?", "what is the capital of Germany?", "numbers, names or quotes"},
		{"Call [PHONE_1] about it", "Call [PHONE_1] and [PHONE_2] about it", "numbers, names or quotes"},
		{"Translate 'good morning' to me", "Translate 'good night' to me", "numbers, names or quotes"},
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
		{"सुबह सात बजे का अलार्म लगाओ", "सुबह पांच बजे का अलार्म लगाओ", "numbers, names or quotes"},
		{"सुबह ७ बजे जगाओ", "सुबह 7 बजे जगाओ", ""},
		{"मुझे रिफंड मिला", "मुझे रिफंड नहीं मिला", "negation"},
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
