# meshcom-receiver: MeshCom receive-only iGate

Go parser and UDP gateway for **lorarx JSON output**, with no third-party Go
dependencies, cgo, or GNU Radio. LoRa demodulation stays in the existing
`ghcr.io/hobbyscoop/lorarx:a291ac4` container.

```
shared RTL TCP proxy → lorarx -J → JSON UDP → meshcom-igate → MeshCom server UDP
                                               └→ parsed JSONL + /metrics
```

## Run locally

```
go test -race ./...
go build -o /tmp/meshcom-igate ./cmd/meshcom-igate
/tmp/meshcom-igate -config config.example.json -check-config
/tmp/meshcom-igate -config config.example.json
```

The example listens on `127.0.0.1:2312` and **does not upload**. Parsed messages
are JSON lines on stdout; diagnostics go to stderr. `-debug` logs rejected
datagrams. Counters are at `http://127.0.0.1:9132/metrics`; use `"metrics": ""`
to disable HTTP.

On a receiver with the existing shared proxy on port 6000, centred on
432.700 MHz at 2.4 MS/s:

```
docker run --rm --network host --init --read-only --cap-drop ALL \
  --security-opt no-new-privileges \
  --entrypoint /usr/local/bin/lora-aprs-proxy \
  ghcr.io/hobbyscoop/lorarx:a291ac4 \
  6000 /usr/local/bin/lorarx \
  -i /dev/stdin -f u8 -r 2400000 -o 475000 -b 8 -s 11 \
  -X 2B -Q -N -M 433.175 -J 127.0.0.1:2312
```

The adapter consumes the RTL TCP header and feeds unsigned 8-bit IQ to lorarx.
It shares the existing stream without retuning the SDR. MeshCom defaults here
are 433.175 MHz, BW250, SF11, sync `0x2b`, explicit header; lorarx reads the
coding rate from the LoRa header. A different RF band uses the same decoder,
provided the SDR captures the entire channel and its LoRa parameters match.

## Enable a server uplink

Set `server` to the chosen MeshCom server's `host:port` (normally UDP 1990),
`callsign` to a dedicated gateway callsign/SSID of at most 9 bytes, and
`gateway_id` to a **unique, stable, nonzero 8-digit hexadecimal ID**. Allocate
these identities explicitly; do not copy another station's ID. No server
address or station identity is assumed by this project.

`version` is the **MeshCom protocol compatibility version**, default `4.41`;
it must have the form `4.xx`. It is not the application/container release.
PA ignores KEEP registrations advertising application versions such as `0.2`.
`suffix` is one printable character, default `g`, identifying this implementation.
Gateway callsigns must follow MeshCom amateur callsign syntax, for example
`PI2NOS-43`; an APRS alias such as `2NOS43-10` does not work. The PA server has
confirmed `BEAT` replies for `PI2NOS-43` using protocol compatibility `4.41`.

The gateway sends a NUL-terminated `KEEP` on startup and every 30 seconds, and
uploads each accepted radio frame in a `DATA` envelope. Both use the same UDP
socket. DATA preserves the radio bytes exactly; it does not decrement hops,
append a relay path, create radio ACKs, or transmit RF. Server `BEAT`, `GATE`
and `CONF` replies update liveness only; downlinks and remote configuration
are discarded. A write failure or 120 seconds without a recognised reply
causes reconnection and DNS resolution on the next send.

The JSON input must have `net=43`, `crc=1`, normal IQ polarity, signal level,
SNR, and a base64 payload. MeshCom `:`, `!` and `@` frames are supported:
source/destination paths, MID, hop/flag bits, text/position/HEY payload,
hardware/modulation IDs and optional firmware trailer. Positions/telemetry
remain in their original payload text. ACKs and other frame types are rejected.
MeshCom's own big-endian byte-sum checksum is verified separately from LoRa CRC.

