package pii

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func TestFinds(t *testing.T) {
	for in, want := range map[string]string{
		"Call me on 9876543210 please":                "Call me on [PHONE_1] please",
		"+91 98765 43210":                             "[PHONE_1]",
		"+91-9876543210, 09876543210 or 919876543210": "[PHONE_1], [PHONE_1] or [PHONE_1]",
		"98765-43210 / 987-654-3210 / 98 76 54 32 10": "[PHONE_1] / [PHONE_1] / [PHONE_1]",
		"ph9876543210.":                               "ph[PHONE_1].",
		"US +1 (415) 555-2671":                        "US [PHONE_1]",
		"landline 080-23456789":                       "landline [PHONE_1]",
		"mail Arjun.K+x@mail.example.co.in, thanks":   "mail [EMAIL_1], thanks",
		"pay arjun99@okaxis":                          "pay [UPI_1]",
		"9876543210@ybl":                              "[UPI_1]",
		"Aadhaar 1234 5678 9012":                      "Aadhaar [AADHAAR_1]",
		"2345-6789-0123":                              "[AADHAAR_1]",
		"my aadhar number is 123456789012":            "my aadhar number is [AADHAAR_1]",
		"id 234567890123 ok":                          "id [AADHAAR_1] ok",
		"PAN ABCDE1234F":                              "PAN [PAN_1]",
		"pan: abcde1234f.":                            "pan: [PAN_1].",
		"my otp is 482913, thanks":                    "my otp is [SECRET_1], thanks",
		"OTP:4821 cvv 123":                            "OTP:[SECRET_1] cvv [SECRET_2]",
		"मेरा ओटीपी ४८२९१३ है":                        "मेरा ओटीपी [SECRET_1] है",
		"GST 22ABCDE1234F1Z5":                         "GST [GSTIN_1]",
		"card 4111 1111 1111 1111":                    "card [CARD_1]",
		"मेरा नंबर ९८७६५४३२१० है":  "मेरा नंबर [PHONE_1] है",
		"नंबर९८७६५४३२१०":           "नंबर[PHONE_1]",
		"मेरा आधार २३४५ ६७८९ ०१२३": "मेरा आधार [AADHAAR_1]",
		"98765\u200b43210":                               "[PHONE_1]",
		"9876543210 and 9123456780 and 9876543210":       "[PHONE_1] and [PHONE_2] and [PHONE_1]",
		"9876543210 2345 6789 0123":                      "[PHONE_1] [AADHAAR_1]",
		"a@b.com,ABCDE1234F;9876543210|1234 5678 9012":   "[EMAIL_1],[PAN_1];[PHONE_1]|[AADHAAR_1]",
		"mera order OD-77341 nahi aaya, call ९८७६५४३२१०": "mera order OD-77341 nahi aaya, call [PHONE_1]",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestLeavesOrdinaryTextAlone(t *testing.T) {
	for _, s := range []string{
		"Order OD-77341 for ₹1,249.50 on 12/03/2025 at 18:45", "OD9876543210", "order id 9876543210", "Order #234567890123",
		"tracking no: 987654321098", "total ₹9876543210", "3.9876543210", "9876543210.55", "timestamp 1766300000",
		"550e8400-e29b-41d4-a716-446655440000", "version 10.15.7", "pincode 560001", "the OTP never came for order OD-77341", "otp expired after 10 minutes", "follow @tomato_app", "me@home",
		"2025-12-25T10:15:30Z", "HELLO12345", "9876543210123456789", "I ate 2 pizzas and 12 wings", "192.168.100.200",
	} {
		if got := NewVault().Redact(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

func TestRequest(t *testing.T) {
	var r llm.Request
	_ = json.Unmarshal([]byte(`{"messages":[{"role":"system","content":"Customer: a@b.com"},{"role":"user","name":"9876543210","content":[{"type":"text","text":"I am 9876543210"},{"type":"image_url","image_url":{"url":"https://x/y"}}]},
	 {"role":"assistant","tool_calls":[{"id":"1","function":{"name":"f","arguments":"{\"phone\":9876543210,\"n\":3,\"q\":\"<a@b.com>\"}"}}]},{"role":"tool","tool_call_id":"1","content":"{\"pan\":\"ABCDE1234F\"}"}]}`), &r)
	v := NewVault()
	if err := v.RedactRequest(&r); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r.Messages)
	for _, raw := range []string{"9876543210", "a@b.com", "ABCDE1234F"} {
		if strings.Contains(string(b), raw) {
			t.Errorf("%s survived: %s", raw, b)
		}
	}
	args := r.Messages[3].ToolCalls[0].Function.Arguments
	if args != `{"n":3,"phone":"[PHONE_1]","q":"<[EMAIL_1]>"}` {
		t.Error("arguments:", args)
	}
	if !strings.Contains(string(b), "https://x/y") {
		t.Error("image part lost")
	}
	if s := fmt.Sprintf("%v %+v %#v", v, v, v); strings.Contains(s, "9876") {
		t.Error("vault prints its contents:", s)
	}
	if j, _ := json.Marshal(v); strings.Contains(string(j), "9876") {
		t.Error("vault serialises its contents")
	}
}

func TestStreamRestoreAtEverySplit(t *testing.T) {
	v := NewVault()
	v.Redact("9876543210 a@b.com")
	const in, want = "Call [PHONE_1] [now] or [EMAIL_1], ref [X_9] [", "Call 9876543210 [now] or a@b.com, ref [X_9] ["
	for i := range len(in) {
		for j := i; j <= len(in); j++ {
			r := v.Restorer()
			got := r.Push("a", in[:i], false, false) + r.Push("a", in[i:j], false, false) + r.Push("a", in[j:], false, true)
			if got != want {
				t.Fatalf("split %d,%d: %q", i, j, got)
			}
		}
	}
}

func BenchmarkRedact(b *testing.B) {
	s := strings.Repeat("My order OD-77341 from Bandra arrived 40 minutes late and cold, total ₹640. ", 12) + "Call 9876543210 or a@b.com"
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		NewVault().Redact(s)
	}
}

func BenchmarkRedactHuge(b *testing.B) {
	s := strings.Repeat("call 9876543210 or a@b.com or 1234 5678 9012 now. ", 20000) // 1 MB, 60,000 finds
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		NewVault().Redact(s)
	}
}

func TestNumbersOfTwoCountriesStayApart(t *testing.T) {
	v := NewVault()
	in := "US +1 9876543210, India +91 98765 43210, again 9876543210, 09876543210"
	out := v.Redact(in)
	if out != "US [PHONE_1], India [PHONE_2], again [PHONE_2], [PHONE_2]" {
		t.Fatal(out)
	}
	if got := v.Restore("call [PHONE_1] or [PHONE_2]", false); got != "call +1 9876543210 or +91 98765 43210" {
		t.Fatal(got)
	}
}

func TestMistypedCardsAreHidden(t *testing.T) {
	for in, want := range map[string]string{
		"4111 1111 1111 1112":                  "[CARD_1]",
		"my card is 4111111111111112":          "my card is [CARD_1]",
		"visa ending soon 4111-1111-1111-1112": "visa ending soon [CARD_1]",
		"order 4111 1111 1111 1112":            "order [CARD_1]",
		"batch 4111111111111112":               "batch 4111111111111112",
	} {
		if got := NewVault().Redact(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}

// Whatever leaves for a provider has been cleaned, in whichever field it hides.
func TestEveryFieldThatLeavesIsClean(t *testing.T) {
	const body = `{"messages":[{"role":"user","name":"9876543210","content":"hi 9876543210"},
		{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"9876543210\":[9876543210,{\"x\":\"9876543210\"}]}"}}]}],
		"tools":[{"type":"function","function":{"name":"f","description":"call 9876543210","parameters":{"type":"object","properties":{"phone":{"type":"string","description":"like 9876543210","enum":["9876543210"]}}}}}],
		"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"object","maximum":9876543210,"properties":{"a":{"type":"string","description":"not 9876543210"}}}}}}`
	var r llm.Request
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	texts := strings.Join(Texts(&r), "|")
	if err := NewVault().RedactRequest(&r); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(r)
	if n := strings.Count(string(out), "9876543210"); n != 1 { // the schema's number is a limit, and must stay one
		t.Fatalf("%d left in %s", n, out)
	}
	if !strings.Contains(string(out), `"maximum":9876543210`) || !strings.Contains(string(out), `"phone":`) {
		t.Fatalf("the schema was broken: %s", out)
	}
	if n := strings.Count(texts, "9876543210"); n != 10 {
		t.Errorf("the strict check is shown %d of the 10 places: %s", n, texts)
	}
}
