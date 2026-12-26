// Package energy checks the meter settings and combines the readings into the energy flow
// that the dashboard shows.
package energy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/meter"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

var (
	hostname = regexp.MustCompile(`^[A-Za-z0-9-]{1,63}(\.[A-Za-z0-9-]{1,63})*$`)

	reserved = prefixes(
		"240.0.0.0/4", "::/8", "100::/8", "200::/7", "400::/6", "800::/5", "1000::/4", "4000::/3",
		"6000::/3", "8000::/3", "a000::/3", "c000::/3", "e000::/4", "f000::/5", "f800::/6", "fe00::/9",
	)
)

func prefixes(texts ...string) []netip.Prefix {
	list := make([]netip.Prefix, len(texts))
	for i, text := range texts {
		list[i] = netip.MustParsePrefix(text)
	}
	return list
}

// DeviceIP returns the normalised address, or an error when the app must not poll it.
func DeviceIP(value string) (string, error) {
	addr, err := netip.ParseAddr(value)
	if err != nil || addr.Zone() != "" {
		return "", settings.Problemf("Invalid IP address: %s", value)
	}
	checked := addr.Unmap()
	if checked.IsLoopback() || checked.IsLinkLocalUnicast() || checked.IsMulticast() || checked.IsUnspecified() ||
		slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(checked) }) {
		return "", settings.Problemf("IP %s is not allowed.", value)
	}
	return addr.String(), nil
}

// Checker validates meter settings, asking the main meter and the DNS when it has to.
type Checker struct {
	Meter   *meter.Reader
	Log     *logging.Logger
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

func NewChecker(reader *meter.Reader, log *logging.Logger) *Checker {
	return &Checker{Meter: reader, Log: log, Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}}
}

func (c *Checker) mainHost(host string) error {
	if _, err := netip.ParseAddr(host); err == nil {
		_, err := DeviceIP(host)
		return err
	}
	if len(host) > 253 || !hostname.MatchString(host) {
		return settings.Problemf("Invalid main meter address: %s", host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addresses, err := c.Resolve(ctx, host)
	if err != nil {
		c.Log.Debugf("Could not resolve %s: %v", host, err)
		return nil
	}
	for _, address := range addresses {
		address = address.WithZone("")
		if address.Is6() && !address.Is4In6() && address.IsLinkLocalUnicast() {
			continue
		}
		if _, err := DeviceIP(address.String()); err != nil {
			return err
		}
	}
	return nil
}

// NewTransport checks the address behind a host name at each connection, because the name may
// lead to another one than when it was saved.
func NewTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	open := net.Dialer{Timeout: 5 * time.Second}
	checked := open
	checked.Control = func(_, address string, _ syscall.RawConn) error {
		target, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		_, err = DeviceIP(target.Addr().WithZone("").String())
		return err
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if _, err := netip.ParseAddr(host); err == nil {
			return open.DialContext(ctx, network, address)
		}
		return checked.DialContext(ctx, network, address)
	}
	return transport
}

func normaliseHost(host string) string {
	host = strings.TrimSpace(host)
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String()
	}
	return strings.ToLower(host)
}

func checkSource(cfg settings.System, field settings.SourceField) error {
	source := cfg.Source(field.Name)
	if source.IP != "" || source.Enabled {
		if _, err := DeviceIP(source.IP); err != nil {
			return err
		}
	}
	if err := settings.ValidateChannels(source.Channels, field.Label); err != nil {
		return err
	}
	return checkOverlap(cfg, field)
}

func checkOverlap(cfg settings.System, field settings.SourceField) error {
	source := cfg.Source(field.Name)
	if !source.Enabled {
		return nil
	}
	host := normaliseHost(source.IP)
	claim := func(name, otherIP string, channels []int) error {
		var shared []string
		for _, channel := range slices.Sorted(slices.Values(source.Channels)) {
			if slices.Contains(channels, channel) {
				shared = append(shared, strconv.Itoa(channel+1))
			}
		}
		if shared == nil || normaliseHost(otherIP) != host {
			return nil
		}
		return settings.Problemf("%s: channel %s on %s is already used by %s.",
			field.Label, strings.Join(shared, ", "), host, name)
	}
	if err := claim("the main meter", cfg.EnergyMonitorIP, cfg.EnergyMonitorChannels); err != nil {
		return err
	}
	for _, other := range settings.SourceFields {
		if source := cfg.Source(other.Name); other != field && source.Enabled {
			if err := claim(strings.ToLower(other.Label), source.IP, source.Channels); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckUpdate validates next when the update touches any metering field. A source that is not
// being updated is only checked for overlaps, so one broken by hand cannot block changes to
// the main meter.
func (c *Checker) CheckUpdate(next, previous settings.System, updated map[string]any) error {
	relevant := false
	for _, name := range []string{"energyMonitorIp", "energyMonitorChannels", "solarSource", "batterySource"} {
		_, present := updated[name]
		relevant = relevant || present
	}
	if relevant {
		if err := settings.ValidateChannels(next.EnergyMonitorChannels, "Main meter"); err != nil {
			return err
		}
		for _, field := range settings.SourceFields {
			check := checkOverlap
			if _, present := updated[field.Name]; present {
				check = checkSource
			}
			if err := check(next, field); err != nil {
				return err
			}
		}
	}
	return c.checkMain(next, previous)
}

// checkMain asks a changed main meter for its channels before anything is saved. If the device
// cannot be reached only the default channels are accepted, so setup still works offline.
func (c *Checker) checkMain(next, previous settings.System) error {
	main := meter.MainOf(next)
	if main.Equal(meter.MainOf(previous)) || main.Host == "" {
		return nil
	}
	if main.Host != previous.EnergyMonitorIP {
		if err := c.mainHost(main.Host); err != nil {
			return err
		}
	}
	_, err := c.Meter.Consumption(main)
	if err == nil {
		return nil
	}
	var problem settings.Problem
	if errors.As(err, &problem) {
		return problem
	}
	if meter.Code(err) == "channel_missing" {
		return settings.Problemf("Main meter: %s does not have every selected channel. "+
			"Overload protection would stop working.", main.Host)
	}
	if !slices.Equal(main.Channels, settings.DefaultChannels()) {
		return settings.Problemf("Main meter: could not read %s to check the selected channels, "+
			"so nothing was saved.", main.Host)
	}
	c.Log.Warnf("Main meter saved without being checked: %v", err)
	return nil
}
