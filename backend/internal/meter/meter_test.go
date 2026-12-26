package meter

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/testkit"
)

type object = map[string]any

const ip = "192.168.1.20"

func mainMeter(channels ...int) Main {
	return Main{Type: settings.MeterShellyEM, Host: ip, Channels: channels}
}

func reader(status int, body any) (*Reader, *testkit.Net) {
	network := &testkit.Net{}
	network.Always(status, body)
	return NewReader(network), network
}

func TestMainMeterSumsItsChannels(t *testing.T) {
	t.Parallel()
	r, network := reader(200, testkit.Emeters(1000, 500, 7))
	for _, c := range []struct {
		channels []int
		want     float64
	}{{nil, 1500}, {[]int{0, 1}, 1500}, {[]int{0, 2}, 1007}} {
		if got, err := r.Consumption(mainMeter(c.channels...)); err != nil || got.Watts != c.want || got.Fault != "" {
			t.Error(got, err)
		}
	}
	if sent := network.Sent(); sent[0].URL != "http://"+ip+"/status/" {
		t.Error(sent)
	}
	if _, err := r.Consumption(Main{Type: settings.MeterShellyEM, Host: "fd00::1"}); err != nil {
		t.Error(err)
	}
	if sent := network.Sent(); sent[0].URL != "http://[fd00::1]/status/" {
		t.Error(sent)
	}
}

func TestUnusableMainMeterRepliesAreErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		body   any
		code   string
	}{
		{200, object{}, "bad_response"}, {200, []any{}, "bad_response"}, {200, "not json", "bad_response"},
		{200, object{"emeters": []any{}}, "bad_response"}, {200, object{"emeters": nil}, "bad_response"},
		{200, object{"emeters": []any{"x"}}, "bad_response"},
		{200, object{"emeters": []any{object{"is_valid": true}}}, "bad_response"},
		{200, object{"emeters": []any{object{"power": nil}}}, "bad_response"},
		{500, object{}, "unreachable"}, {401, object{}, "auth_required"},
	} {
		r, _ := reader(c.status, c.body)
		if got, err := r.Consumption(mainMeter(0)); err == nil || Code(err) != c.code {
			t.Errorf("%d %v: %v %v", c.status, c.body, got, err)
		}
	}
	r, network := reader(200, testkit.Emeters(9000, 100))
	if _, err := r.Consumption(mainMeter(0, 1, 2)); Code(err) != "channel_missing" {
		t.Error(err)
	}
	network.Down()
	if _, err := r.Consumption(mainMeter(0)); Code(err) != "unreachable" || !strings.Contains(err.Error(), "unreachable") {
		t.Error(err)
	}
	if _, err := r.Consumption(Main{Type: "other"}); err == nil || Code(err) != "bad_response" {
		t.Error(err)
	}
}

func TestMainMeterRedirects(t *testing.T) {
	t.Parallel()
	r, network := reader(200, nil)
	redirect := func(location string) {
		network.Answer(func(sent testkit.Sent) testkit.Reply {
			if strings.HasSuffix(sent.URL, "/moved") {
				return testkit.Reply{Body: testkit.Emeters(5, 5)}
			}
			return testkit.Reply{Status: 302, Location: location}
		})
	}
	redirect("/moved")
	if got, err := r.Consumption(mainMeter()); err != nil || got.Watts != 10 {
		t.Error(got, err)
	}
	redirect("http://169.254.169.254/moved")
	network.Sent()
	if _, err := r.Consumption(mainMeter()); err == nil || len(network.Sent()) != 1 {
		t.Error("the redirect was followed", err)
	}
}

func source(kind string, channels ...int) settings.Source {
	return settings.Source{Enabled: true, Type: kind, IP: ip, Channels: channels}
}

func TestSources(t *testing.T) {
	t.Parallel()
	inverted := source(settings.MeterShellyEM, 0, 2)
	inverted.Invert = true
	for _, c := range []struct {
		source settings.Source
		body   any
		want   float64
		path   string
	}{
		{inverted, testkit.Emeters(-100, 9, -50), 150, "/status"},
		{source(settings.MeterShellyGen2EM1, 1), object{"id": 1, "act_power": 951.2}, 951.2, "/rpc/EM1.GetStatus?id=1"},
		{
			source(settings.MeterShellyGen2EM, 0, 1, 2),
			object{"a_act_power": 100, "b_act_power": -20.5, "c_act_power": 5}, 84.5, "/rpc/EM.GetStatus?id=0",
		},
		{source(settings.MeterShellyGen2EM, 0), object{
			"a_act_power": 100, "b_act_power": 5, "b_errors": []any{"out_of_range:current"}, "errors": []any{"phase_sequence"},
		}, 100, "/rpc/EM.GetStatus?id=0"},
	} {
		r, network := reader(200, c.body)
		if got, err := r.Source(c.source); err != nil || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%+v: %v %v", c.source, got, err)
		}
		if sent := network.Sent(); len(sent) != 1 || sent[0].URL != "http://"+ip+c.path {
			t.Error(sent)
		}
	}
}

