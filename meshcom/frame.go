// Package meshcom decodes MeshCom 4 radio frames, independently of the LoRa PHY.
package meshcom

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var callPattern = regexp.MustCompile(`^[A-Z0-9]{1,6}(-[0-9]{1,2})?$`)
var gatewayCallPattern = regexp.MustCompile(`^[0-9A-Z]?[A-Z]?[0-9]+[A-Z]{1,3}(-[0-9]{1,2})?$`)

func ValidCall(call string) bool { return len(call) <= 9 && callPattern.MatchString(call) }

// ValidGatewayCall follows MeshCom's amateur callsign grammar. APRS aliases
// such as 2NOS43-10 are not valid gateway identities in MeshCom.
func ValidGatewayCall(call string) bool {
	return len(call) <= 9 && gatewayCallPattern.MatchString(call)
}

// CanonicalGatewayCall matches the firmware's case and numeric SSID rules:
// -01 becomes -1; -0/-00 are the bare call. A slash is not a MeshCom SSID.
func CanonicalGatewayCall(call string) (string, error) {
	call = strings.ToUpper(strings.TrimSpace(call))
	if !ValidGatewayCall(call) {
		return "", fmt.Errorf("invalid MeshCom gateway callsign %q", call)
	}
	base, ssid, found := strings.Cut(call, "-")
	if found {
		n, _ := strconv.Atoi(ssid)
		if n == 0 {
			call = base
		} else {
			call = base + "-" + strconv.Itoa(n)
		}
	}
	return call, nil
}

type Frame struct {
	Type            string `json:"type"`
	ID              uint32 `json:"id"`
	Hops            byte   `json:"hops"`
	ViaServer       bool   `json:"via_server"`
	Trace           bool   `json:"trace"`
	AppOffline      bool   `json:"app_offline"`
	Mesh            bool   `json:"mesh"`
	SourcePath      string `json:"source_path"`
	Source          string `json:"source"`
	DestinationPath string `json:"destination_path"`
	Destination     string `json:"destination"`
	Payload         string `json:"payload"`
	Hardware        byte   `json:"hardware"`
	Modulation      byte   `json:"modulation"`
	Firmware        *byte  `json:"firmware,omitempty"`
	LastHardware    *byte  `json:"last_hardware,omitempty"`
	FirmwareSuffix  string `json:"firmware_suffix,omitempty"`
	Raw             []byte `json:"raw"`
}

// Parse follows src/aprs_functions.cpp in MeshCom firmware: little-endian MID,
// repeated type delimiter, NUL-terminated body, HW/MOD, big-endian byte-sum FCS,
// then optional firmware/last-hop/suffix/end-marker bytes. ACKs are not data.
func Parse(raw []byte) (Frame, error) {
	var f Frame
	if len(raw) < 16 || len(raw) > 255 {
		return f, fmt.Errorf("invalid frame length %d", len(raw))
	}
	if raw[0] != ':' && raw[0] != '!' && raw[0] != '@' {
		return f, fmt.Errorf("unsupported frame type %02x", raw[0])
	}
	end := bytes.IndexByte(raw[6:], 0)
	if end < 0 {
		return f, fmt.Errorf("missing payload terminator")
	}
	end += 6
	if end+5 > len(raw) {
		return f, fmt.Errorf("truncated trailer")
	}
	var sum uint16
	for _, b := range raw[:end+3] {
		sum += uint16(b)
	}
	if sum != binary.BigEndian.Uint16(raw[end+3:end+5]) {
		return f, fmt.Errorf("invalid MeshCom FCS")
	}
	body := raw[6:end]
	split := bytes.IndexByte(body, '>')
	if split <= 0 {
		return f, fmt.Errorf("missing source path")
	}
	src := string(body[:split])
	for _, call := range strings.Split(src, ",") {
		if !ValidCall(call) {
			return f, fmt.Errorf("invalid source call %q", call)
		}
	}
	rest := body[split+1:]
	sep := bytes.IndexByte(rest, raw[0])
	if sep <= 0 {
		return f, fmt.Errorf("missing destination/type delimiter")
	}
	dst := string(rest[:sep])
	for _, b := range []byte(dst) {
		if b < 33 || b > 126 {
			return f, fmt.Errorf("invalid destination path")
		}
	}
	dests := strings.Split(dst, ",")
	for _, d := range dests {
		if d == "" {
			return f, fmt.Errorf("empty destination")
		}
	}
	f = Frame{Type: string(raw[:1]), ID: binary.LittleEndian.Uint32(raw[1:5]), Hops: raw[5] & 15,
		ViaServer: raw[5]&128 != 0, Trace: raw[5]&64 != 0, AppOffline: raw[5]&32 != 0, Mesh: raw[5]&16 != 0,
		SourcePath: src, Source: strings.Split(src, ",")[0], DestinationPath: dst, Destination: dests[len(dests)-1],
		Payload: string(rest[sep+1:]), Hardware: raw[end+1], Modulation: raw[end+2], Raw: bytes.Clone(raw)}
	tail := raw[end+5:]
	if len(tail) > 0 {
		v := tail[0]
		f.Firmware = &v
	}
	if len(tail) > 1 {
		v := tail[1]
		f.LastHardware = &v
	}
	if len(tail) > 2 && tail[2] != 0 && tail[2] != 0x7e {
		f.FirmwareSuffix = string(tail[2:3])
	}
	return f, nil
}
