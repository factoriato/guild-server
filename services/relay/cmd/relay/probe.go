package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/factoriato/guild-server/services/relay/internal/relay"
)

// probeMain implements "relay probe": a minimal relay client for end-to-end
// tests and troubleshooting. It binds with an allocation token, sends DATA to
// the host (or broadcasts, as the host) a few times a second, answers the
// relay's keepalive, and prints what it saw as JSON.
//
//	relay probe -addr 127.0.0.1:7777 -token <bind token> -seconds 12
func probeMain(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:7777", "relay UDP address")
	token := fs.String("token", "", "bind token from the lobby's relay allocation")
	seconds := fs.Int("seconds", 12, "how long to stay connected")
	_ = fs.Parse(args)
	if *token == "" {
		fmt.Fprintln(os.Stderr, "probe: -token is required")
		return 2
	}
	ra, err := net.ResolveUDPAddr("udp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	conn, err := net.DialUDP("udp", nil, ra)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer conn.Close()
	out := map[string]any{"bound": false}
	slot, host := relay.NoSlot, byte(0)
	var seq uint32
	send := func(typ, to byte, body []byte) {
		seq++
		_, _ = conn.Write(relay.Encode(relay.Header{Type: typ, From: slot, To: to, Seq: seq}, body))
	}
	send(relay.TypeBind, relay.Broadcast, []byte(*token))
	deadline := time.Now().Add(time.Duration(*seconds) * time.Second)
	received, pings := 0, 0
	lastSend := time.Time{}
	buf := make([]byte, 2048)
	for time.Now().Before(deadline) {
		if out["bound"] == true && time.Since(lastSend) > 200*time.Millisecond {
			to := host
			if byte(slot) == host {
				to = relay.Broadcast
			}
			send(relay.TypeData, to, []byte("probe"))
			ts := make([]byte, 8)
			binary.LittleEndian.PutUint64(ts, uint64(time.Now().UnixMicro()))
			send(relay.TypePing, relay.Broadcast, ts)
			lastSend = time.Now()
		}
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := conn.Read(buf)
		if err != nil {
			continue
		}
		h, body, err := relay.Decode(buf[:n])
		if err != nil {
			continue
		}
		switch h.Type {
		case relay.TypeBound:
			slot, host = body[0], body[1]
			out["bound"], out["slot"], out["host"] = true, int(slot), int(host)
		case relay.TypeData:
			received++
		case relay.TypePing:
			pings++
			_, _ = conn.Write(relay.Encode(relay.Header{Type: relay.TypePong, From: slot, To: relay.Broadcast}, body))
		case relay.TypePong:
			if len(body) >= 8 {
				out["rtt_ms"] = float64(time.Now().UnixMicro()-int64(binary.LittleEndian.Uint64(body))) / 1000
			}
		case relay.TypeHostChanged:
			host = body[0]
			out["host"] = int(host)
		case relay.TypeError:
			out["error"] = string(body)
		}
	}
	send(relay.TypeLeave, relay.Broadcast, nil)
	out["data_received"], out["relay_pings"] = received, pings
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
	if out["bound"] != true {
		return 1
	}
	return 0
}
