// Package meter reads power from Shelly energy meters.
package meter

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	mainTimeout   = 10 * time.Second
	sourceTimeout = 5 * time.Second
	maxReply      = 1 << 20

	rpcNotFound = "-105"
)

// Error means that a meter could not be read. Code is safe to show to API clients.
type Error struct {
	Code   string
	Detail string
}

func (e *Error) Error() string {
	return strings.TrimSpace("Error getting consumption: " + e.Code + " " + e.Detail)
}

// Code returns the short code of a meter error, or "bad_response" for any other error.
func Code(err error) string {
	var meterErr *Error
	if errors.As(err, &meterErr) {
		return meterErr.Code
	}
	return "bad_response"
}

func failure(code, detail string) error { return &Error{Code: code, Detail: detail} }

// Reader asks the meters. A redirect is never followed to another address, because only the
// original one was checked; sources do not follow any.
type Reader struct {
	main   *http.Client
	source *http.Client
}

func NewReader(transport http.RoundTripper) *Reader {
	return &Reader{
		main: &http.Client{
			Transport: transport, Timeout: mainTimeout,
			CheckRedirect: func(next *http.Request, via []*http.Request) error {
				if len(via) >= 10 || next.URL.Host != via[0].URL.Host {
					return errors.New("redirect refused")
				}
				return nil
			},
		},
		source: &http.Client{
			Transport: transport, Timeout: sourceTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func urlHost(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil && addr.Is6() {
		return "[" + host + "]"
	}
	return host
}

func get(client *http.Client, url string) (int, any, error) {
	response, err := client.Get(url)
	if err != nil {
		return 0, nil, failure("unreachable", err.Error())
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReply))
	if err != nil {
		return 0, nil, failure("unreachable", err.Error())
	}
	if response.StatusCode == http.StatusUnauthorized {
		return 0, nil, failure("auth_required", "")
	}
	data, err := jsonx.Decode(body)
	if err != nil {
		return response.StatusCode, nil, failure("bad_response", err.Error())
	}
	return response.StatusCode, data, nil
}

// Emeters returns the channels of a Shelly EM as the device reports them.
func (r *Reader) Emeters(host string) ([]any, error) {
	status, data, err := get(r.main, "http://"+urlHost(host)+"/status/")
	if status >= http.StatusBadRequest {
		return nil, failure("unreachable", http.StatusText(status))
	}
	if err != nil {
		return nil, err
	}
	emeters, _ := jsonx.Object(data)["emeters"].([]any)
	for _, emeter := range emeters {
		if _, ok := emeter.(map[string]any); !ok {
			emeters = nil
			break
		}
	}
	if len(emeters) == 0 {
		return nil, failure("bad_response", "reply has no emeters")
	}
	return emeters, nil
}

// Main identifies the main meter and its channels. Address and channels always come from one
// settings snapshot, so new channels are never applied to the previous device.
type Main struct {
	Type     string
	Host     string
	Channels []int
}

func MainOf(cfg settings.System) Main {
	return Main{Type: cfg.EnergyMonitorType, Host: cfg.EnergyMonitorIP, Channels: cfg.EnergyMonitorChannels}
}

func (m Main) Equal(other Main) bool {
	return m.Type == other.Type && m.Host == other.Host && slices.Equal(m.Channels, other.Channels)
}

// CheckType refuses a meter type the app cannot read.
func (m Main) CheckType() error {
	if m.Type != settings.MeterShellyEM {
		return settings.Problemf("Invalid implementation type: %s", m.Type)
	}
	return nil
}

// Consumption is the grid draw of the home. A channel the device flags as invalid is still
// counted, so that an overload seen on the others is acted on, but it sets Fault.
type Consumption struct {
	Watts float64
	Fault string
}

func (r *Reader) Consumption(m Main) (Consumption, error) {
	if err := m.CheckType(); err != nil {
		return Consumption{}, err
	}
	emeters, err := r.Emeters(m.Host)
	if err != nil {
		return Consumption{}, err
	}
	channels := m.Channels
	if len(channels) == 0 {
		channels = settings.DefaultChannels()
	}
	var total Consumption
	for _, channel := range channels {
		label := "channel " + strconv.Itoa(channel+1)
		if channel < 0 || channel >= len(emeters) {
			return Consumption{}, failure("channel_missing", label)
		}
		emeter := jsonx.Object(emeters[channel])
		watts, ok := jsonx.Number(emeter["power"])
		if !ok {
			return Consumption{}, failure("bad_response", label+" has no power")
		}
		if !isValid(emeter) {
			total.Fault = "channel_invalid"
		}
		total.Watts += watts
	}
	return total, nil
}

func isValid(emeter map[string]any) bool {
	flag, present := emeter["is_valid"]
	return !present || jsonx.Truthy(flag)
}

func (r *Reader) sourceJSON(ip, path string) (map[string]any, error) {
	status, data, err := get(r.source, "http://"+urlHost(ip)+path)
	if status == http.StatusNotFound {
		return nil, failure("channel_missing", "")
	}
	if err != nil {
		return nil, err
	}
	object := jsonx.Object(data)
	code := object["code"]
	if rpcError, ok := object["error"].(map[string]any); ok {
		code = rpcError["code"]
	}
	if number, ok := code.(interface{ String() string }); ok && number.String() == rpcNotFound {
		return nil, failure("channel_missing", "")
	}
	if status != http.StatusOK || object == nil {
		return nil, failure("bad_response", "")
	}
	return object, nil
}

func watts(value any) *float64 {
	if number, ok := jsonx.Number(value); ok {
		return &number
	}
	return nil
}

// Gen1Readings returns the watts of each Gen1 channel, nil where the meter reports a fault.
func Gen1Readings(emeters []any) ([]*float64, error) {
	if len(emeters) == 0 {
		return nil, failure("bad_response", "")
	}
	readings := make([]*float64, len(emeters))
	for i, item := range emeters {
		if emeter, ok := item.(map[string]any); ok && isValid(emeter) {
			readings[i] = watts(emeter["power"])
		}
	}
	return readings, nil
}

func (r *Reader) em1(ip string, channel int) (*float64, error) {
	data, err := r.sourceJSON(ip, "/rpc/EM1.GetStatus?id="+strconv.Itoa(channel))
	if err != nil {
		return nil, err
	}
	if jsonx.Truthy(data["errors"]) {
		return nil, nil
	}
	power, present := data["act_power"]
	if !present {
		return nil, failure("bad_response", "")
	}
	return watts(power), nil
}

func onlyHarmless(raw any) bool {
	if !jsonx.Truthy(raw) {
		return true
	}
	list, ok := raw.([]any)
	return ok && !slices.ContainsFunc(list, func(item any) bool { return item != "phase_sequence" })
}

func (r *Reader) triphase(ip string) ([]*float64, error) {
	data, err := r.sourceJSON(ip, "/rpc/EM.GetStatus?id=0")
	if err != nil {
		return nil, err
	}
	readings := make([]*float64, 3)
	if !onlyHarmless(data["errors"]) {
		return readings, nil
	}
	found := false
	for i, phase := range []string{"a", "b", "c"} {
		power, present := data[phase+"_act_power"]
		found = found || present
		if !jsonx.Truthy(data[phase+"_errors"]) {
			readings[i] = watts(power)
		}
	}
	if !found {
		return nil, failure("bad_response", "")
	}
	return readings, nil
}

// Probe returns the watts of every channel the device has.
func (r *Reader) Probe(meterType, ip string) ([]*float64, error) {
	switch meterType {
	case settings.MeterShellyGen2EM:
		return r.triphase(ip)
	case settings.MeterShellyGen2EM1:
		var readings []*float64
		for channel := range settings.MaxChannels {
			reading, err := r.em1(ip, channel)
			if channel > 0 && err != nil && Code(err) == "channel_missing" {
				break
			}
			if err != nil {
				return nil, err
			}
			readings = append(readings, reading)
		}
		return readings, nil
	}
	data, err := r.sourceJSON(ip, "/status")
	if err != nil {
		return nil, err
	}
	emeters, _ := data["emeters"].([]any)
	return Gen1Readings(emeters)
}

// Source returns the summed power of a solar or battery source, with Invert applied.
func (r *Reader) Source(source settings.Source) (float64, error) {
	var all []*float64
	if source.Type != settings.MeterShellyGen2EM1 {
		var err error
		if all, err = r.Probe(source.Type, source.IP); err != nil {
			return 0, err
		}
		if slices.Max(source.Channels) >= len(all) {
			return 0, failure("channel_missing", "")
		}
	}
	total := 0.0
	for _, channel := range source.Channels {
		var reading *float64
		if all != nil {
			reading = all[channel]
		} else {
			var err error
			if reading, err = r.em1(source.IP, channel); err != nil {
				return 0, err
			}
		}
		if reading == nil {
			return 0, failure("channel_invalid", "")
		}
		total += *reading
	}
	if source.Invert {
		return -total, nil
	}
	return total, nil
}
