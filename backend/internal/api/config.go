package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

type publicAuth struct {
	Enabled  bool   `json:"enabled"`
	Username string `json:"username"`
}

type publicOverloadAuth struct {
	Enabled  bool `json:"enabled"`
	TokenSet bool `json:"tokenSet"`
}

// publicSystem hides the stored hashes behind fields that have none.
type publicSystem struct {
	settings.System
	Auth         publicAuth         `json:"auth"`
	OverloadAuth publicOverloadAuth `json:"overloadAuth"`
}

func (a *API) public(cfg settings.System) publicSystem {
	return publicSystem{
		System:       cfg,
		Auth:         publicAuth{cfg.Auth.Enabled, cfg.Auth.Username},
		OverloadAuth: publicOverloadAuth{cfg.OverloadAuth.Enabled, a.overloadTokenSet()},
	}
}

func nullable(model validate.Model) validate.Model {
	model = slices.Clone(model)
	for i := range model {
		model[i].Nullable = true
	}
	return model
}

var (
	testMeterBody = validate.Model{{Name: "ip", Required: true}, {Name: "type"}}
	configBody    = nullable(settings.EditableModel)
)

func (a *API) testMeter(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, testMeterBody)
	if err != nil {
		return err
	}
	refused := func(reason string) error {
		return reply(w, http.StatusBadRequest, map[string]any{"ok": false, "error": reason})
	}
	ip := text(body, "ip")
	if _, err := energy.DeviceIP(ip); err != nil {
		return refused(err.Error())
	}
	var readings []*float64
	switch kind := text(body, "type"); kind {
	case settings.MeterShellyGen2EM, settings.MeterShellyGen2EM1:
		readings, err = a.Meter.Probe(kind, ip)
	default:
		var emeters []any
		if emeters, err = a.Meter.Emeters(ip); err == nil {
			readings, err = meter.Gen1Readings(emeters)
		}
	}
	if err != nil {
		return refused(meter.Code(err))
	}
	return reply(w, http.StatusOK, map[string]any{"ok": true, "emeters": len(readings), "readings": readings})
}

func (a *API) config(w http.ResponseWriter, _ *http.Request) error {
	return reply(w, http.StatusOK, a.public(a.Settings.System()))
}

// checkedUpdates returns the settings to change, unless the result would be invalid.
func (a *API) checkedUpdates(r *http.Request) (map[string]any, error) {
	body, err := readBody(r, configBody)
	if err != nil {
		return nil, err
	}
	updates, err := provided(body)
	if err != nil {
		return nil, err
	}
	if address, ok := updates["energyMonitorIp"].(string); ok {
		updates["energyMonitorIp"] = strings.TrimSpace(address)
	}
	previous := a.Settings.System()
	next, err := previous.With(updates)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"downStepPercentage", "upStepPercentage"} {
		if value, sent := updates[name].(float64); sent && (value < 0 || value > 1) {
			return nil, settings.Problemf("%s must be between 0 and 1.", name)
		}
	}
	return updates, a.Checker.CheckUpdate(next, previous, updates)
}

func (a *API) validateConfig(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.checkedUpdates(r); err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"valid": true})
}

func (a *API) updateConfig(w http.ResponseWriter, r *http.Request) error {
	updates, err := a.checkedUpdates(r)
	if err != nil {
		return err
	}
	cfg, err := a.Settings.UpdateSystem(updates)
	if err != nil {
		a.Log.Errorf("Could not save the settings: %v", err)
		return refuse(http.StatusInternalServerError, err.Error())
	}
	return reply(w, http.StatusOK, a.public(cfg))
}
