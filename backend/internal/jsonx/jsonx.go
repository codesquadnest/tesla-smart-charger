// Package jsonx reads loosely typed JSON the way the devices and APIs around the app send it.
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

// Decode parses exactly one JSON document, keeping numbers as json.Number.
func Decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("extra data after the JSON document")
	}
	return value, nil
}

// Marshal encodes without escaping HTML characters and without a trailing newline.
func Marshal(value any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Object returns value as an object, or an empty one when it is anything else.
func Object(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

// Number returns a finite JSON number; strings and booleans are not numbers.
func Number(value any) (float64, bool) {
	var number float64
	switch v := value.(type) {
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		number = parsed
	case float64:
		number = v
	case int:
		number = float64(v)
	default:
		return 0, false
	}
	return number, !math.IsInf(number, 0) && !math.IsNaN(number)
}

// LooseNumber also accepts numbers sent as strings.
func LooseNumber(value any) (float64, bool) {
	if text, ok := value.(string); ok {
		number, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		return number, err == nil && !math.IsInf(number, 0) && !math.IsNaN(number)
	}
	return Number(value)
}

// Truthy reports whether value is set to something other than false, zero or empty.
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	number, ok := Number(value)
	return !ok || number != 0
}
