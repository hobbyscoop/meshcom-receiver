package igate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hobbyscoop/meshcom-receiver/meshcom"
)

type Config struct {
	Listen       string   `json:"listen"`
	Metrics      string   `json:"metrics"`
	Server       string   `json:"server"` // Empty means parse/log only, with no network uplink.
	Callsign     string   `json:"callsign"`
	GatewayID    string   `json:"gateway_id"` // Eight hexadecimal digits, stable per gateway.
	Version      string   `json:"version"`    // MeshCom protocol compatibility (4.xx), not application release.
	Suffix       string   `json:"suffix"`
	RSSIOffsetDB *float64 `json:"rssi_offset_db"`
	DedupSeconds int      `json:"dedup_seconds"`
	Beacon       Beacon   `json:"beacon"`
}

func DefaultConfig() Config {
	return Config{Listen: "127.0.0.1:2312", Metrics: "127.0.0.1:9132", Version: "4.41", Suffix: "g", DedupSeconds: 600, Beacon: DefaultBeacon()}
}

func (c Config) Validate() (Identity, error) {
	i := Identity{Callsign: c.Callsign, Version: c.Version, Suffix: c.Suffix}
	if c.Listen == "" || c.DedupSeconds < 1 || c.DedupSeconds > 86400 {
		return i, fmt.Errorf("listen required; dedup_seconds must be 1..86400")
	}
	if c.RSSIOffsetDB != nil && !finite(*c.RSSIOffsetDB) {
		return i, fmt.Errorf("invalid RSSI calibration")
	}
	if c.Beacon.Enabled {
		if c.Server == "" {
			return i, fmt.Errorf("position beacon requires a configured server")
		}
		if err := c.Beacon.Validate(); err != nil {
			return i, err
		}
	}
	if c.Server != "" {
		canonical, err := meshcom.CanonicalGatewayCall(c.Callsign)
		if err != nil {
			return i, err
		}
		i.Callsign = canonical
		if len(c.GatewayID) != 8 {
			return i, fmt.Errorf("gateway_id must have 8 hexadecimal digits")
		}
		id, err := strconv.ParseUint(c.GatewayID, 16, 32)
		if err != nil {
			return i, fmt.Errorf("invalid gateway_id: %w", err)
		}
		i.ID = uint32(id)
		if err = i.Validate(); err != nil {
			return i, err
		}
		host, port, splitErr := net.SplitHostPort(c.Server)
		if splitErr != nil {
			return i, fmt.Errorf("server must be host:port: %w", splitErr)
		}
		p, portErr := strconv.Atoi(port)
		if host == "" || portErr != nil || p < 1 || p > 65535 {
			return i, fmt.Errorf("server requires a host and numeric port 1..65535")
		}
	}
	return i, nil
}

type Counters struct {
	received, rejected, valid, lastReception, phyValid atomic.Int64
	duplicates, serverOrigin, forwarded                atomic.Int64
	failures, keeps, replies, lastReply                atomic.Int64
	beacons, beaconErrors, lastBeacon, beaconEnabled   atomic.Int64

	reasons         [len(rejectNames)]atomic.Int64
	level, snr, afc atomic.Uint64
	identity        Identity
	started         int64
	uplinkEnabled   bool
	serverCall      atomic.Value // string from the server's BEAT TLV
}

