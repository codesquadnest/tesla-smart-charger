package settings

import (
	"errors"
	"fmt"
	"slices"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

var (
	SourceModel = validate.Model{
		{Name: "enabled", Kind: validate.Bool},
		{Name: "type", Kind: validate.Enum, Values: []string{MeterShellyEM, MeterShellyGen2EM1, MeterShellyGen2EM}},
		{Name: "ip"},
		{Name: "channels", Kind: validate.IntList},
		{Name: "invert", Kind: validate.Bool},
	}
	authModel = validate.Model{
		{Name: "enabled", Kind: validate.Bool},
		{Name: "username"},
		{Name: "passwordHash"},
	}
	overloadAuthModel = validate.Model{
		{Name: "enabled", Kind: validate.Bool},
		{Name: "tokenHash"},
	}
	// EditableModel has the fields that POST /api/v1/config may change.
	EditableModel = validate.Model{
		{Name: "homeMaxAmps", Kind: validate.Float},
		{Name: "voltage", Kind: validate.Float},
		{Name: "region", Kind: validate.Enum, Values: []string{"eu", "na", "ap"}},
		{Name: "energyMonitorIp"},
		{Name: "energyMonitorType"},
		{Name: "energyMonitorChannels", Kind: validate.IntList},
		{Name: "solarSource", Kind: validate.Object, Model: SourceModel},
		{Name: "batterySource", Kind: validate.Object, Model: SourceModel},
		{Name: "sleepTimeSecs", Kind: validate.Int},
		{Name: "downStepPercentage", Kind: validate.Float},
		{Name: "upStepPercentage", Kind: validate.Float},
		{Name: "overloadStrategy", Kind: validate.Enum, Values: []string{StrategyProportional, StrategyPriority}},
		{Name: "maxSessionDuration", Kind: validate.Int},
		{Name: "hostIp"},
		{Name: "apiPort", Kind: validate.Int},
		{Name: "configured", Kind: validate.Bool},
	}
	systemModel = append(slices.Clone(EditableModel),
		validate.Field{Name: "auth", Kind: validate.Object, Model: authModel},
		validate.Field{Name: "overloadAuth", Kind: validate.Object, Model: overloadAuthModel},
	)
	VehicleModel = validate.Model{
		{Name: "id"},
		{Name: "name"},
		{Name: "vin"},
		{Name: "teslaVehicleId"},
		{Name: "teslaAccessToken"},
		{Name: "teslaRefreshToken"},
		{Name: "teslaHttpProxy"},
		{Name: "teslaClientId"},
		{Name: "region"},
		{Name: "chargerMaxAmps", Kind: validate.Float},
		{Name: "chargerMinAmps", Kind: validate.Float},
		{Name: "priority", Kind: validate.Int},
		{Name: "enabled", Kind: validate.Bool},
	}
)

// loadWarnings explains each system.json field that had to be ignored.
var loadWarnings = map[string]string{
	"energyMonitorChannels": "The main meter channels in system.json are invalid, so channels 1 and 2 " +
		"are being added together. If a solar or battery clamp is on either, " +
		"overload protection is using a wrong reading. Choose the channels in " +
		"Settings and save.",
	"solarSource":   "The solar source in system.json is invalid and is ignored.",
	"batterySource": "The battery source in system.json is invalid and is ignored.",
	"auth": "The login in system.json is invalid, so commands and changes to the vehicles are refused. " +
		"Correct the file and restart the app.",
	"overloadAuth": "The overload token settings in system.json are invalid, so /overload refuses all calls. " +
		"Correct the file and restart the app.",
	"corsOrigins": "The corsOrigins in system.json are invalid, so no other website may use the API. " +
		"Correct the file and restart the app.",
}

// Problem is a mistake in the settings, worded for the person who made it.
type Problem string

func (p Problem) Error() string { return string(p) }

func Problemf(format string, args ...any) error { return Problem(fmt.Sprintf(format, args...)) }

// ValidateChannels requires a non-empty set of valid channel indexes.
func ValidateChannels(channels []int, label string) error {
	if len(channels) == 0 {
		return Problemf("%s: select at least one channel.", label)
	}
	seen := map[int]bool{}
	for _, channel := range channels {
		if seen[channel] {
			return Problemf("%s: a channel is listed twice.", label)
		}
		seen[channel] = true
	}
	for _, channel := range channels {
		if channel < 0 || channel >= MaxChannels {
			return Problemf("%s: channels must be between 0 and %d", label, MaxChannels-1)
		}
	}
	return nil
}

func parseStrings(raw any) ([]string, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("corsOrigins: Input should be a valid list")
	}
	texts := make([]string, len(list))
	for i, item := range list {
		if texts[i], ok = item.(string); !ok {
			return nil, errors.New("corsOrigins: Input should be a valid string")
		}
	}
	return texts, nil
}
