package igate

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func radioFixture(t *testing.T) Reception {
	t.Helper()
	raw, e := hex.DecodeString("3a78563412454f45314b42432d312c5041304142432d323e2a3a48656c6c6f204d657368436f6d0009030b062909617e")
	if e != nil {
		t.Fatal(e)
	}
	net, crc := 43, 1
	level, snr := -30.25, -8.5
	return Reception{Net: &net, CRC: &crc, Level: &level, SNR: &snr, Bandwidth: 250000, SF: 11, CR: 6, Payload: raw}
}
func TestJSONAndWireEnvelopes(t *testing.T) {
	r := radioFixture(t)
	b, _ := json.Marshal(r)
	rx, f, e := DecodeJSON(b)
	if e != nil {
		t.Fatal(e)
	}
	id := Identity{0x1234abcd, "PA0ABC-9", "4.41", "g"}
	if e = id.Validate(); e != nil {
		t.Fatal(e)
	}
	if string(id.Keep()) != "KEEP1234ABCDPA0ABC-9 4.41g\x00" {
		t.Fatalf("KEEP %q", id.Keep())
	}
	offset := -80.0
	data := id.Data(rx, f, &offset)
	if string(data[:36]) != "DATA1234ABCDPA0ABC-9 4.41g-110  -803" || !bytes.Equal(data[36:], r.Payload) {
		t.Fatalf("DATA %q", data)
	}
	if string(id.Data(rx, f, nil)[26:30]) != "   0" {
		t.Fatal("uncalibrated RSSI must be unavailable")
	}
	for _, bad := range []string{`{}`, `{"net":43,"crc":1}`, `{"net":43,"crc":0}`, `{"net":18,"crc":1}`, `{"net":43,"crc":1,"payload":"!"}`, `null`} {
		if _, _, e := DecodeJSON([]byte(bad)); e == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
func TestDedupIgnoresRelayPath(t *testing.T) {
	b, _ := json.Marshal(radioFixture(t))
	_, f, e := DecodeJSON(b)
	if e != nil {
		t.Fatal(e)
	}
	d := NewDedup(time.Minute, 2)
	now := time.Now()
	d.Mark(f, now)
	f.SourcePath += ",PA1TEST"
	f.Hops--
	if !d.Seen(f, now.Add(time.Second)) || d.Seen(f, now.Add(time.Minute)) {
		t.Fatal("dedup lifetime/path")
	}
	f.Source = "PA1NEW"
	if d.Seen(f, now) {
		t.Fatal("cross-source MID collision")
	}
	d.Mark(f, now)
	f.ID++
	d.Mark(f, now)
	if len(d.entries) != 2 {
		t.Fatal("unbounded cache")
	}
}
func TestConfig(t *testing.T) {
	for _, s := range []string{`{}`, `{"server":"127.0.0.1:1990","callsign":"pa0abc-9","gateway_id":"1234abcd"}`} {
		if _, e := ReadConfig(strings.NewReader(s)); e != nil {
			t.Fatal(e)
		}
	}
	for _, s := range []string{`{"typo":1}`, `{} {}`, `{"server":"localhost:1990"}`, `{"dedup_seconds":0}`, `{"server":"localhost:1990","callsign":"PA0ABC-9","gateway_id":"00000000"}`} {
		if _, e := ReadConfig(strings.NewReader(s)); e == nil {
			t.Fatalf("accepted %s", s)
		}
	}
}

func TestMeshComGatewayIdentity(t *testing.T) {
	for _, call := range []string{"PI2NOS-43", "PA0ABC-9", "2E0ABC-1", "9V1LH-1", "OE1KBC-12"} {
		i := Identity{0x1234abcd, call, "4.41", "g"}
		if err := i.Validate(); err != nil {
			t.Errorf("valid call %s: %v", call, err)
		}
	}
	for _, call := range []string{"2NOS43-10", "2NOS0-10", "NOCALL", "PI2NOS-123"} {
		i := Identity{0x1234abcd, call, "4.41", "g"}
		if err := i.Validate(); err == nil {
			t.Errorf("accepted invalid MeshCom call %s", call)
		}
	}
	for _, v := range []string{"", "0.1", "0.2", "0.2.2", "4.4", "5.00"} {
		i := Identity{0x1234abcd, "PI2NOS-43", v, "g"}
		if err := i.Validate(); err == nil {
			t.Errorf("accepted software/unsupported version %s", v)
		}
	}
}
