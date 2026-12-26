// Package tesla talks to the Tesla Fleet API and to the tesla-http-proxy sidecar.
package tesla

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

const (
	TokenURL     = "https://fleet-auth.prd.vn.cloud.tesla.com/oauth2/v3/token"
	AuthorizeURL = "https://auth.tesla.com/oauth2/v3/authorize"
	Scopes       = "openid offline_access vehicle_device_data vehicle_cmds vehicle_charging_cmds"

	attempts   = 5
	retryDelay = 5 * time.Second
	// retryBudget stops trying again when the attempts themselves take long.
	retryBudget = 30 * time.Second
	maxReply    = 10 << 20
)

// NewTransport opens a connection for each request. A kept one that died without notice, such
// as after a router restart, would make every retry of a command fail as well.
func NewTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return transport
}

var fleetURLs = map[string]string{
	"eu": "https://fleet-api.prd.eu.vn.cloud.tesla.com",
	"na": "https://fleet-api.prd.na.vn.cloud.tesla.com",
	"ap": "https://fleet-api.prd.ap.vn.cloud.tesla.com",
}

// Audience returns the Fleet API address of a region, the European one if it is unknown.
func Audience(region string) string {
	if address, ok := fleetURLs[region]; ok {
		return address
	}
	return fleetURLs["eu"]
}

// Error is a failed call, with the status that the API of this app answers for it.
type Error struct {
	Status int
	Detail string

	// upstream is the status that Tesla sent, 0 without a usable answer.
	upstream int
}

func (e *Error) Error() string { return e.Detail }

// Status returns the status of a Tesla error, or 502 for any other error.
func Status(err error) int {
	var teslaErr *Error
	if errors.As(err, &teslaErr) {
		return teslaErr.Status
	}
	return http.StatusBadGateway
}

// Client makes the requests. ProxyURL, when not nil, replaces the proxy of every vehicle.
// Verbose logs what Tesla answers about a car, but never the answers that have tokens.
type Client struct {
	Fleet    http.RoundTripper
	Proxy    http.RoundTripper
	ProxyURL *string
	// Sleep returns false when the app is stopping.
	Sleep   func(time.Duration) bool
	Log     *logging.Logger
	Verbose bool
	// Context, when set, cancels the requests about cars when the app stops. Exchanging tokens
	// goes on, because Tesla may have spent the old ones already.
	Context context.Context
	// Unauthorised, when set, hears of each car whose access token was refused.
	Unauthorised func()
}

// NewClient presents the certificate files to the proxy. It does not verify the proxy's own
// certificate: that one is self-signed, on a private network, and its name does not match.
func NewClient(certFile, keyFile string, proxyURL *string, log *logging.Logger, verbose bool) *Client {
	proxy := NewTransport()
	proxy.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			pair, err := tls.LoadX509KeyPair(certFile, keyFile)
			return &pair, err
		},
	}
	return &Client{
		Fleet: NewTransport(), Proxy: proxy, ProxyURL: proxyURL,
		Sleep: func(wait time.Duration) bool { time.Sleep(wait); return true }, Log: log, Verbose: verbose,
	}
}

type call struct {
	ctx       context.Context
	method    string
	url       string
	token     string
	mime      string
	body      []byte
	timeout   time.Duration
	transport http.RoundTripper
}

func (c *Client) do(request call) (any, int, error) {
	if request.ctx == nil {
		request.ctx = context.Background()
	}
	r, err := http.NewRequestWithContext(request.ctx, request.method, request.url, bytes.NewReader(request.body))
	if err != nil {
		return nil, 0, err
	}
	if request.token != "" {
		r.Header.Set("Authorization", "Bearer "+request.token)
	}
	if request.mime != "" {
		r.Header.Set("Content-Type", request.mime)
	}
	client := http.Client{
		Transport: request.transport, Timeout: request.timeout,
		// Following one could take the token to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(r)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest {
		return nil, 0, fmt.Errorf("unexpected redirect (%d) for url: %s", response.StatusCode, request.url)
	}
	if response.StatusCode >= http.StatusBadRequest {
		side := "Client"
		if response.StatusCode >= http.StatusInternalServerError {
			side = "Server"
		}
		reason := strings.TrimSpace(strings.TrimPrefix(response.Status, strconv.Itoa(response.StatusCode)))
		return nil, response.StatusCode, fmt.Errorf("%d %s Error: %s for url: %s",
			response.StatusCode, side, reason, request.url)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, maxReply))
	if err != nil {
		return nil, 0, err
	}
	data, err := jsonx.Decode(content)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid JSON in the reply: %w", err)
	}
	return data, response.StatusCode, nil
}

