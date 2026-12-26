package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

var recordedModels = map[string]validate.Model{
	"AuthStartBody":             authStartBody,
	"OAuthExchangeBody":         callbackQuery,
	"OAuthVehiclesBody":         oauthVehiclesBody,
	"AuthSetupBody":             setupAuthBody,
	"AuthVerifyBody":            verifyAuthBody,
	"OverloadTokenBody":         generateTokenBody,
	"OverloadTokenDisableBody":  disableTokenBody,
	"OverloadTokenActivateBody": activateTokenBody,
	"VehicleCreate":             createVehicleBody,
	"VehicleUpdate":             updateVehicleBody,
	"ChargeLimitBody":           chargeLimitBody,
	"ChargeAmpsBody":            chargeAmpsBody,
	"SentryModeBody":            sentryModeBody,
	"TestEnergyMonitorBody":     testMeterBody,
	"SystemConfigUpdate":        configBody,
	"VehicleConfig":             settings.VehicleModel,
	"EnergySourceConfig":        settings.SourceModel,
}

func normalise(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var plain any
	if err := json.Unmarshal(encoded, &plain); err != nil {
		t.Fatal(err)
	}
	return plain
}

// TestBodiesAreReadLikeFastAPI replays what the previous backend, written in Python, accepted
// and answered. The answers were recorded from it.
func TestBodiesAreReadLikeFastAPI(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile("testdata/fastapi_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Model       string
		Body        string
		ContentType *string
		Status      int
		Response    any
	}
	if err := json.Unmarshal(content, &cases); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, c := range cases {
		model, known := recordedModels[c.Model]
		if !known {
			continue
		}
		checked++
		r := httptest.NewRequest("POST", "/", strings.NewReader(c.Body))
		r.Header.Set("Content-Type", "application/json")
		if c.ContentType != nil {
			r.Header.Set("Content-Type", *c.ContentType)
		}
		values, err := readBody(r, model)
		status, got := 200, any(values)
		if err != nil {
			status, got = 422, object{"detail": err}
		}
		plain := normalise(t, got)
		if strings.Contains(c.Body, "json_invalid") || isSyntaxError(c.Response) {
			if status != 422 || !isSyntaxError(plain) {
				t.Errorf("%s %s: got %v", c.Model, c.Body, plain)
			}
			continue
		}
		if status != c.Status || !reflect.DeepEqual(plain, c.Response) {
			t.Errorf("%s %s:\n got %d %v\nwant %d %v", c.Model, c.Body, status, plain, c.Status, c.Response)
		}
	}
	if checked < 1400 {
		t.Errorf("only %d cases were checked", checked)
	}
}

// isSyntaxError matches answers to malformed JSON, whose position and wording differ.
func isSyntaxError(response any) bool {
	body, _ := response.(object)
	details, _ := body["detail"].([]any)
	if len(details) != 1 {
		return false
	}
	return details[0].(object)["type"] == "json_invalid"
}

// TestRoutesMatchTheDocument compares the routes with openapi.json, which clients read.
func TestRoutesMatchTheDocument(t *testing.T) {
	t.Parallel()
	var document struct {
		Paths map[string]map[string]any
	}
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	parameter := regexp.MustCompile(`\{[^}]*\}`)
	documented := map[string]bool{}
	for path, methods := range document.Paths {
		for method := range methods {
			documented[strings.ToUpper(method)+" "+parameter.ReplaceAllString(path, "{}")] = true
		}
	}
	served := map[string]bool{}
	for _, rt := range newFixture(t).routes {
		served[rt.method+" "+parameter.ReplaceAllString(rt.path, "{}")] = true
	}
	for route := range documented {
		if !served[route] {
			t.Errorf("%s is documented but not served", route)
		}
	}
	for route := range served {
		undocumented := strings.Contains(route, "/assets/") || route == "GET /docs" || route == "GET /redoc" ||
			route == "GET /openapi.json"
		if !documented[route] && !undocumented {
			t.Errorf("%s is served but not documented", route)
		}
	}
}
