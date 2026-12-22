# Solar and home battery

The dashboard can show solar panels and a home battery next to the grid and the
car. Both are optional, and both are **display only**: overload protection uses
the main meter alone and never reads these sources.

## What you need

A current clamp on the solar inverter's circuit, the battery's circuit, or both,
connected to one of these meters:

| Meter type in Settings | Devices | Channels |
|---|---|---|
| `shelly_em` | Shelly EM, Shelly 3EM (Gen1) | 1–2, or 1–3 on the 3EM |
| `shelly_gen2_em1` | Shelly Pro EM, Shelly Pro 3EM in *monophase* profile | One per clamp |
| `shelly_gen2_em` | Shelly Pro 3EM in *triphase* profile (its default) | 1, 2, 3 = phases A, B, C |

The main meter itself still has to be a `shelly_em` device.

Password-protected meters are not supported and show *Meter is password
protected*. The configuration API has no login, so the app does not store device
passwords.

## Check your main meter first

By default the app adds channels 1 and 2 of the main meter together and treats
the sum as your home's draw from the grid. If one of those clamps is on a solar
or battery circuit, that sum is wrong and **so is overload protection**.

In **Settings → Energy Monitor**, or in step 7 of the setup wizard, untick every channel that is not on the grid
supply. The app reads the meter before saving and refuses channels it does not
have. If the meter cannot be reached, only the default channels 1 and 2 are
accepted. The change applies from the next reading, including in an overload
session that is already running. A three-phase supply on a Shelly
3EM needs all three ticked; the total is still converted to amps with one
voltage, as before.

The main meter must sit at the grid connection and read **positive when
importing**. It has no invert option, because overload protection depends on
that sign: if it reads backwards, turn the clamp around.

## Add a source

1. Open **Settings → Solar & Battery** and tick *Solar* or *Home battery*. The
   same options are in step 7 of the setup wizard, where you can skip them.
2. Choose the meter type and enter its IP address. It can be the same device as
   the main meter.
3. Press **Read channels** to see what each clamp measures now, then tick the
   channel to use. Several channels are added together.
4. If the sign is wrong, tick **Invert sign**.
5. Save.

A channel can have only one job. Saving is refused if a source uses a channel
that already belongs to the main meter or to the other source. The check
compares IP addresses, so it cannot spot an overlap if the main meter was
entered as a hostname.

## Signs

| Reading | Positive | Negative |
|---|---|---|
| Grid | Importing | Exporting |
| Solar | Generating | Drawing power, such as a few watts at night |
| Battery | Discharging | Charging |

**Home** is calculated, not measured: `grid + solar + battery`. It includes the
car. It is shown only when every configured meter has a live reading. If the sum
is clearly negative, the dashboard says the readings do not add up instead of
showing a number.

**Car** is an estimate: the amps the car reports × your configured voltage, on
one phase. Three-phase charging therefore reads low. The app cannot tell where
the car is charging, so if the estimate is well above what the home uses, the
diagram stops the car's animation and says so. A Supercharging car is shown as
charging but left out of the estimate, because it is not drawing from your home.

## Missing data

Values keep ageing in the browser. If it loses the server, the diagram goes stale
and then blank, and a notice says when it last heard from the server.

If the **main meter** cannot be read, overload protection cannot work. The
dashboard then shows a red warning with the reason, and the log repeats the error
on every poll. If the meter replies but flags a channel as faulty, the app still
adds up what it gets, so a visible overload is still acted on, but the dashboard
warns that the reading may be too low.

Sources are polled every 15 seconds, on their own thread, while the energy
monitor is running (`-m`, always on in Docker).

| State | When | Dashboard |
|---|---|---|
| `pending` | Not read yet | — |
| `ok` | Last poll worked, under 45 s old | Value, animated |
| `degraded` | Main meter only: a channel is flagged as faulty | Value with a warning that it may read low, no animation |
| `stale` | Last poll failed, or 45–120 s old | Last value with its age, no animation |
| `unavailable` | Older than 120 s, or never read successfully | — with the reason |
| `not_configured` | Source is off | Left out of the diagram |

## Configuration reference

These live in `config/system.json` and in `/api/v1/config`. Channels count from
0 here and from 1 in Settings.

```json
{
  "energyMonitorChannels": [0],
  "solarSource": {
    "enabled": true,
    "type": "shelly_em",
    "ip": "192.168.1.100",
    "channels": [1],
    "invert": false
  },
  "batterySource": {
    "enabled": false,
    "type": "shelly_em",
    "ip": "",
    "channels": [0],
    "invert": false
  }
}
```

If you edit the file by hand and a field is invalid, only that field is ignored
and the dashboard shows a warning. Invalid `energyMonitorChannels` fall back to
channels 1 and 2, which is wrong if either has a solar or battery clamp, so fix it
promptly.

In the API you can send part of a source, such as
`{"solarSource": {"invert": true}}`; the other fields are kept.

A source's `ip` must be an IP address, not a hostname. Loopback, link-local,
multicast, reserved and unspecified addresses are refused, both when saving and
before each poll.

`GET /api/v1/status` returns the readings under `energy`, with `grid`, `solar`,
`battery` and `home` each holding `state`, `watts`, `ageSecs` and `error`.
