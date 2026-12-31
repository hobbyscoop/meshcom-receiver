package igate

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/hobbyscoop/meshcom-receiver/meshcom"
)

func beaconFixture() Beacon {
	lat, lon := 52.00992614369851, 5.053434032571373
	b := DefaultBeacon()
	b.Enabled = true
	b.Latitude = &lat
	b.Longitude = &lon
	return b
}

func TestPositionBeaconWireFormat(t *testing.T) {
	b := beaconFixture()
	i := Identity{0x331e7598, "PI2NOS-43", "4.41", "g"}
	f, e := b.PositionFrame(i, 0x11223344)
	if e != nil {
		t.Fatal(e)
	}
	if f.Type != "!" || f.Source != "PI2NOS-43" || f.Destination != "*" || f.Hops != 0 || f.ViaServer || f.Mesh || f.ID != 0x11223344 || f.Hardware != 0 || *f.Firmware != 41 {
		t.Fatalf("unexpected frame: %+v", f)
	}
	want := "5200.60NI00503.21E&MeshCom RX-only iGate"
	if f.Payload != want {
		t.Fatalf("position %q, want %q", f.Payload, want)
	}
	if !bytes.Equal(f.Raw[:6], []byte{0x21, 0x44, 0x33, 0x22, 0x11, 0}) {
		t.Fatalf("header %x", f.Raw[:6])
	}
	end := bytes.IndexByte(f.Raw[6:], 0) + 6
	var sum uint16
	for _, v := range f.Raw[:end+3] {
		sum += uint16(v)
	}
	if binary.BigEndian.Uint16(f.Raw[end+3:end+5]) != sum {
		t.Fatal("wrong FCS byte order or coverage")
	}
	zero := 0.0
	data := i.Data(Reception{Level: &zero, SNR: &zero}, f, nil)
	if string(data[:36]) != "DATA331E7598PI2NOS-434.41g   0   003" || !bytes.Equal(data[36:], f.Raw) {
		t.Fatalf("envelope %q", data)
	}
	// This field must follow the configured protocol, not the application tag
	// or zero: PA accepted our 4.41 trailer and ignored the zero-revision frame.
	i.Version = "4.40"
	f, e = b.PositionFrame(i, 0x11223345)
	if e != nil || f.Firmware == nil || *f.Firmware != 40 {
		t.Fatalf("compatibility revision: %+v %v", f, e)
	}
}

func TestPositionRoundingAndHemispheres(t *testing.T) {
	for _, c := range []struct {
		v    float64
		lat  bool
		want string
	}{
		{0, true, "0000.00N"}, {0, false, "00000.00E"},
		{-33.8688, true, "3352.13S"}, {-151.2093, false, "15112.56W"},
		{89.999999, true, "9000.00N"}, {179.999999, false, "18000.00E"},
	} {
		if got := aprsCoordinate(c.v, c.lat); got != c.want {
			t.Errorf("%v: %s want %s", c.v, got, c.want)
		}
	}
}

func TestBeaconConfiguration(t *testing.T) {
	for _, change := range []func(*Beacon){
		func(b *Beacon) { b.Latitude = nil }, func(b *Beacon) { b.Longitude = nil },
		func(b *Beacon) { v := 91.0; b.Latitude = &v }, func(b *Beacon) { v := 181.0; b.Longitude = &v },
		func(b *Beacon) { v := math.NaN(); b.Latitude = &v },
		func(b *Beacon) { b.IntervalSeconds = 59 }, func(b *Beacon) { b.IntervalSeconds = 86401 },
		func(b *Beacon) { b.SymbolTable = "?" }, func(b *Beacon) { b.Symbol = "\n" },
		func(b *Beacon) { b.Comment = "bad\x00comment" }, func(b *Beacon) { b.Comment = strings.Repeat("x", 81) },
	} {
		b := beaconFixture()
		change(&b)
		if e := b.Validate(); e == nil {
			t.Fatalf("accepted invalid beacon: %+v", b)
		}
	}
	for _, input := range []string{
		`{"beacon":{"enabled":true,"latitude":52,"longitude":5}}`,
		`{"server":"localhost:1990","callsign":"PA0ABC-9","gateway_id":"1234abcd","beacon":{"enabled":true}}`,
	} {
		if _, e := ReadConfig(strings.NewReader(input)); e == nil {
			t.Fatalf("accepted %s", input)
		}
	}
	c, e := ReadConfig(strings.NewReader(`{"beacon":{"enabled":false}}`))
	if e != nil || c.Beacon.Enabled {
		t.Fatalf("disabled beacon: %v", e)
	}
	c, e = ReadConfig(strings.NewReader(`{"server":"localhost:1990","callsign":"PA0ABC-9","gateway_id":"1234abcd","beacon":{"enabled":true,"latitude":0,"longitude":0}}`))
	if e != nil || c.Beacon.IntervalSeconds != 600 || *c.Beacon.Latitude != 0 {
		t.Fatalf("zero coordinates/defaults: %+v %v", c, e)
	}
}

func TestAnnouncementScheduling(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			kt, bt := make(chan time.Time, 1), make(chan time.Time, 1)
			var beaconTicks <-chan time.Time
			if enabled {
				beaconTicks = bt
			}
			events := make(chan string, 8)
			done := make(chan struct{})
			go func() {
				defer close(done)
				runAnnouncements(ctx, kt, beaconTicks, func() { events <- "keep" }, func() { events <- "beacon" })
			}()
			expect := func(want string) {
				t.Helper()
				select {
				case got := <-events:
					if got != want {
						t.Fatalf("%s want %s", got, want)
					}
				case <-time.After(time.Second):
					t.Fatal("announcement timeout")
				}
			}
			expect("keep")
			if enabled {
				expect("beacon")
				bt <- time.Now()
				expect("beacon")
			}
			kt <- time.Now()
			expect("keep")
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("scheduler did not stop")
			}
			if len(events) != 0 {
				t.Fatal("unexpected extra announcement")
			}
		})
	}
}

func TestBeaconStartupUDP(t *testing.T) {
	s, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := DefaultConfig()
	c.Listen = freeAddress(t, "udp")
	c.Metrics = ""
	c.Server = s.LocalAddr().String()
	c.Callsign = "PI2NOS-43"
	c.GatewayID = "331E7598"
	c.Beacon = beaconFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	defer func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(3 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	buf := make([]byte, 4096)
	s.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, peer, e := s.ReadFromUDP(buf)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.HasPrefix(buf[:n], []byte("KEEP")) {
		t.Fatal("KEEP must precede beacon")
	}
	n, peer2, e := s.ReadFromUDP(buf)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.HasPrefix(buf[:n], []byte("DATA")) || peer.String() != peer2.String() {
		t.Fatal("beacon not on gateway socket")
	}
	f, e := meshcom.Parse(buf[36:n])
	if e != nil || f.Source != c.Callsign || f.Type != "!" || f.Payload != "5200.60NI00503.21E&MeshCom RX-only iGate" {
		t.Fatalf("beacon: %+v %v", f, e)
	}
	// This generated frame is not fed back into the radio JSON input.
	if f.ID>>10 != 0x331e7598&0x3fffff {
		t.Fatal("MID missing gateway prefix")
	}
}
