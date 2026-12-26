package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

const maxBody = 1 << 20

func isJSON(contentType string) bool {
	media, _, err := mime.ParseMediaType(contentType)
	subtype, application := strings.CutPrefix(media, "application/")
	return err == nil && application && (subtype == "json" || strings.HasSuffix(subtype, "+json"))
}

// readBody returns the fields of model that are in the request. A body that is not declared
// as JSON is refused: browsers can send those from other sites without asking first.
func readBody(r *http.Request, model validate.Model) (map[string]any, error) {
	content, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, refuse(http.StatusRequestEntityTooLarge, "Request body too large")
		}
		return nil, refuse(http.StatusBadRequest, "There was an error parsing the body")
	}
	var input any
	if len(content) > 0 && !isJSON(r.Header.Get("Content-Type")) {
		input = string(content)
	} else if len(content) > 0 {
		if input, err = jsonx.Decode(content); err != nil {
			position := len(content)
			var syntax *json.SyntaxError
			if errors.As(err, &syntax) {
				position = int(syntax.Offset)
			}
			return nil, validate.Errors{{
				Type: "json_invalid", Loc: []any{"body", position}, Msg: "JSON decode error",
				Input: map[string]any{}, Ctx: map[string]any{"error": err.Error()},
			}}
		}
	}
	if input == nil {
		return nil, validate.Errors{{Type: "missing", Loc: []any{"body"}, Msg: "Field required"}}
	}
	values, errs := model.Validate(input, "body")
	if errs != nil {
		return nil, errs
	}
	return values, nil
}

func readQuery(r *http.Request, model validate.Model) (map[string]any, error) {
	input := map[string]any{}
	for name, sent := range r.URL.Query() {
		input[name] = sent[len(sent)-1]
	}
	values, errs := model.Validate(input, "query")
	for i := range errs {
		if errs[i].Type == "missing" {
			errs[i].Input = nil
		}
	}
	if errs != nil {
		return nil, errs
	}
	return values, nil
}

func text(values map[string]any, name string) string {
	value, _ := values[name].(string)
	return value
}

func setTo(values map[string]any, name string) bool {
	value, _ := values[name].(bool)
	return value
}

// provided drops the fields that were sent as null, which mean "leave as it is".
func provided(values map[string]any) (map[string]any, error) {
	kept := map[string]any{}
	for name, value := range values {
		if value != nil {
			kept[name] = value
		}
	}
	if len(kept) == 0 {
		return nil, refuse(http.StatusBadRequest, "No fields provided to update.")
	}
	return kept, nil
}
