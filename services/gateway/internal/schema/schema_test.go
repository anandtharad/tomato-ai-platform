package schema

import (
	"encoding/json"
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func format(t *testing.T, s string) *llm.ResponseFormat {
	t.Helper()
	var f llm.ResponseFormat
	if err := json.Unmarshal([]byte(s), &f); err != nil {
		t.Fatal(err)
	}
	return &f
}

func TestCheck(t *testing.T) {
	c, err := For(format(t, `{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"object","required":["d","n"],"additionalProperties":false,
	 "properties":{"d":{"enum":["refund","reject"]},"n":{"type":"integer","minimum":1}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	const good = `{"d":"refund","n":2}`
	for _, in := range []string{good, "  " + good + "\n", "```json\n" + good + "\n```", "Sure! Here it is: " + good + " Hope that helps."} {
		if out, bad := c.Check(in); bad != "" || out != good {
			t.Errorf("%q → %q %q", in, out, bad)
		}
	}
	for in, want := range map[string]string{`{"d":"refund"}`: "n", `{"d":"maybe","n":1}`: "/d", `{"d":"refund","n":"2"}`: "/n", `{"d":"refund","n":0}`: "/n",
		`{"d":"refund","n":2`: "not valid JSON", "no": "not valid JSON", `{"d":"refund","n":1,"z":1}`: "z"} {
		if _, bad := c.Check(in); !strings.Contains(bad, want) {
			t.Errorf("%q: problem %q does not mention %q", in, bad, want)
		}
	}
}

func TestSchemaErrors(t *testing.T) {
	for _, s := range []string{`{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"banana"}}}`,
		`{"type":"json_schema","json_schema":{"name":"x","schema":{"$ref":"https://evil.example/s.json"}}}`,
		`{"type":"json_schema","json_schema":{"name":"x","schema":{"$ref":"file:///etc/passwd"}}}`} {
		if _, err := For(format(t, s)); err == nil {
			t.Error("accepted", s)
		}
	}
	if c, err := For(format(t, `{"type":"text"}`)); c != nil || err != nil {
		t.Error("text needs no checker")
	}
	c, _ := For(format(t, `{"type":"json_object"}`))
	if _, bad := c.Check("[1]"); bad == "" {
		t.Error("an array is not an object")
	}
}
