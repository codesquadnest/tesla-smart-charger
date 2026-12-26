// Package validate checks JSON values against small schemas and reports problems in the
// format the dashboard and other API clients have always received (that of Pydantic).
package validate

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

type Kind int

const (
	String Kind = iota
	Int
	Float
	Bool
	Enum
	IntList
	Object
)

type Field struct {
	Name     string
	Kind     Kind
	Required bool
	Nullable bool
	Values   []string
	Min, Max int64
	Bounded  bool
	Pattern  *regexp.Regexp
	Model    Model
}

type Model []Field

type Error struct {
	Type  string         `json:"type"`
	Loc   []any          `json:"loc"`
	Msg   string         `json:"msg"`
	Input any            `json:"input"`
	Ctx   map[string]any `json:"ctx,omitempty"`
}

type Errors []Error

func (e Errors) Error() string {
	parts := make([]string, len(e))
	for i, item := range e {
		parts[i] = fmt.Sprintf("%v: %s", item.Loc, item.Msg)
	}
	return strings.Join(parts, "; ")
}

var (
	intText        = regexp.MustCompile(`^([+-]?\d+(?:_\d+)*)(?:\.0+)?$`)
	floatText      = regexp.MustCompile(`^[+-]?(?:\d+(?:_\d+)*\.?(?:\d+(?:_\d+)*)?|\.\d+(?:_\d+)*)(?:[eE][+-]?\d+)?$`)
	nonFiniteText  = regexp.MustCompile(`(?i)^[+-]?(?:inf|infinity|nan)$`)
	booleanStrings = map[string]bool{
		"0": false, "off": false, "f": false, "false": false, "n": false, "no": false,
		"1": true, "on": true, "t": true, "true": true, "y": true, "yes": true,
	}
)

// Validate returns the known fields present in input, converted to their types.
func (m Model) Validate(input any, loc ...any) (map[string]any, Errors) {
	object, ok := input.(map[string]any)
	if !ok {
		return nil, fail("model_attributes_type",
			"Input should be a valid dictionary or object to extract fields from", input, loc)
	}
	values := map[string]any{}
	var errs Errors
	for _, field := range m {
		at := join(loc, field.Name)
		raw, present := object[field.Name]
		if !present {
			if field.Required {
				errs = append(errs, fail("missing", "Field required", input, at)...)
			}
			continue
		}
		value, fieldErrs := field.convert(raw, at)
		if fieldErrs != nil {
			errs = append(errs, fieldErrs...)
			continue
		}
		values[field.Name] = value
	}
	if errs != nil {
		return nil, errs
	}
	return values, nil
}

func (f Field) convert(raw any, loc []any) (any, Errors) {
	if raw == nil && f.Nullable {
		return nil, nil
	}
	switch f.Kind {
	case Int:
		return f.integer(raw, loc)
	case Float:
		return float(raw, loc)
	case Bool:
		return boolean(raw, loc)
	case Enum:
		return f.enum(raw, loc)
	case IntList:
		return Integers(raw, loc...)
	case Object:
		return f.Model.Validate(raw, loc...)
	default:
		return f.text(raw, loc)
	}
}

func (f Field) text(raw any, loc []any) (any, Errors) {
	text, ok := raw.(string)
	if !ok {
		return nil, fail("string_type", "Input should be a valid string", raw, loc)
	}
	if f.Pattern != nil && !f.Pattern.MatchString(text) {
		pattern := f.Pattern.String()
		return nil, Errors{{
			Type: "string_pattern_mismatch", Loc: loc, Input: raw,
			Msg: fmt.Sprintf("String should match pattern '%s'", pattern),
			Ctx: map[string]any{"pattern": pattern},
		}}
	}
	return text, nil
}

func (f Field) enum(raw any, loc []any) (any, Errors) {
	quoted := make([]string, len(f.Values))
	for i, value := range f.Values {
		if raw == value {
			return value, nil
		}
		quoted[i] = "'" + value + "'"
	}
	last := len(quoted) - 1
	expected := strings.Join(quoted[:last], ", ") + " or " + quoted[last]
	return nil, Errors{{
		Type: "enum", Loc: loc, Input: raw, Msg: "Input should be " + expected,
		Ctx: map[string]any{"expected": expected},
	}}
}