func (s *Counters) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	for _, v := range []struct {
		name  string
		value int64
	}{
		{"json_received_total", s.received.Load()}, {"rejected_total", s.rejected.Load()},
		{"valid_total", s.valid.Load()},
		{"lora_crc_valid_total", s.phyValid.Load()},
		{"duplicates_total", s.duplicates.Load()}, {"server_origin_total", s.serverOrigin.Load()},
		{"forwarded_total", s.forwarded.Load()}, {"uplink_errors_total", s.failures.Load()},
		{"keeps_total", s.keeps.Load()}, {"server_replies_total", s.replies.Load()},
		{"beacons_total", s.beacons.Load()}, {"beacon_errors_total", s.beaconErrors.Load()},
	} {
		fmt.Fprintf(w, "# TYPE meshcom_%s counter\nmeshcom_%s %d\n", v.name, v.name, v.value)
	}
	fmt.Fprintln(w, "# TYPE meshcom_rejections_total counter")
	for i, name := range rejectNames {
		fmt.Fprintf(w, "meshcom_rejections_total{reason=%q} %d\n", name, s.reasons[i].Load())
	}
	fmt.Fprintf(w, "# TYPE meshcom_info gauge\nmeshcom_info{callsign=%q,gateway_id=%q,protocol_version=%q} 1\n", s.identity.Callsign, fmt.Sprintf("%08X", s.identity.ID), s.identity.Version)
	if v := s.serverCall.Load(); v != nil && v.(string) != "" {
		reported := v.(string)
		match := 0
		if reported == s.identity.Callsign {
			match = 1
		}
		fmt.Fprintf(w, "# TYPE meshcom_server_identity_info gauge\nmeshcom_server_identity_info{reported_callsign=%q} 1\n# TYPE meshcom_callsign_match gauge\nmeshcom_callsign_match %d\n", reported, match)
	}
	uplink := 0
	if s.uplinkEnabled {
		uplink = 1
	}
	alive := 0
	if last := s.lastReply.Load(); last > 0 && time.Now().Unix()-last <= 120 {
		alive = 1
	}
	fmt.Fprintf(w, "# TYPE meshcom_uplink_enabled gauge\nmeshcom_uplink_enabled %d\n# TYPE meshcom_server_connected gauge\nmeshcom_server_connected %d\n", uplink, alive)
	fmt.Fprintf(w, "# TYPE meshcom_process_start_time_seconds gauge\nmeshcom_process_start_time_seconds %d\n# TYPE meshcom_last_reception_seconds gauge\nmeshcom_last_reception_seconds %d\n", s.started, s.lastReception.Load())
	if s.lastReception.Load() > 0 {
		fmt.Fprintf(w, "# TYPE meshcom_last_snr_db gauge\nmeshcom_last_snr_db %g\n# TYPE meshcom_last_level_db gauge\nmeshcom_last_level_db %g\n# TYPE meshcom_last_afc_hz gauge\nmeshcom_last_afc_hz %g\n", math.Float64frombits(s.snr.Load()), math.Float64frombits(s.level.Load()), math.Float64frombits(s.afc.Load()))
	}
	fmt.Fprintf(w, "# TYPE meshcom_last_server_reply_seconds gauge\nmeshcom_last_server_reply_seconds %d\n", s.lastReply.Load())
	fmt.Fprintf(w, "# TYPE meshcom_beacon_enabled gauge\nmeshcom_beacon_enabled %d\n", s.beaconEnabled.Load())
	fmt.Fprintf(w, "# TYPE meshcom_last_beacon_seconds gauge\nmeshcom_last_beacon_seconds %d\n", s.lastBeacon.Load())
}

// uplink owns a connected socket, so only replies from the configured server
// are read. It never routes downlink traffic to a radio or to the decoder.
type uplink struct {
	mu       sync.Mutex
	conn     net.Conn
	server   string
	identity Identity
	last     atomic.Int64
	stats    *Counters
	logger   *slog.Logger
}

