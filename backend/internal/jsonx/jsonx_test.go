package jsonx

import (
	"encoding/json"
	"math"
	"testing"
)

func TestDecodeTakesExactlyOneDocument(t *testing.T) {
	t.Parallel()
	value, err := Decode([]byte(` {"a": 9007199254740993} `))
	if err != nil || Object(value)["a"] != json.Number("9007199254740993") {
		t.Error(value, err)
	}
	for _, text := range []string{"", "{", "{} {}", "nope", "1 x"} {
		if value, err := Decode([]byte(text)); err == nil {
			t.Errorf("%q: %v", text, value)
		}
	}
}

func TestMarshalKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()
	content, err := Marshal(map[string]any{"a": "<&>"}, "")
	if err != nil || string(content) != `{"a":"<&>"}` {
		t.Error(string(content), err)
	}
	if _, err := Marshal(math.NaN(), ""); err == nil {
		t.Error("NaN is not JSON")
	}
}

func TestNumbers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		value         any
		number        float64
		strict, loose bool
	}{
		{json.Number("1.5"), 1.5, true, true}, {json.Number("1e999"), 0, false, false}, {2.5, 2.5, true, true},
		{3, 3, true, true}, {" 4 ", 4, false, true}, {"x", 0, false, false}, {"nan", 0, false, false},
		{"inf", 0, false, false}, {math.NaN(), 0, false, false}, {math.Inf(1), 0, false, false},
		{true, 0, false, false}, {nil, 0, false, false},
	} {
		if number, ok := Number(c.value); ok != c.strict || ok && number != c.number {
			t.Errorf("%v: %v %v", c.value, number, ok)
		}
		if number, ok := LooseNumber(c.value); ok != c.loose || ok && number != c.number {
			t.Errorf("%v, loosely: %v %v", c.value, number, ok)
		}
	}
}

func TestTruthy(t *testing.T) {
	t.Parallel()
	for _, value := range []any{true, "x", []any{1}, map[string]any{"a": 1}, json.Number("2"), 1.0} {
		if !Truthy(value) {
			t.Errorf("%v is not", value)
		}
	}
	for _, value := range []any{nil, false, "", []any{}, map[string]any{}, json.Number("0"), 0.0} {
		if Truthy(value) {
			t.Errorf("%v is", value)
		}
	}
}