Packets already marked as server-origin are not uploaded, except `@` frames,
following the firmware's gateway policy. Flood copies are deduplicated by
source callsign, message type and MID, independent of relay path/hops. The
cache holds at most 8192 entries, with a default lifetime of 600 seconds.
Rejected/duplicate/server-origin packets have counters; accepted frames are
logged as JSONL with their original base64 radio bytes.

lorarx `level` is **dBFS, not calibrated dBm**. By default the DATA envelope
uses RSSI `0` to represent an unavailable measurement in this implementation.
Set `rssi_offset_db` only after calibration (`RSSI = level + offset`). SNR is
truncated to an integer, as in the firmware. UDP writes are counted as sent,
not confirmed delivered; there is no outage replay queue. Stale recordings
must be replayed with `server` empty to avoid uploading historical traffic.

## Gateway position beacon

Position beacons are **disabled by default**. With an uplink and gateway identity
configured, add the following object to the JSON configuration:

```json
"beacon": {
  "enabled": true,
  "interval_seconds": 600,
  "latitude": 52.00992614369851,
  "longitude": 5.053434032571373,
  "symbol_table": "I",
  "symbol": "&",
  "comment": "LPK IJsselstein MeshCom RX-only iGate"
}
```

These example coordinates are LPK's location. Set your own decimal-degree
coordinates (negative for south/west). Explicit `0` is valid; missing values
are rejected when enabled. The interval must be 60–86400 seconds. The comment
supports up to 80 UTF-8 bytes without control characters; symbol/table follow
APRS uncompressed-position notation. `I&` is the default gateway symbol.

An enabled beacon sends immediately after the initial KEEP, then periodically.
It uses the configured gateway callsign and DATA uplink, with a unique MeshCom
MID sequence, zero hops, mesh mode off and no invented radio signal
measurement. Its payload is an APRS uncompressed position in a checksum-valid
MeshCom `!` frame. It only goes to the configured server; this receiver has no
RF transmit path. Further distribution and map presentation are server policy.
The trailer carries the configured MeshCom compatibility revision (`41` for
`4.41`); zero is not accepted for positions by PA. Hardware remains `00` for
this software receiver. PA has confirmed the gateway and its coordinates using
this format.

Set `"beacon": {"enabled": false}` and restart to disable **all** startup and
periodic position announcements while continuing to receive and upload radio
traffic. Parse-only mode (`server` empty) requires beacons to be disabled.
Successful sends log `position beacon sent` with coordinates and payload;
failures log `position beacon failed`. `/metrics` exposes
`meshcom_beacon_enabled`, `meshcom_beacons_total`, `meshcom_beacon_errors_total`
and `meshcom_last_beacon_seconds`. A successful UDP write does not confirm that
the server accepted or mapped the position.

## Container and Ansible

```
docker build -t ghcr.io/hobbyscoop/meshcom-receiver:0.2.2 .
```

The container runs as UID 65532 and accepts `-config /path/to/config.json`.
The included workflows test changes and publish amd64/arm64 images on version
tags after the source has been pushed to `hobbyscoop/meshcom-receiver`.

The sibling Ansible repository has a `meshcom` role in the
`mixed-mode-receiver.yaml` playbook, disabled by default. See
`../ansible/roles/meshcom/README.md`. Publish the image (or override `image` with
an available build) before enabling the role.

## Validation and protocol sources

Wire layout follows the local MeshCom firmware's `src/aprs_functions.cpp`
(`decodeAPRS`/`encodeAPRS`) and `src/udp_functions.cpp`
(`sendKEEP`/`addNodeData`). In particular, DATA has a **36-byte** ASCII envelope
followed by the original LoRa payload. The JSON input matches the pinned
dxlAPRS revision's `src/lorarx.c` (`sendjson`).

Tests cover literal wire fixtures, truncated/corrupt frames, checksum byte
order, optional trailers, JSON acceptance, exact KEEP/DATA envelopes,
deduplication and a local UDP mock server with liveness/metrics. They do not
establish over-the-air reception sensitivity or acceptance by a public server.