func (u *uplink) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != nil {
		u.conn.Close()
		u.conn = nil
	}
}
func (u *uplink) send(ctx context.Context, b []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != nil && time.Since(time.Unix(u.last.Load(), 0)) > 120*time.Second {
		u.conn.Close()
		u.conn = nil
	}
	if u.conn == nil {
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "udp", u.server)
		if err != nil {
			return err
		}
		u.conn = conn
		u.stats.serverCall.Store("")
		u.last.Store(time.Now().Unix())
		go u.drain(conn)
		// A DATA-triggered reconnect must register before uploading that frame.
		if !bytes.HasPrefix(b, []byte("KEEP")) {
			conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err = conn.Write(u.identity.Keep()); err != nil {
				conn.Close()
				u.conn = nil
				return err
			}
			u.stats.keeps.Add(1)
		}
	}
	u.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := u.conn.Write(b)
	if err != nil {
		u.conn.Close()
		u.conn = nil
	}
	return err
}
func (u *uplink) drain(c net.Conn) {
	defer func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.conn == c {
			c.Close()
			u.conn = nil
		}
	}()
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		if n < 4 {
			continue
		}
		kind := string(buf[:4])
		if kind != "BEAT" && kind != "GATE" && kind != "CONF" {
			continue
		}
		u.mu.Lock()
		if u.conn == c {
			now := time.Now().Unix()
			u.last.Store(now)
			u.stats.lastReply.Store(now)
			u.stats.replies.Add(1)
			reported := ""
			// PA BEAT: "BEAT", TLV tag 0, byte length, callsign, more TLVs.
			if kind == "BEAT" && n >= 6 && buf[4] == 0 && buf[5] > 0 && buf[5] <= 9 && n >= 6+int(buf[5]) {
				call, e := meshcom.CanonicalGatewayCall(string(buf[6 : 6+int(buf[5])]))
				if e == nil {
					reported = call
					u.stats.serverCall.Store(call)
				}
			}
			if u.logger != nil {
				u.logger.Debug("server reply", "kind", kind, "bytes", n, "reported_callsign", reported)
				if reported != "" && reported != u.identity.Callsign {
					u.logger.Warn("server callsign mismatch", "configured", u.identity.Callsign, "reported", reported)
				}
			}
		}
		u.mu.Unlock()
	}
}

