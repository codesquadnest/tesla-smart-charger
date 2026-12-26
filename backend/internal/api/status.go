package api

import (
	"net/http"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/energy"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/history"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/telemetry"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

type systemStatus struct {
	Configured             bool               `json:"configured"`
	MonitorActive          bool               `json:"monitorActive"`
	OverloadActive         bool               `json:"overloadActive"`
	AuthEnabled            bool               `json:"authEnabled"`
	OverloadProtection     bool               `json:"overloadProtection"`
	CurrentConsumptionAmps *float64           `json:"currentConsumptionAmps"`
	HomeMaxAmps            float64            `json:"homeMaxAmps"`
	Region                 string             `json:"region"`
	Voltage                float64            `json:"voltage"`
	Energy                 energy.Status      `json:"energy"`
	ConfigWarnings         []string           `json:"configWarnings"`
	Vehicles               []telemetry.Status `json:"vehicles"`
}

func (a *API) status(w http.ResponseWriter, _ *http.Request) error {
	cfg := a.Settings.System()
	active := a.Monitor.Active()
	last := a.Monitor.State()
	status := systemStatus{
		Configured:         cfg.Configured,
		MonitorActive:      active,
		OverloadActive:     a.Overload.Active(),
		AuthEnabled:        a.authConfigured(),
		OverloadProtection: a.Monitor.Protecting(),
		HomeMaxAmps:        cfg.HomeMaxAmps,
		Region:             cfg.Region,
		Voltage:            cfg.Voltage,
		Energy:             a.Sources.Snapshot(cfg, last.Last, last.Error, active),
		ConfigWarnings:     a.Settings.Warnings(),
		Vehicles:           []telemetry.Status{},
	}
	if status.Energy.Grid.Watts != nil {
		status.CurrentConsumptionAmps = last.Amps
	}
	for _, vehicle := range a.Settings.Vehicles() {
		status.Vehicles = append(status.Vehicles, a.Telemetry.Get(vehicle, status.OverloadActive))
	}
	return reply(w, http.StatusOK, status)
}

func (a *API) triggerOverload(w http.ResponseWriter, _ *http.Request) error {
	started, message := a.Overload.Trigger()
	status := http.StatusAccepted
	if started {
		status = http.StatusOK
	}
	return reply(w, status, map[string]any{"msg": message})
}

func underload(w http.ResponseWriter, _ *http.Request) error {
	return reply(w, http.StatusNotImplemented, map[string]any{"msg": "underload session not yet implemented"})
}

var historyQuery = validate.Model{
	{Name: "limit", Kind: validate.Int, Bounded: true, Min: 1, Max: 500},
	{Name: "vehicle_id"},
	{Name: "from_date"},
	{Name: "to_date"},
}

func (a *API) events(filter history.Filter) ([]history.Event, error) {
	events, err := a.History.List(filter)
	if err != nil {
		a.Log.Errorf("History query failed: %v", err)
		return nil, refuse(http.StatusInternalServerError, "Database error")
	}
	return events, nil
}

func (a *API) listHistory(w http.ResponseWriter, r *http.Request) error {
	query, err := readQuery(r, historyQuery)
	if err != nil {
		return err
	}
	filter := history.Filter{
		Limit: 50, VehicleID: text(query, "vehicle_id"),
		From: text(query, "from_date"), To: text(query, "to_date"),
	}
	if limit, ok := query["limit"].(int64); ok {
		filter.Limit = limit
	}
	events, err := a.events(filter)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"data": events, "count": len(events)})
}

var historyPath = validate.Model{{Name: "num_records", Kind: validate.Int}}

func (a *API) listRecentHistory(w http.ResponseWriter, r *http.Request) error {
	values, errs := historyPath.Validate(map[string]any{"num_records": r.PathValue("num_records")}, "path")
	if errs != nil {
		return errs
	}
	events, err := a.events(history.Filter{Limit: values["num_records"].(int64)})
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, map[string]any{"data": events})
}
