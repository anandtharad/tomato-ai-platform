package cache

import "testing"

func TestWhoseAnswerIsIt(t *testing.T) {
	for _, q := range []string{
		"Where is my order?", "where's my food", "Has my refund been processed?", "What is today's account balance?", "Can you tell me where my order is?", "I want to know if my refund was approved",
		"What's my balance?", "How much did I spend this month?", "Why is my order late?", "What is the reason my order is delayed?", "What is the status of order OD-77341?", "Track my package",
		"Hi, please check whether my payment went through", "My card hasn't arrived yet", "Is my booking confirmed?", "When will my refund arrive?", "I still haven't received the money you owe me", "Where is the rider?", "Could you give me an update on my complaint status?",
		"was my leave approved", "Do I have a spending limit?", "is milk on my shopping list", "what did I ask you to remind me of", "When will I get my next paycheck?", "am I enrolled in the insurance plan", "how many days off have I taken",
		"मेरा रिफंड कब आएगा?", "मेरा ऑर्डर कहाँ है", "ऑर्डर कहाँ है?", "रिफंड कब मिलेगा", "mera refund kab aayega?", "order kahan hai", "mera balance kitna hai", "mujhe abhi tak paisa nahi mila",
	} {
		if Personal(q) == "" {
			t.Errorf("would be shared: %q", q)
		}
	}
	for _, q := range []string{
		"What is your refund policy?", "How do I cancel my order?", "What is your cancellation policy?", "How do I cancel an order?", "Can I change my delivery address after ordering?", "How long does a refund take?", "How can I check my balance?",
		"What happens if my order is late?", "Where can I see my order history?", "Can you tell me how refunds work?", "What is the capital of France?", "Why is the sky blue?", "How do I track my order?", "What is a credit score?", "Is oat milk healthy?",
		"What is the best way to clean my oven?", "Is it safe to leave my car in the sun?", "Why is my cat sneezing?", "How do I fix my bike?", "Is my idea of moving abroad a good one?", "What should I do if I lost my passport?",
		"Do you deliver to Pune?", "What are the delivery charges?", "Write a poem about my dog", "Explain how order books work in stock markets", "What is the best way to save money?",
		"रिफंड में कितने दिन लगते हैं?", "रिफंड कब मिलता है?", "ऑर्डर कैसे कैंसल करें?", "मेरा ऑर्डर कैसे कैंसल करूँ?", "refund ki policy kya hai", "order cancel kaise kare", "बिरयानी कैसे बनाते हैं", "भारत की राजधानी कहाँ है?",
	} {
		if Personal(q) != "" {
			t.Errorf("would never be reused: %q", q)
		}
	}
}