func TestAFaultIsNeverANumber(t *testing.T) {
	t.Parallel()
	const em, em1, em3 = settings.MeterShellyEM, settings.MeterShellyGen2EM1, settings.MeterShellyGen2EM
	emeter := func(fields object) object { return object{"emeters": []any{fields}} }
	errs := func(text string) []any { return []any{text} }
	for _, c := range []struct {
		kind   string
		body   any
		status int
		code   string
	}{
		{em, emeter(object{"power": 5, "is_valid": false}), 200, "channel_invalid"},
		{em, emeter(object{"power": nil}), 200, "channel_invalid"},
		{em, emeter(object{"power": true}), 200, "channel_invalid"},
		{em, `{"emeters":[{"power":1e999}]}`, 200, "channel_invalid"},
		{em, `{"emeters":[{"power":NaN}]}`, 200, "bad_response"},
		{em, object{"emeters": []any{}}, 200, "bad_response"},
		{em, object{}, 200, "bad_response"}, {em, []any{}, 200, "bad_response"}, {em, "x", 200, "bad_response"},
		{em, object{}, 401, "auth_required"}, {em, object{}, 302, "bad_response"}, {em, object{}, 404, "channel_missing"},
		{em1, object{"code": -105, "message": "x"}, 500, "channel_missing"},
		{em1, object{"error": object{"code": -105}}, 200, "channel_missing"},
		{em1, object{"errors": errs("power_meter_failure")}, 200, "channel_invalid"},
		{em1, object{}, 200, "bad_response"},
		{em1, object{"act_power": 0, "errors": errs("ct_type_not_set")}, 200, "channel_invalid"},
		{em1, object{"act_power": 9, "errors": errs("out_of_range:current")}, 200, "channel_invalid"},
		{em3, object{"errors": errs("power_meter_failure")}, 200, "channel_invalid"},
		{em3, object{"a_act_power": nil}, 200, "channel_invalid"}, {em3, object{}, 200, "bad_response"},
		{em3, object{"a_act_power": 0, "errors": errs("ct_type_not_set")}, 200, "channel_invalid"},
		{em3, object{"a_act_power": 9, "a_errors": errs("out_of_range:active_power")}, 200, "channel_invalid"},
		{em3, object{}, 500, "bad_response"},
	} {
		r, _ := reader(c.status, c.body)
		if got, err := r.Source(source(c.kind, 0)); err == nil || Code(err) != c.code {
			t.Errorf("%s %d %v: %v %v", c.kind, c.status, c.body, got, err)
		}
	}
	r, network := reader(200, testkit.Emeters(1))
	if _, err := r.Source(source(em, 1)); Code(err) != "channel_missing" {
		t.Error(err)
	}
	network.Answer(func(testkit.Sent) testkit.Reply { return testkit.Reply{Err: errors.New("secret detail")} })
	if _, err := r.Source(source(em, 0)); Code(err) != "unreachable" {
		t.Error(err)
	}
}

func TestProbeOfADeviceWithoutChannels(t *testing.T) {
	t.Parallel()
	r, _ := reader(404, object{})
	if got, err := r.Probe(settings.MeterShellyGen2EM1, ip); Code(err) != "channel_missing" {
		t.Error(got, err)
	}
	if got, err := Gen1Readings(nil); err == nil {
		t.Error(got)
	}
}

// hanging is a meter that accepts the connection and never answers.
type hanging struct{}

func (hanging) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestAMeterThatNeverAnswersIsGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := NewReader(hanging{}).Consumption(Main{Type: settings.MeterShellyEM, Host: "10.0.0.1", Channels: []int{0}})
		if Code(err) != "unreachable" || time.Since(start) != mainTimeout {
			t.Error(err, time.Since(start))
		}
	})
}
