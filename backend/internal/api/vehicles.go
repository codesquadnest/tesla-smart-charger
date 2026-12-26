package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/overload"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

var (
	createVehicleBody = validate.Model{
		{Name: "name"},
		{Name: "vin", Required: true},
		{Name: "teslaVehicleId", Required: true},
		{Name: "teslaAccessToken", Required: true},
		{Name: "teslaRefreshToken", Required: true},
		{Name: "teslaHttpProxy", Required: true},
		{Name: "teslaClientId", Required: true},
		{Name: "region"},
		{Name: "chargerMaxAmps", Kind: validate.Float},
		{Name: "chargerMinAmps", Kind: validate.Float},
		{Name: "priority", Kind: validate.Int},
		{Name: "enabled", Kind: validate.Bool},
		{Name: "updateExisting", Kind: validate.Bool},
	}
	updateVehicleBody = nullable(validate.Model{
		{Name: "name"},
		{Name: "vin", Pattern: regexp.MustCompile(`^[A-HJ-NPR-Z0-9]{17}$`)},
		{Name: "chargerMaxAmps", Kind: validate.Float},
		{Name: "chargerMinAmps", Kind: validate.Float},
		{Name: "priority", Kind: validate.Int},
		{Name: "enabled", Kind: validate.Bool},
		{Name: "teslaHttpProxy"},
		{Name: "teslaClientId"},
	})
	chargeLimitBody = validate.Model{
		{Name: "percent", Kind: validate.Int, Required: true, Bounded: true, Min: 50, Max: 100},
	}
	chargeAmpsBody = validate.Model{{Name: "amps", Kind: validate.Int, Required: true}}
	sentryModeBody = validate.Model{{Name: "on", Kind: validate.Bool, Required: true}}
)

func hidden(token string) string {
	if token == "" {
		return ""
	}
	return "***"
}

func redacted(vehicle settings.Vehicle) settings.Vehicle {
	vehicle.TeslaAccessToken = hidden(vehicle.TeslaAccessToken)
	vehicle.TeslaRefreshToken = hidden(vehicle.TeslaRefreshToken)
	return vehicle
}

func unknownVehicle(id string) error {
	return refuse(http.StatusNotFound, fmt.Sprintf("Vehicle %s not found", id))
}

func (a *API) requestedVehicle(r *http.Request) (settings.Vehicle, error) {
	id := r.PathValue("id")
	vehicle, known := a.Settings.Vehicle(id)
	if !known {
		return vehicle, unknownVehicle(id)
	}
	return vehicle, nil
}

func (a *API) listVehicles(w http.ResponseWriter, _ *http.Request) error {
	vehicles := a.Settings.Vehicles()
	for i := range vehicles {
		vehicles[i] = redacted(vehicles[i])
	}
	return reply(w, http.StatusOK, vehicles)
}

func (a *API) getVehicle(w http.ResponseWriter, r *http.Request) error {
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, redacted(vehicle))
}

func (a *API) addVehicle(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, createVehicleBody)
	if err != nil {
		return err
	}
	updateExisting := setTo(body, "updateExisting")
	delete(body, "updateExisting")
	vehicle, added, err := a.Settings.AddOrUpdateVehicle(body, updateExisting)
	if errors.Is(err, settings.ErrDuplicateVIN) {
		return refuse(http.StatusConflict, err.Error())
	}
	if err != nil {
		return err
	}
	if added {
		return reply(w, http.StatusCreated, redacted(vehicle))
	}
	a.Telemetry.Invalidate(vehicle.ID)
	return reply(w, http.StatusOK, redacted(vehicle))
}

// patchVehicle also drops the telemetry, because it is served with the vehicle's settings.
func (a *API) patchVehicle(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, updateVehicleBody)
	if err != nil {
		return err
	}
	updates, err := provided(body)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	vehicle, known, err := a.Settings.UpdateVehicle(id, updates)
	if err != nil {
		return err
	}
	if !known {
		return unknownVehicle(id)
	}
	a.Telemetry.Invalidate(id)
	return reply(w, http.StatusOK, redacted(vehicle))
}

func (a *API) deleteVehicle(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	known, err := a.Settings.RemoveVehicle(id)
	if err != nil {
		return err
	}
	if !known {
		return unknownVehicle(id)
	}
	a.Telemetry.Invalidate(id)
	return reply(w, http.StatusOK, map[string]any{"message": fmt.Sprintf("Vehicle %s removed.", id)})
}

