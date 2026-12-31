package igate

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func freeAddress(t *testing.T, network string) string {
	t.Helper()
	if network == "udp" {
		s, e := net.ListenPacket(network, "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		a := s.LocalAddr().String()
		s.Close()
		return a
	}
	s, e := net.Listen(network, "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	a := s.Addr().String()
	s.Close()
	return a
}
func TestGatewayLocalUDPIntegration(t *testing.T) {
	server, e := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	c := DefaultConfig()
	c.Listen = freeAddress(t, "udp")
	c.Metrics = freeAddress(t, "tcp")
	c.Server = server.LocalAddr().String()
	c.Callsign = "PA0ABC-9"
	c.GatewayID = "1234abcd"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, &output, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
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
	server.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, peer, e := server.ReadFromUDP(buf)
	if e != nil {
		t.Fatal(e)
	}
	if string(buf[:n]) != "KEEP1234ABCDPA0ABC-9 4.41g\x00" {
		t.Fatalf("KEEP %q", buf[:n])
	}
	server.WriteToUDP([]byte("BEAT\x00\x08PA0ABC-9"), peer)
	input, e := net.Dial("udp", c.Listen)
	if e != nil {
		t.Fatal(e)
	}
	defer input.Close()
	r := radioFixture(t)
	b, _ := json.Marshal(r)
	input.Write(b)
	server.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, _, e = server.ReadFromUDP(buf)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(string(buf[:n]), "DATA1234ABCD") || !bytes.Equal(buf[36:n], r.Payload) {
		t.Fatalf("DATA %q", buf[:n])
	}
	input.Write(b) // duplicate
	bad := 0
	r.CRC = &bad
	b, _ = json.Marshal(r)
	input.Write(b)
	good := 1
	r.CRC = &good
	r.Payload[5] |= 128
	var sum uint16
	for _, v := range r.Payload[:42] {
		sum += uint16(v)
	}
	binary.BigEndian.PutUint16(r.Payload[42:44], sum)
	b, _ = json.Marshal(r)
	input.Write(b) // server-origin loop suppression
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, e := client.Get("http://" + c.Metrics + "/metrics")
		if e != nil {
			t.Fatal(e)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		text := string(body)
		if strings.Contains(text, "meshcom_duplicates_total 1\n") && strings.Contains(text, "meshcom_rejected_total 1\n") && strings.Contains(text, "meshcom_server_origin_total 1\n") && strings.Contains(text, "meshcom_server_replies_total 1\n") {
			for _, want := range []string{"meshcom_valid_total 3\n", "meshcom_lora_crc_valid_total 3\n", `meshcom_rejections_total{reason="crc"} 1`, "meshcom_callsign_match 1\n", "meshcom_server_connected 1\n", "meshcom_last_snr_db -8.5\n", "meshcom_last_level_db -30.25\n"} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q in metrics: %s", want, text)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("counters did not settle: %s", text)
		}
		time.Sleep(5 * time.Millisecond)
	}
	server.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, _, e := server.ReadFromUDP(buf); e == nil {
		t.Fatalf("unexpected upload %q", buf[:n])
	}
}

func TestUplinkRegistersOnDataReconnect(t *testing.T) {
	server, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	identity := Identity{0x1234abcd, "PA0ABC-9", "4.41", "g"}
	var stats Counters
	u := &uplink{server: server.LocalAddr().String(), identity: identity, stats: &stats}
	defer u.close()
	buf := make([]byte, 4096)
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			u.last.Store(time.Now().Add(-121 * time.Second).Unix())
		}
		if err := u.send(context.Background(), []byte("DATA-test")); err != nil {
			t.Fatal(err)
		}
		server.SetReadDeadline(time.Now().Add(time.Second))
		n, peer, err := server.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf[:n], identity.Keep()) {
			t.Fatalf("registration missing: %q", buf[:n])
		}
		n, peer2, err := server.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if string(buf[:n]) != "DATA-test" || peer.String() != peer2.String() {
			t.Fatal("DATA not on registered socket")
		}
	}
	if stats.keeps.Load() != 2 {
		t.Fatal("missing reconnect KEEP")
	}
}
