// Package settings holds the configuration: its models, its files and how they are saved.
package settings

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strings"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

const (
	MeterShellyEM      = "shelly_em"
	MeterShellyGen2EM1 = "shelly_gen2_em1"
	MeterShellyGen2EM  = "shelly_gen2_em"

	StrategyProportional = "proportional"
	StrategyPriority     = "priority"

	MaxChannels = 3
)

// DefaultChannels are the main meter channels of an install that never chose any.
func DefaultChannels() []int { return []int{0, 1} }

// Source is an optional solar or battery meter. After Invert is applied, solar is positive
// when generating and the battery when discharging.
type Source struct {
	Enabled  bool   `json:"enabled"`
	Type     string `json:"type"`
	IP       string `json:"ip"`
	Channels []int  `json:"channels"`
	Invert   bool   `json:"invert"`
}

func (s Source) Equal(other Source) bool {
	return s.Enabled == other.Enabled && s.Type == other.Type && s.IP == other.IP &&
		s.Invert == other.Invert && slices.Equal(s.Channels, other.Channels)
}

type Auth struct {
	Enabled      bool   `json:"enabled"`
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`
}

// OverloadAuth is the optional token check of GET /overload. Enabled without a usable hash
// means every call is refused.
type OverloadAuth struct {
	Enabled   bool   `json:"enabled"`
	TokenHash string `json:"tokenHash"`
}

type System struct {
	HomeMaxAmps           float64      `json:"homeMaxAmps"`
	Voltage               float64      `json:"voltage"`
	Region                string       `json:"region"`
	EnergyMonitorIP       string       `json:"energyMonitorIp"`
	EnergyMonitorType     string       `json:"energyMonitorType"`
	EnergyMonitorChannels []int        `json:"energyMonitorChannels"`
	SolarSource           Source       `json:"solarSource"`
	BatterySource         Source       `json:"batterySource"`
	SleepTimeSecs         int          `json:"sleepTimeSecs"`
	DownStepPercentage    float64      `json:"downStepPercentage"`
	UpStepPercentage      float64      `json:"upStepPercentage"`
	OverloadStrategy      string       `json:"overloadStrategy"`
	MaxSessionDuration    int          `json:"maxSessionDuration"`
	HostIP                string       `json:"hostIp"`
	APIPort               int          `json:"apiPort"`
	CORSOrigins           []string     `json:"corsOrigins"`
	Auth                  Auth         `json:"auth"`
	OverloadAuth          OverloadAuth `json:"overloadAuth"`
	Configured            bool         `json:"configured"`
}

type Vehicle struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	VIN               string  `json:"vin"`
	TeslaVehicleID    string  `json:"teslaVehicleId"`
	TeslaAccessToken  string  `json:"teslaAccessToken"`
	TeslaRefreshToken string  `json:"teslaRefreshToken"`
	TeslaHTTPProxy    string  `json:"teslaHttpProxy"`
	TeslaClientID     string  `json:"teslaClientId"`
	Region            string  `json:"region"`
	ChargerMaxAmps    float64 `json:"chargerMaxAmps"`
	ChargerMinAmps    float64 `json:"chargerMinAmps"`
	Priority          int     `json:"priority"`
	Enabled           bool    `json:"enabled"`
}

func defaultSource() Source {
	return Source{Type: MeterShellyEM, Channels: []int{0}}
}

func DefaultSystem() System {
	return System{
		HomeMaxAmps:           30,
		Voltage:               230,
		Region:                "eu",
		EnergyMonitorType:     MeterShellyEM,
		EnergyMonitorChannels: DefaultChannels(),
		SolarSource:           defaultSource(),
		BatterySource:         defaultSource(),
		SleepTimeSecs:         30,
		DownStepPercentage:    0.5,
		UpStepPercentage:      0.25,
		OverloadStrategy:      StrategyProportional,
		MaxSessionDuration:    600,
		HostIP:                "localhost",
		APIPort:               8000,
		CORSOrigins:           []string{"*"},
	}
}

func NewVehicle() Vehicle {
	return Vehicle{
		ID: newID(), Region: "eu", ChargerMaxAmps: 25, ChargerMinAmps: 6, Priority: 1, Enabled: true,
	}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Clone copies the lists too, so that changing the copy never reaches the original.
func (s System) Clone() System {
	s.EnergyMonitorChannels = slices.Clone(s.EnergyMonitorChannels)
	s.SolarSource.Channels = slices.Clone(s.SolarSource.Channels)
	s.BatterySource.Channels = slices.Clone(s.BatterySource.Channels)
	s.CORSOrigins = slices.Clone(s.CORSOrigins)
	return s
}

// With returns a copy with the validated values applied.
func (s System) With(values map[string]any) (System, error) {
	next := s.Clone()
	err := validate.Merge(&next, values)
	return next, err
}

// SourceField names an optional source in the configuration and in messages.
type SourceField struct {
	Name  string
	Label string
}

// SourceFields lists the optional sources in the order they are checked and polled.
var SourceFields = []SourceField{{"solarSource", "Solar"}, {"batterySource", "Battery"}}

func (s System) Source(field string) Source {
	if field == "solarSource" {
		return s.SolarSource
	}
	return s.BatterySource
}

func normaliseVIN(vin string) string { return strings.ToUpper(strings.TrimSpace(vin)) }

// Target identifies the car behind a vehicle entry, which can be pointed at another car.
func (v Vehicle) Target() string {
	if vin := normaliseVIN(v.VIN); vin != "" {
		return v.ID + "|" + vin
	}
	return v.ID + "|" + v.TeslaVehicleID
}
