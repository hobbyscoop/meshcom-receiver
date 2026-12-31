package meshcom

import (
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// Literal wire fixture following firmware encodeAPRS(), including the optional
// 4-byte extension. Expected FCS is 0x0b06, not a reflected CRC or little-endian.
const golden = "3a78563412454f45314b42432d312c5041304142432d323e2a3a48656c6c6f204d657368436f6d0009030b062909617e"

func fixture(t *testing.T) []byte {
	t.Helper()
	b, e := hex.DecodeString(golden)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestParseFirmwareLayout(t *testing.T) {
	f, e := Parse(fixture(t))
	if e != nil {
		t.Fatal(e)
	}
	if f.ID != 0x12345678 || f.Hops != 5 || !f.Trace || f.ViaServer || f.Source != "OE1KBC-1" || f.Destination != "*" || f.Payload != "Hello MeshCom" || f.Hardware != 9 || f.Modulation != 3 || *f.Firmware != 41 || *f.LastHardware != 9 || f.FirmwareSuffix != "a" {
		t.Fatalf("unexpected frame: %+v", f)
	}
	for _, kind := range []byte{'!', '@'} {
		b := fixture(t)
		b[0] = kind
		b[25] = kind
		var sum uint16
		for _, v := range b[:42] {
			sum += uint16(v)
		}
		binary.BigEndian.PutUint16(b[42:44], sum)
		if _, e := Parse(b); e != nil {
			t.Fatalf("type %c: %v", kind, e)
		}
	}
}
func TestTruncationsAndCorruption(t *testing.T) {
	b := fixture(t)
	for n := 0; n < 44; n++ {
		if _, e := Parse(b[:n]); e == nil {
			t.Errorf("accepted length %d", n)
		}
	}
	// Legacy frames without firmware extension are valid.
	if _, e := Parse(b[:44]); e != nil {
		t.Fatal(e)
	}
	b[24] ^= 1
	if _, e := Parse(b); e == nil {
		t.Fatal("accepted corrupt FCS")
	}
}
func FuzzParse(f *testing.F) {
	b, _ := hex.DecodeString(golden)
	f.Add(b)
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = Parse(b) })
}
