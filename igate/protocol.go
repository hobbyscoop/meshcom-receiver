package igate

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/hobbyscoop/meshcom-receiver/meshcom"
)

// []byte makes encoding/json decode lorarx's base64 payload automatically.
type Reception struct {
	Net       *int     `json:"net"`
	CRC       *int     `json:"crc"`
	Invers    int      `json:"invers"`
	Bandwidth float64  `json:"bw"`
	SF        int      `json:"sf"`
	CR        int      `json:"cr"`
	Level     *float64 `json:"level"`
	SNR       *float64 `json:"snr"`
	AFC       float64  `json:"afc"`
	Payload   []byte   `json:"payload"`
}

func DecodeJSON(data []byte) (Reception, meshcom.Frame, error) {
	var rx Reception
	var frame meshcom.Frame
	if err := json.Unmarshal(data, &rx); err != nil {
		return rx, frame, err
	}
	if rx.Net == nil || *rx.Net != 0x2b || rx.CRC == nil || *rx.CRC != 1 || rx.Invers != 0 {
		return rx, frame, fmt.Errorf("not a CRC-valid MeshCom LoRa reception")
	}
	if rx.Level == nil || rx.SNR == nil || !finite(*rx.Level) || !finite(*rx.SNR) {
		return rx, frame, fmt.Errorf("missing/invalid signal metadata")
	}
	frame, err := meshcom.Parse(rx.Payload)
	return rx, frame, err
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

type Identity struct {
	ID                        uint32
	Callsign, Version, Suffix string
}

func (i Identity) Validate() error {
	if i.ID == 0 || !meshcom.ValidGatewayCall(i.Callsign) {
		return fmt.Errorf("uplink requires a nonzero gateway_id and MeshCom amateur callsign (max 9 bytes); APRS aliases such as 2NOS43-10 are not accepted")
	}
	if len(i.Version) != 4 || i.Version[:2] != "4." || i.Version[2] < '0' || i.Version[2] > '9' || i.Version[3] < '0' || i.Version[3] > '9' || len(i.Suffix) != 1 {
		return fmt.Errorf("version must be the MeshCom protocol compatibility version 4.xx (default 4.41), not the application release; suffix must be 1 byte")
	}
	for _, s := range []string{i.Version, i.Suffix} {
		for _, b := range []byte(s) {
			if b < 33 || b > 126 {
				return fmt.Errorf("invalid gateway version/suffix")
			}
		}
	}
	return nil
}

// Firmware sendKEEP(): fixed-width identity, optional groups (none for RX-only), NUL.
func (i Identity) Keep() []byte {
	return []byte(fmt.Sprintf("KEEP%08X%-9s%-4s%s\x00", i.ID, i.Callsign, i.Version, i.Suffix))
}

// Firmware addNodeData(): 36 ASCII bytes followed by the unmodified radio frame.
// Mode 03 is MeshCom's MediumSlow. Level is dBFS; only convert to RSSI with an
// explicit calibration offset. Zero denotes unavailable RSSI when uncalibrated.
func (i Identity) Data(rx Reception, f meshcom.Frame, offset *float64) []byte {
	rssi := 0
	if offset != nil {
		rssi = bounded(*rx.Level + *offset)
	}
	snr := bounded(*rx.SNR)
	header := fmt.Sprintf("DATA%08X%-9s%-4s%s%4d%4d03", i.ID, i.Callsign, i.Version, i.Suffix, rssi, snr)
	return append([]byte(header), f.Raw...)
}

func bounded(v float64) int { return int(math.Max(-999, math.Min(9999, v))) }

// Dedup is bounded and owned by the single input loop. Paths and hop counts
// change during flooding, so they cannot be part of the key.
type key struct {
	Source, Type string
	ID           uint32
}
type Dedup struct {
	entries map[key]time.Time
	TTL     time.Duration
	Limit   int
}

func NewDedup(ttl time.Duration, limit int) *Dedup {
	return &Dedup{make(map[key]time.Time), ttl, limit}
}
func frameKey(f meshcom.Frame) key { return key{f.Source, f.Type, f.ID} }
func (d *Dedup) Seen(f meshcom.Frame, now time.Time) bool {
	t, ok := d.entries[frameKey(f)]
	return ok && now.Sub(t) < d.TTL
}
func (d *Dedup) Mark(f meshcom.Frame, now time.Time) {
	for k, t := range d.entries {
		if now.Sub(t) >= d.TTL {
			delete(d.entries, k)
		}
	}
	if len(d.entries) >= d.Limit {
		var oldest key
		var stamp time.Time
		for k, t := range d.entries {
			if stamp.IsZero() || t.Before(stamp) {
				oldest, stamp = k, t
			}
		}
		delete(d.entries, oldest)
	}
	d.entries[frameKey(f)] = now
}