func (f Field) integer(raw any, loc []any) (any, Errors) {
	number, errs := integer(raw, loc)
	if errs != nil || !f.Bounded {
		return number, errs
	}
	if number < f.Min {
		return nil, Errors{{
			Type: "greater_than_equal", Loc: loc, Input: raw,
			Msg: fmt.Sprintf("Input should be greater than or equal to %d", f.Min),
			Ctx: map[string]any{"ge": f.Min},
		}}
	}
	if number > f.Max {
		return nil, Errors{{
			Type: "less_than_equal", Loc: loc, Input: raw,
			Msg: fmt.Sprintf("Input should be less than or equal to %d", f.Max),
			Ctx: map[string]any{"le": f.Max},
		}}
	}
	return number, nil
}

func integer(raw any, loc []any) (int64, Errors) {
	switch v := raw.(type) {
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		if whole, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return whole, nil
		}
		number, err := v.Float64()
		if err != nil || math.Abs(number) >= 1<<63 {
			return 0, tooLarge(raw, loc)
		}
		if number != math.Trunc(number) {
			return 0, fail("int_from_float",
				"Input should be a valid integer, got a number with a fractional part", raw, loc)
		}
		return int64(number), nil
	case string:
		match := intText.FindStringSubmatch(strings.TrimSpace(v))
		if match == nil {
			return 0, fail("int_parsing",
				"Input should be a valid integer, unable to parse string as an integer", raw, loc)
		}
		whole, err := strconv.ParseInt(strings.ReplaceAll(match[1], "_", ""), 10, 64)
		if err != nil {
			return 0, tooLarge(raw, loc)
		}
		return whole, nil
	}
	return 0, fail("int_type", "Input should be a valid integer", raw, loc)
}

func tooLarge(raw any, loc []any) Errors {
	return fail("int_parsing_size",
		"Unable to parse input string as an integer, exceeded maximum size", raw, loc)
}

// Integers converts a list of integers.
func Integers(raw any, loc ...any) ([]int64, Errors) {
	list, ok := raw.([]any)
	if !ok {
		return nil, fail("list_type", "Input should be a valid list", raw, loc)
	}
	numbers := make([]int64, 0, len(list))
	var errs Errors
	for i, item := range list {
		number, itemErrs := integer(item, join(loc, i))
		errs = append(errs, itemErrs...)
		numbers = append(numbers, number)
	}
	if errs != nil {
		return nil, errs
	}
	return numbers, nil
}

func float(raw any, loc []any) (any, Errors) {
	switch v := raw.(type) {
	case bool:
		if v {
			return 1.0, nil
		}
		return 0.0, nil
	case json.Number:
		number, err := v.Float64()
		if err != nil {
			return nil, notFinite(raw, loc)
		}
		return number, nil
	case string:
		text := strings.TrimSpace(v)
		if nonFiniteText.MatchString(text) {
			return nil, notFinite(raw, loc)
		}
		if !floatText.MatchString(text) {
			return nil, fail("float_parsing",
				"Input should be a valid number, unable to parse string as a number", raw, loc)
		}
		number, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64)
		if err != nil {
			return nil, notFinite(raw, loc)
		}
		return number, nil
	}
	return nil, fail("float_type", "Input should be a valid number", raw, loc)
}

func notFinite(raw any, loc []any) Errors {
	return fail("finite_number", "Input should be a finite number", raw, loc)
}

func boolean(raw any, loc []any) (any, Errors) {
	switch v := raw.(type) {
	case bool:
		return v, nil
	case json.Number:
		number, err := v.Float64()
		if err == nil && (number == 0 || number == 1) {
			return number == 1, nil
		}
		if err != nil || number != math.Trunc(number) {
			return nil, fail("bool_type", "Input should be a valid boolean", raw, loc)
		}
	case string:
		if value, ok := booleanStrings[strings.ToLower(v)]; ok {
			return value, nil
		}
	default:
		return nil, fail("bool_type", "Input should be a valid boolean", raw, loc)
	}
	return nil, fail("bool_parsing",
		"Input should be a valid boolean, unable to interpret input", raw, loc)
}

func fail(kind, msg string, input any, loc []any) Errors {
	return Errors{{Type: kind, Loc: loc, Msg: msg, Input: input}}
}

func join(loc []any, last any) []any {
	return append(append(make([]any, 0, len(loc)+1), loc...), last)
}

// Merge applies validated values on top of target, a pointer to a struct.
func Merge(target any, values map[string]any) error {
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}
