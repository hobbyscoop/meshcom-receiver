package igate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRejectionReasons(t *testing.T) {
	for _, c := range []struct {
		reason RejectReason
		change func(*Reception)
	}{
		{RejectNetwork, func(r *Reception) { v := 18; r.Net = &v }},
		{RejectCRC, func(r *Reception) { v := 0; r.CRC = &v }},
		{RejectIQ, func(r *Reception) { r.Invers = 1 }},
		{RejectMetadata, func(r *Reception) { r.Level = nil }},
		{RejectFrameType, func(r *Reception) { r.Payload = []byte{'A', 0, 1, 2} }},
		{RejectFrame, func(r *Reception) { r.Payload[27] ^= 1 }},
	} {
		r := radioFixture(t)
		c.change(&r)
		b, _ := json.Marshal(r)
		_, _, e := DecodeJSON(b)
		var re *Rejection
		if !errors.As(e, &re) || re.Reason != c.reason {
			t.Errorf("reason %s: %v", rejectNames[c.reason], e)
		}
	}
	_, _, e := DecodeJSON([]byte("{"))
	var re *Rejection
	if !errors.As(e, &re) || re.Reason != RejectJSON {
		t.Fatal(e)
	}
}

type logChannel chan []byte

func (c logChannel) Write(b []byte) (int, error) { c <- append([]byte(nil), b...); return len(b), nil }

func TestRejectedReceptionDiagnosticLog(t *testing.T) {
	c := DefaultConfig()
	c.Listen = freeAddress(t, "udp")
	c.Metrics = ""
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := make(logChannel, 8)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, c, io.Discard, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}()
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
	select {
	case <-logs:
	case <-time.After(time.Second):
		t.Fatal("startup timeout")
	}
	s, e := net.Dial("udp", c.Listen)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	r := radioFixture(t)
	bad := 0
	r.CRC = &bad
	b, _ := json.Marshal(r)
	s.Write(b)
	select {
	case line := <-logs:
		var event map[string]any
		if e := json.Unmarshal(line, &event); e != nil {
			t.Fatal(e)
		}
		if event["msg"] != "reception rejected" || event["reason"] != "crc" || event["crc"] != float64(0) || event["net"] != float64(43) || event["sf"] != float64(11) || event["payload_hex"] == "" {
			t.Fatalf("missing diagnostic context: %s", line)
		}
	case <-time.After(time.Second):
		t.Fatal("no rejection diagnostic")
	}
}

func TestCanonicalConfiguredCallsign(t *testing.T) {
	for input, want := range map[string]string{" pi4nos-43 ": "PI4NOS-43", "PI4NOS-01": "PI4NOS-1", "PI4NOS-0": "PI4NOS", "PI4NOS-00": "PI4NOS"} {
		b, _ := json.Marshal(map[string]any{"server": "127.0.0.1:1990", "gateway_id": "331e7598", "callsign": input})
		c, e := ReadConfig(strings.NewReader(string(b)))
		if e != nil || c.Callsign != want {
			t.Errorf("%q => %q, %v", input, c.Callsign, e)
		}
		i, e := c.Validate()
		if e != nil || i.Callsign != want {
			t.Errorf("runtime identity %q %v", i.Callsign, e)
		}
	}
}

func TestActualLorarxJSONFixtures(t *testing.T) {
	for _, name := range []string{"p8", "p32"} {
		b, e := os.ReadFile("testdata/lorarx-sf11-bw250-" + name + ".json")
		if e != nil {
			t.Fatal(e)
		}
		rx, f, e := DecodeJSON(b)
		if e != nil || f.ID != 0x12345678 || f.Payload != "MeshCom offline SDR test" || rx.SF != 11 || rx.Bandwidth != 250000 || rx.CR != 6 {
			t.Fatalf("actual decoder fixture %s: %+v %+v %v", name, rx, f, e)
		}
	}
}