func (a *API) replyTeslaVehicles(w http.ResponseWriter, vehicle settings.Vehicle) error {
	vehicles, err := a.Tesla.Car(vehicle).List()
	if err != nil {
		return refuse(http.StatusBadGateway, err.Error())
	}
	return reply(w, http.StatusOK, map[string]any{"vehicles": vehicles})
}

func (a *API) listTeslaVehicles(w http.ResponseWriter, r *http.Request) error {
	vehicle, known := a.Settings.Vehicle(r.PathValue("id"))
	if !known {
		return refuse(http.StatusNotFound, fmt.Sprintf("Vehicle config %s not found", r.PathValue("id")))
	}
	return a.replyTeslaVehicles(w, vehicle)
}

func (a *API) wake(w http.ResponseWriter, r *http.Request) error {
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	state, err := a.Tesla.Car(vehicle).Wake()
	if err != nil {
		return err
	}
	a.Telemetry.Invalidate(vehicle.ID)
	return reply(w, http.StatusAccepted, map[string]any{"message": "Wake requested", "state": state})
}

func (a *API) refresh(w http.ResponseWriter, r *http.Request) error {
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	a.Telemetry.Invalidate(vehicle.ID)
	a.Telemetry.Refresh(vehicle)
	return reply(w, http.StatusAccepted, map[string]any{"message": "Refresh scheduled", "refreshing": true})
}

func (a *API) setChargeLimit(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, chargeLimitBody)
	if err != nil {
		return err
	}
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	percent := body["percent"].(int64)
	if err := a.Tesla.Car(vehicle).Command("set_charge_limit", map[string]any{"percent": percent}); err != nil {
		return err
	}
	a.Telemetry.Invalidate(vehicle.ID)
	return reply(w, http.StatusOK, map[string]any{
		"message": fmt.Sprintf("Charge limit set to %d%%", percent), "percent": percent,
	})
}

// send runs a command that the proxy only accepts with a VIN. Telemetry is dropped when it
// shows what the command changes.
func (a *API) send(
	w http.ResponseWriter, r *http.Request, name string, payload map[string]any, message string, shown bool,
) error {
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	if err := requireVIN(vehicle, name); err != nil {
		return err
	}
	if err := a.Tesla.Car(vehicle).Command(name, payload); err != nil {
		return err
	}
	if shown {
		a.Telemetry.Invalidate(vehicle.ID)
	}
	return reply(w, http.StatusOK, map[string]any{"message": message})
}

func requireVIN(vehicle settings.Vehicle, command string) error {
	if vehicle.VIN != "" {
		return nil
	}
	return refuse(http.StatusBadRequest, fmt.Sprintf("VIN is required for the %s command", command))
}

func (a *API) command(name, message string, shown bool) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		return a.send(w, r, name, map[string]any{}, message, shown)
	}
}

func (a *API) setSentryMode(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, sentryModeBody)
	if err != nil {
		return err
	}
	on, word := setTo(body, "on"), "off"
	if on {
		word = "on"
	}
	return a.send(w, r, "set_sentry_mode", map[string]any{"on": on}, "Sentry Mode "+word+" requested", false)
}

// setChargeAmps gives way to overload sessions. overloadProtection tells the caller whether
// anything will lower the value if the home exceeds its limit.
func (a *API) setChargeAmps(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r, chargeAmpsBody)
	if err != nil {
		return err
	}
	vehicle, err := a.requestedVehicle(r)
	if err != nil {
		return err
	}
	if !vehicle.Enabled {
		return refuse(http.StatusConflict, "This vehicle is disabled, so overload protection does not cover "+
			"it. Enable it before setting the charging amps.")
	}
	lowest, highest := int(math.Ceil(vehicle.ChargerMinAmps)), int(math.Floor(vehicle.ChargerMaxAmps))
	amps := int(body["amps"].(int64))
	if amps < lowest || amps > highest {
		return refuse(http.StatusUnprocessableEntity,
			fmt.Sprintf("Charging amps must be between %d and %d", lowest, highest))
	}
	if err := requireVIN(vehicle, "set_charging_amps"); err != nil {
		return err
	}
	kept, err := a.Overload.SetManualAmps(vehicle, amps)
	var refused overload.Refused
	if errors.As(err, &refused) {
		return refuse(http.StatusConflict, refused.Error())
	}
	if err != nil {
		return err
	}
	a.Telemetry.Invalidate(vehicle.ID)
	if !kept {
		return refuse(http.StatusConflict, "An overload session took over while the amps were being set, "+
			"so they may not have been kept")
	}
	return reply(w, http.StatusOK, map[string]any{
		"message": fmt.Sprintf("Charging amps set to %d A", amps), "amps": amps,
		"overloadProtection": a.Monitor.Protecting(),
	})
}