// Run consumes one lorarx JSON object per UDP datagram. Valid receptions are
// written as JSONL to output; diagnostics use logger. No live server is needed
// for parse-only operation or local tests.
func Run(ctx context.Context, c Config, output io.Writer, logger *slog.Logger) error {
	id, err := c.Validate()
	if err != nil {
		return err
	}
	addr, err := net.ResolveUDPAddr("udp", c.Listen)
	if err != nil {
		return err
	}
	sock, err := net.ListenUDP("udp", addr)
	if err != nil {
		return err
	}
	defer sock.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stats := Counters{identity: id, started: time.Now().Unix(), uplinkEnabled: c.Server != ""}
	if c.Beacon.Enabled {
		stats.beaconEnabled.Store(1)
	}
	if c.Metrics != "" {
		listener, err := net.Listen("tcp", c.Metrics)
		if err != nil {
			return err
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", &stats)
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
		defer srv.Close()
		go func() {
			if e := srv.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
				logger.Error("metrics server failed", "error", e)
				cancel()
			}
		}()
	}
	u := &uplink{server: c.Server, identity: id, stats: &stats, logger: logger}
	defer u.close()
	var workers sync.WaitGroup
	if c.Server != "" {
		workers.Add(1)
		go func() {
			defer workers.Done()
			timer := time.NewTicker(30 * time.Second)
			defer timer.Stop()
			keep := func() {
				if e := u.send(ctx, id.Keep()); e != nil {
					stats.failures.Add(1)
					logger.Warn("KEEP failed", "error", e)
				} else {
					stats.keeps.Add(1)
				}
			}
			var seed [2]byte
			rand.Read(seed[:])
			sequence := uint32(binary.LittleEndian.Uint16(seed[:]))
			beacon := func() {
				mid := ((id.ID & 0x3fffff) << 10) | (sequence & 0x3ff)
				sequence++
				frame, e := c.Beacon.PositionFrame(id, mid)
				if e == nil {
					zero := 0.0
					e = u.send(ctx, id.Data(Reception{Level: &zero, SNR: &zero}, frame, nil))
				}
				if e != nil {
					stats.beaconErrors.Add(1)
					stats.failures.Add(1)
					logger.Warn("position beacon failed", "error", e)
				} else {
					stats.beacons.Add(1)
					stats.lastBeacon.Store(time.Now().Unix())
					logger.Info("position beacon sent", "callsign", id.Callsign, "id", mid, "latitude", *c.Beacon.Latitude, "longitude", *c.Beacon.Longitude, "payload", frame.Payload)
				}
			}
			var beaconTick <-chan time.Time
			if c.Beacon.Enabled {
				t := time.NewTicker(time.Duration(c.Beacon.IntervalSeconds) * time.Second)
				defer t.Stop()
				beaconTick = t.C
			}
			runAnnouncements(ctx, timer.C, beaconTick, keep, beacon)
		}()
	}
	defer func() { cancel(); workers.Wait() }()
	logger.Info("MeshCom RX-only gateway listening", "listen", sock.LocalAddr(), "server", c.Server, "callsign", id.Callsign, "beacon_enabled", c.Beacon.Enabled)
	dedup := NewDedup(time.Duration(c.DedupSeconds)*time.Second, 8192)
	encode := json.NewEncoder(output)
	buf := make([]byte, 65536)
	for ctx.Err() == nil {
		sock.SetReadDeadline(time.Now().Add(time.Second))
		n, _, e := sock.ReadFromUDP(buf)
		if e != nil {
			if ne, ok := e.(net.Error); ok && ne.Timeout() {
				continue
			}
			return e
		}
		stats.received.Add(1)
		rx, f, e := DecodeJSON(buf[:n])
		if rx.Net != nil && *rx.Net == 0x2b && rx.CRC != nil && *rx.CRC == 1 {
			stats.phyValid.Add(1)
		}
		if e != nil {
			stats.rejected.Add(1)
			reason := RejectJSON
			var rejection *Rejection
			if errors.As(e, &rejection) {
				reason = rejection.Reason
			}
			stats.reasons[reason].Add(1)
			logger.Debug("reception rejected", "error", e, "reason", rejectNames[reason], "net", rx.Net, "crc", rx.CRC, "inverted", rx.Invers, "sf", rx.SF, "bandwidth_hz", rx.Bandwidth, "level_db", rx.Level, "snr_db", rx.SNR, "afc_hz", rx.AFC, "bytes", len(rx.Payload), "payload_hex", fmt.Sprintf("%x", rx.Payload[:min(len(rx.Payload), 255)]))
			continue
		}
		stats.valid.Add(1)
		stats.lastReception.Store(time.Now().Unix())
		stats.level.Store(math.Float64bits(*rx.Level))
		stats.snr.Store(math.Float64bits(*rx.SNR))
		stats.afc.Store(math.Float64bits(rx.AFC))
		if f.ViaServer && f.Type != "@" {
			stats.serverOrigin.Add(1)
			continue
		}
		now := time.Now()
		if dedup.Seen(f, now) {
			stats.duplicates.Add(1)
			continue
		}
		if e = encode.Encode(struct {
			Time  time.Time `json:"time"`
			Frame any       `json:"frame"`
			Radio Reception `json:"radio"`
		}{now.UTC(), f, rx}); e != nil {
			return e
		}
		if c.Server != "" {
			if e = u.send(ctx, id.Data(rx, f, c.RSSIOffsetDB)); e != nil {
				stats.failures.Add(1)
				logger.Warn("DATA failed", "error", e)
				continue
			}
			stats.forwarded.Add(1)
		}
		dedup.Mark(f, now)
	}
	return nil
}

// Nil beaconTicks disables both the startup announcement and periodic beacons.
func runAnnouncements(ctx context.Context, keepTicks, beaconTicks <-chan time.Time, keep, beacon func()) {
	if ctx.Err() != nil {
		return
	}
	keep()
	if beaconTicks != nil && ctx.Err() == nil {
		beacon()
	}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-keepTicks:
			keep()
		case <-beaconTicks:
			beacon()
		}
	}
}

func ReadConfig(r io.Reader) (Config, error) {
	c := DefaultConfig()
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return c, fmt.Errorf("expected one config object")
	}
	c.Callsign = strings.ToUpper(c.Callsign)
	i, err := c.Validate()
	if err == nil && c.Server != "" {
		c.Callsign = i.Callsign
	}
	return c, err
}
