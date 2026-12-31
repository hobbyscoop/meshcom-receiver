package igate

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hobbyscoop/meshcom-receiver/meshcom"
)

// Beacon announces this gateway's location to the configured server. It never
// enters a radio transmit path. Pointer coordinates distinguish missing from 0.
type Beacon struct {
	Enabled         bool     `json:"enabled"`
	IntervalSeconds int      `json:"interval_seconds"`
	Latitude        *float64 `json:"latitude"`
	Longitude       *float64 `json:"longitude"`
	SymbolTable     string   `json:"symbol_table"`
	Symbol          string   `json:"symbol"`
	Comment         string   `json:"comment"`
}

func DefaultBeacon() Beacon {
	return Beacon{IntervalSeconds: 600, SymbolTable: "I", Symbol: "&", Comment: "MeshCom RX-only iGate"}
}

func (b Beacon) Validate() error {
	if b.Latitude == nil || b.Longitude == nil || !finite(*b.Latitude) || !finite(*b.Longitude) || math.Abs(*b.Latitude) > 90 || math.Abs(*b.Longitude) > 180 {
		return fmt.Errorf("beacon needs latitude in -90..90 and longitude in -180..180")
	}
	if b.IntervalSeconds < 60 || b.IntervalSeconds > 86400 {
		return fmt.Errorf("beacon interval_seconds must be 60..86400")
	}
	if len(b.SymbolTable) != 1 || !strings.ContainsRune(`/\0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ`, rune(b.SymbolTable[0])) {
		return fmt.Errorf("invalid beacon symbol_table")
	}
	if len(b.Symbol) != 1 || b.Symbol[0] < 33 || b.Symbol[0] > 126 {
		return fmt.Errorf("invalid beacon symbol")
	}
	if len(b.Comment) > 80 || !utf8.ValidString(b.Comment) || strings.ContainsFunc(b.Comment, unicode.IsControl) {
		return fmt.Errorf("beacon comment must be valid UTF-8, at most 80 bytes, without control characters")
	}
	return nil
}

// aprsCoordinate rounds integer hundredths of minutes first, so 59.999 minutes
// carries into the next degree instead of producing an invalid DD60.00 field.
func aprsCoordinate(v float64, latitude bool) string {
	n := int(math.Round(math.Abs(v) * 6000))
	hemisphere := byte('E')
	width := 3
	if latitude {
		hemisphere = 'N'
		width = 2
	}
	if v < 0 {
		if latitude {
			hemisphere = 'S'
		} else {
			hemisphere = 'W'
		}
	}
	return fmt.Sprintf("%0*d%02d.%02d%c", width, n/6000, (n%6000)/100, n%100, hemisphere)
}

// PositionFrame follows MeshCom encodeAPRS(): ! + MID(LE) + flags, SRC>*!APRS,
// NUL, HW/MOD, additive FCS(BE), revision/last-HW/suffix/end. Hardware is zero
// (software gateway); revision comes from the MeshCom compatibility version,
// matching KEEP/DATA. PA ignores position frames with revision zero. The
// hop count is zero and mesh mode is off. The already-gated flag must stay
// CLEAR on this first upload, as in firmware initAPRS()/sendPosition(); the
// server sets it on downlinks. Further distribution is server policy.
func (b Beacon) PositionFrame(i Identity, mid uint32) (meshcom.Frame, error) {
	if err := b.Validate(); err != nil {
		return meshcom.Frame{}, err
	}
	if err := i.Validate(); err != nil {
		return meshcom.Frame{}, err
	}
	raw := make([]byte, 6)
	raw[0] = '!'
	binary.LittleEndian.PutUint32(raw[1:5], mid)
	raw[5] = 0
	payload := aprsCoordinate(*b.Latitude, true) + b.SymbolTable + aprsCoordinate(*b.Longitude, false) + b.Symbol + b.Comment
	raw = append(raw, []byte(i.Callsign+">*!"+payload)...)
	raw = append(raw, 0, 0, 3)
	var fcs uint16
	for _, v := range raw {
		fcs += uint16(v)
	}
	revision := (i.Version[2]-'0')*10 + (i.Version[3] - '0')
	raw = append(raw, byte(fcs>>8), byte(fcs), revision, 0, i.Suffix[0], 0x7e)
	return meshcom.Parse(raw)
}
