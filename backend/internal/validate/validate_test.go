package validate_test

import (
	"encoding/json"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

func one(kind validate.Kind) validate.Model {
	return validate.Model{{Name: "x", Kind: kind}}
}

func TestValuesPythonAcceptedButCouldNotAnswer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind validate.Kind
		raw  any
		want string
	}{
		{validate.Float, "inf", "finite_number"},
		{validate.Float, "NaN", "finite_number"},
		{validate.Float, "1e999", "finite_number"},
		{validate.Float, json.Number("1e999"), "finite_number"},
		{validate.Int, json.Number("99999999999999999999"), "int_parsing_size"},
		{validate.Int, "99999999999999999999", "int_parsing_size"},
	} {
		_, errs := one(c.kind).Validate(map[string]any{"x": c.raw})
		if len(errs) != 1 || errs[0].Type != c.want {
			t.Errorf("%v: got %v, want %s", c.raw, errs, c.want)
		}
	}
}

func TestErrorsReadAsText(t *testing.T) {
	t.Parallel()
	_, errs := one(validate.Int).Validate(map[string]any{"x": "a"}, "body")
	if got := errs.Error(); got != "[body x]: Input should be a valid integer, unable to parse string as an integer" {
		t.Error(got)
	}
}

func TestMergeReportsBadTargets(t *testing.T) {
	t.Parallel()
	var target struct{ X int }
	if validate.Merge(&target, map[string]any{"x": "text"}) == nil {
		t.Error("a value of the wrong type must not be merged silently")
	}
	if validate.Merge(&target, map[string]any{"x": func() {}}) == nil {
		t.Error("an unencodable value must be reported")
	}
}