// PostToken sends a form to a Tesla token endpoint and returns the answer.
func (c *Client) PostToken(address string, form url.Values) (map[string]any, error) {
	data, _, err := c.do(call{
		method: http.MethodPost, url: address, mime: "application/x-www-form-urlencoded",
		body: []byte(form.Encode()), timeout: 20 * time.Second, transport: c.Fleet,
	})
	return jsonx.Object(data), err
}

// Car is one vehicle and the credentials to reach it.
type Car struct {
	client  *Client
	vehicle settings.Vehicle
}

func (c *Client) Car(vehicle settings.Vehicle) *Car { return &Car{client: c, vehicle: vehicle} }

func (c *Car) proxyURL() string {
	if c.client.ProxyURL != nil {
		return *c.client.ProxyURL
	}
	return c.vehicle.TeslaHTTPProxy
}

// isFleetURL compares the whole address: one that only starts like Tesla's can lead to another
// server.
func isFleetURL(address string) bool {
	for _, fleet := range fleetURLs {
		if strings.TrimRight(address, "/") == fleet {
			return true
		}
	}
	return false
}

func (c *Car) fleetURL() string {
	if proxy := c.proxyURL(); isFleetURL(proxy) {
		return strings.TrimRight(proxy, "/")
	}
	return Audience(c.vehicle.Region)
}

func (c *Car) proxyTransport() http.RoundTripper {
	if isFleetURL(c.proxyURL()) {
		return c.client.Fleet
	}
	return c.client.Proxy
}

func (c *Car) send(label string, request call) (map[string]any, error) {
	request.token, request.ctx = c.vehicle.TeslaAccessToken, c.client.Context
	data, status, err := c.client.do(request)
	if err == nil {
		if c.client.Verbose {
			c.client.Log.Debugf("%s: %v", label, data)
		}
		return jsonx.Object(data), nil
	}
	failure := &Error{
		Status: status, upstream: status,
		Detail: fmt.Sprintf("%s failed for vehicle %s: %v", label, c.vehicle.TeslaVehicleID, err),
	}
	if status == http.StatusRequestTimeout {
		c.client.Log.Debugf("%s", failure.Detail)
	} else {
		c.client.Log.Errorf("%s", failure.Detail)
	}
	if status == http.StatusUnauthorized && c.client.Unauthorised != nil {
		c.client.Unauthorised()
	}
	// A 401 to our own client means its dashboard credentials are wrong.
	if status == 0 || status == http.StatusUnauthorized {
		failure.Status = http.StatusBadGateway
	}
	return nil, failure
}

// passing reports whether a failure may be gone at the next attempt. A car that is asleep or a
// refused token stays that way.
func passing(err error) bool {
	var failure *Error
	return errors.As(err, &failure) &&
		(failure.upstream == 0 || failure.upstream == http.StatusTooManyRequests ||
			failure.upstream >= http.StatusInternalServerError)
}

func (c *Car) retry(label string, request call) (data map[string]any, err error) {
	start := time.Now()
	for attempt := range attempts {
		if attempt > 0 && (time.Since(start) > retryBudget || !c.client.Sleep(retryDelay)) {
			return nil, err
		}
		if data, err = c.send(label, request); err == nil || !passing(err) {
			return data, err
		}
	}
	return nil, err
}

func missing(detail string) error { return &Error{Status: http.StatusBadRequest, Detail: detail} }

// List returns the vehicles of the Tesla account. It asks the Fleet API directly, which needs
// no command signing. A person waits for the answer, so it is asked only once.
func (c *Car) List() (any, error) {
	c.client.Log.Infof("Requesting vehicle list from Tesla API.")
	data, err := c.send("get_vehicles", call{
		method: http.MethodGet, url: c.fleetURL() + "/api/1/vehicles",
		timeout: 20 * time.Second, transport: c.client.Fleet,
	})
	if err != nil {
		return nil, err
	}
	if vehicles, present := data["response"]; present {
		return vehicles, nil
	}
	return []any{}, nil
}

// Data is the part of the telemetry the app uses, as Tesla sent it.
type Data struct {
	State   any
	Charge  map[string]any
	Climate map[string]any
}

// Charging returns the measured amps of a car that is online and charging.
func (d Data) Charging() (float64, bool) {
	if d.State != "online" || d.Charge["charging_state"] != "Charging" {
		return 0, false
	}
	return jsonx.LooseNumber(d.Charge["charger_actual_current"])
}

func (c *Car) Data() (Data, error) {
	id := c.vehicle.TeslaVehicleID
	if id == "" {
		return Data{}, missing("teslaVehicleId is not set on this vehicle config")
	}
	c.client.Log.Infof("Requesting data for vehicle %s.", id)
	reply, err := c.retry("get_vehicle_data", call{
		method: http.MethodGet, url: c.proxyURL() + "/api/1/vehicles/" + id + "/vehicle_data",
		timeout: 20 * time.Second, transport: c.proxyTransport(),
	})
	if err != nil {
		return Data{}, err
	}
	data := jsonx.Object(reply["response"])
	return Data{
		State:   data["state"],
		Charge:  jsonx.Object(data["charge_state"]),
		Climate: jsonx.Object(data["climate_state"]),
	}, nil
}

// command addresses the car by VIN, because the proxy rejects the numeric Fleet API ids.
func (c *Car) command(name string, payload map[string]any) (call, error) {
	id := c.vehicle.VIN
	if id == "" {
		id = c.vehicle.TeslaVehicleID
	}
	if id == "" {
		return call{}, missing("Neither vin nor teslaVehicleId is set on this vehicle config")
	}
	body, err := jsonx.Marshal(payload, "")
	return call{
		method: http.MethodPost, url: c.proxyURL() + "/api/1/vehicles/" + id + "/command/" + name,
		mime: "application/json", body: body, timeout: 10 * time.Second, transport: c.proxyTransport(),
	}, err
}

// alreadyDone maps commands to the reason a car gives when it is in the requested state already.
var alreadyDone = map[string]string{
	"charge_start": "is_charging",
	"charge_stop":  "not_charging",
}

// refusal finds a command that the car rejected: Tesla answers those with HTTP 200 and a
// false result, typically when the car is asleep or unreachable.
func (c *Car) refusal(name string, reply map[string]any) error {
	result := jsonx.Object(reply["response"])
	if result["result"] != false {
		return nil
	}
	reason := "no reason given"
	if jsonx.Truthy(result["reason"]) {
		reason = fmt.Sprint(result["reason"])
	}
	if done, ok := alreadyDone[name]; ok && strings.HasSuffix(reason, done) {
		c.client.Log.Infof("Vehicle needed no %s: %s", name, reason)
		return nil
	}
	detail := fmt.Sprintf("Vehicle rejected %s: %s", name, reason)
	c.client.Log.Errorf("%s", detail)
	return &Error{Status: http.StatusConflict, Detail: detail}
}

// SetAmpLimit is for overload handling: failed requests are tried again, but a refusal by the
// car is returned at once, so that it does not hold up the other cars.
func (c *Car) SetAmpLimit(amps int) error {
	request, err := c.command("set_charging_amps", map[string]any{"charging_amps": amps})
	if err != nil {
		return err
	}
	c.client.Log.Infof("Setting charge limit → %dA for vehicle %s.", amps, c.vehicle.TeslaVehicleID)
	reply, err := c.retry("set_charge_amp_limit", request)
	if err != nil {
		return err
	}
	return c.refusal("set_charging_amps", reply)
}

// Command sends a command on behalf of a person, who should hear of a failure at once.
func (c *Car) Command(name string, payload map[string]any) error {
	request, err := c.command(name, payload)
	if err != nil {
		return err
	}
	c.client.Log.Infof("Sending command %s to vehicle %s.", name, c.vehicle.TeslaVehicleID)
	reply, err := c.send(name, request)
	if err != nil {
		return err
	}
	return c.refusal(name, reply)
}

func (c *Car) SetChargingAmps(amps int) error {
	return c.Command("set_charging_amps", map[string]any{"charging_amps": amps})
}

// Wake asks Tesla to wake the car and returns the state it reports, before the car is awake.
// It goes directly to the Fleet API, so it works while the proxy is down.
func (c *Car) Wake() (any, error) {
	id := c.vehicle.TeslaVehicleID
	if id == "" {
		return nil, missing("teslaVehicleId is not set on this vehicle config")
	}
	c.client.Log.Infof("Waking vehicle %s.", id)
	reply, err := c.send("wake_up", call{
		method: http.MethodPost, url: c.fleetURL() + "/api/1/vehicles/" + id + "/wake_up",
		timeout: 15 * time.Second, transport: c.client.Fleet,
	})
	return jsonx.Object(reply["response"])["state"], err
}

// RefreshToken exchanges the refresh token for a new pair of tokens.
func (c *Car) RefreshToken(region string) (access, refresh string, err error) {
	reply, err := c.client.PostToken(TokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {c.vehicle.TeslaClientID},
		"refresh_token": {c.vehicle.TeslaRefreshToken},
		"audience":      {Audience(region)},
	})
	if err != nil {
		return "", "", err
	}
	access, _ = reply["access_token"].(string)
	refresh, _ = reply["refresh_token"].(string)
	if access == "" || refresh == "" {
		return "", "", errors.New("missing tokens in Tesla refresh response")
	}
	return access, refresh, nil
}
