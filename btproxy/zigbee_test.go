package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestASHVectors(t *testing.T) {
	// RST as every EZSP host sends it (UG101): C0 38 BC 7E
	if got := append(ashEncode([]byte{ashRST}), ashFlag); !bytes.Equal(got, []byte{0xC0, 0x38, 0xBC, 0x7E}) {
		t.Fatalf("RST frame % x", got)
	}
	// RSTACK from UG101: C1 02 02 9B 7B 7E (version 2, reset code 2: power on)
	f, err := ashDecode([]byte{0xC1, 0x02, 0x02, 0x9B, 0x7B})
	if err != nil || !bytes.Equal(f, []byte{0xC1, 0x02, 0x02}) {
		t.Fatalf("RSTACK %x %v", f, err)
	}
	// the pseudo-random sequence starts 42 21 A8 54 2A (UG101)
	if got := ashRandomize(make([]byte, 5)); !bytes.Equal(got, []byte{0x42, 0x21, 0xA8, 0x54, 0x2A}) {
		t.Fatalf("random % x", got)
	}
	// stuffing round trip over every reserved byte
	in := []byte{0x00, 0x7E, 0x7D, 0x11, 0x13, 0x18, 0x1A, 0xFF}
	out, err := ashDecode(ashEncode(in))
	if err != nil || !bytes.Equal(out, in) {
		t.Fatalf("stuffing % x %v", out, err)
	}
	if bytes.ContainsAny(ashEncode(in), "\x7e\x11\x13\x18\x1a") {
		t.Fatal("reserved byte left unstuffed")
	}
}

// fakeNCP answers RST with RSTACK, acknowledges DATA frames and answers EZSP commands with handler.
type fakeNCP struct {
	t       *testing.T
	conn    net.Conn
	handler func(id byte, params []byte) []byte
	txSeq   byte
	rxSeq   byte
	sent    chan []byte // EZSP frames from the host
	dropAck int         // acknowledgements not sent (the host must retransmit)
	rsts    atomic.Int32
	boot    time.Duration // RST to RSTACK; an RST meanwhile starts over
	booting *time.Timer
	errored bool // answers RST with an ERROR frame first
}

func (n *fakeNCP) write(frame []byte) { _, _ = n.conn.Write(append(ashEncode(frame), ashFlag)) }

func (n *fakeNCP) data(ezsp []byte) {
	n.write(append([]byte{n.txSeq<<4 | n.rxSeq}, ashRandomize(ezsp)...))
	n.txSeq = (n.txSeq + 1) & 7
}

func (n *fakeNCP) run() {
	r := bufio.NewReader(n.conn)
	var buf []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return
		}
		switch b {
		case ashCancel:
			buf = buf[:0]
			continue
		case ashFlag:
		default:
			buf = append(buf, b)
			continue
		}
		f, err := ashDecode(buf)
		buf = buf[:0]
		if err != nil {
			n.t.Errorf("fake NCP: %v", err)
			continue
		}
		c := f[0]
		switch {
		case c == ashRST:
			n.rsts.Add(1)
			n.txSeq, n.rxSeq = 0, 0
			if n.errored {
				n.write([]byte{ashERROR, 2, 0x51})
			}
			if n.booting != nil {
				n.booting.Stop()
			}
			n.booting = time.AfterFunc(n.boot, func() { n.write([]byte{ashRSTACK, 2, 0x0B}) })
		case c&0x80 == 0:
			if c>>4&7 != n.rxSeq {
				continue // a retransmission of a frame already taken
			}
			if n.dropAck > 0 {
				n.dropAck--
				continue
			}
			n.rxSeq = (n.rxSeq + 1) & 7
			n.write([]byte{0x80 | n.rxSeq})
			ezsp := ashRandomize(f[1:])
			n.sent <- ezsp
			// the reply has the request's format
			var head, params []byte
			var id byte
			switch ezsp[2] {
			case ezspVersion: // legacy: only the version command
				head, id, params = []byte{ezsp[0], 0x80, ezsp[2]}, ezsp[2], ezsp[3:]
			case 0xFF: // EZSP 5..7
				head, id, params = []byte{ezsp[0], 0x80, 0xFF, 0x00, ezsp[4]}, ezsp[4], ezsp[5:]
			case 0x01: // EZSP 8+: 16-bit frame id
				head, id, params = []byte{ezsp[0], 0x80, 0x01, ezsp[3], ezsp[4]}, ezsp[3], ezsp[5:]
			default:
				n.t.Errorf("fake NCP: frame % x", ezsp)
				continue
			}
			if rsp := n.handler(id, params); rsp != nil {
				n.data(append(head, rsp...))
			}
		}
	}
}

func newPair(t *testing.T, handler func(byte, []byte) []byte) (*EZSP, *fakeNCP) {
	host, chip := net.Pipe()
	t.Cleanup(func() { host.Close(); chip.Close() })
	n := &fakeNCP{t: t, conn: chip, handler: handler, sent: make(chan []byte, 64)}
	go n.run()
	e := NewEZSP()
	e.ash = NewASH(host, e.Received)
	go e.ash.Run()
	return e, n
}

func TestEZSPOverASH(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte {
		switch id {
		case ezspVersion:
			return []byte{7, 2, 0x30, 0x65}
		case ezspGetEui64:
			return binary.LittleEndian.AppendUint64(nil, 0x842e14fffe54e195)
		}
		return []byte{0}
	})
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	proto, _, stack, err := e.Version()
	if err != nil || proto != 7 || stack != 0x6530 {
		t.Fatalf("version %d %x %v", proto, stack, err)
	}
	if got := <-n.sent; !bytes.Equal(got, []byte{0, 0, ezspVersion, 7}) || len(n.sent) > 0 {
		t.Fatalf("version command % x, %d more", got, len(n.sent))
	}
	n.dropAck = 1 // the next frame is lost once: the host retransmits it
	ieee, err := e.Eui64()
	if err != nil || ieeeString(ieee) != "84:2e:14:ff:fe:54:e1:95" {
		t.Fatalf("eui64 %x %v", ieee, err)
	}
	// more than 8 commands: sequence numbers wrap
	for i := 0; i < 20; i++ {
		if err := e.SetConfig(ezspConfigStackProf, 2); err != nil {
			t.Fatal(i, err)
		}
	}
	// a callback in between is handed over, not taken as a reply
	n.data([]byte{0x00, 0x90, 0xFF, 0x00, ezspStackStatus, emberNetworkUp})
	select {
	case cb := <-e.Callbacks:
		if cb.ID != ezspStackStatus || cb.Data[0] != emberNetworkUp {
			t.Fatalf("callback %+v", cb)
		}
	case <-time.After(time.Second):
		t.Fatal("no callback")
	}
	// a reset nobody asked for (the chip rebooted): the link counts as lost
	n.write([]byte{ashRSTACK, 2, 0x03})
	select {
	case <-e.ash.Lost:
	case <-time.After(time.Second):
		t.Fatal("unsolicited RSTACK not noticed")
	}
}

// TestResetStartup takes the RSTACK a chip sends after a reset of its own, even before Reset is called, without
// sending RST.
func TestResetStartup(t *testing.T) {
	e, n := newPair(t, nil)
	n.write([]byte{ashRSTACK, 2, 0x02})
	if err := e.ash.Reset(time.Second, time.Second); err != nil {
		t.Fatal(err)
	}
	if r := n.rsts.Load(); r != 0 {
		t.Fatalf("%d RSTs sent", r)
	}
}

// TestResetStale: Reset(0, …) sends RST even with an older RSTACK buffered (the fatal path must take the network down).
func TestResetStale(t *testing.T) {
	for i := 0; i < 10; i++ { // without the drain, select picks the stale RSTACK about half the time
		e, n := newPair(t, nil)
		n.write([]byte{ashRSTACK, 2, 0x02})
		for deadline := time.Now().Add(time.Second); len(e.ash.rstack) == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("stale RSTACK not buffered")
			}
		}
		if err := e.ash.Reset(0, time.Second); err != nil {
			t.Fatal(err)
		}
		if r := n.rsts.Load(); r != 1 {
			t.Fatalf("%d RSTs sent", r)
		}
	}
}

// TestResetSlowChip: a chip that takes longer than the RSTACK timeout to start, and starts over on every RST.
func TestResetSlowChip(t *testing.T) {
	e, n := newPair(t, nil)
	n.boot = 300 * time.Millisecond
	if err := e.ash.Reset(0, 200*time.Millisecond); err == nil {
		t.Fatal("an RST every 200 ms let the chip start")
	}
	e, n = newPair(t, nil)
	n.boot = 300 * time.Millisecond
	if err := e.ash.Reset(200*time.Millisecond, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if r := n.rsts.Load(); r != 1 {
		t.Fatalf("%d RSTs sent", r)
	}
}

// TestResetError: an ERROR frame during the reset does not fail the link.
func TestResetError(t *testing.T) {
	e, n := newPair(t, func(byte, []byte) []byte { return []byte{7, 2, 0x30, 0x65} })
	n.errored = true
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Version(); err != nil {
		t.Fatal(err)
	}
}

func TestEZSPFrames(t *testing.T) {
	for _, c := range []struct {
		protocol byte
		head     []byte
	}{
		{0, []byte{5, 0x00, 0x34}},
		{7, []byte{5, 0x00, 0xFF, 0x00, 0x34}},
		{8, []byte{5, 0x00, 0x01, 0x34, 0x00}},
		{13, []byte{5, 0x00, 0x01, 0x34, 0x00}},
	} {
		if got := ezspHeader(c.protocol, 5, ezspSendUnicast); !bytes.Equal(got, c.head) {
			t.Errorf("EZSP %d header % x, want % x", c.protocol, got, c.head)
		}
	}
	for _, c := range []struct {
		protocol byte
		frame    []byte
		id       uint16
		data     []byte
		ok       bool
	}{
		{0, []byte{1, 0x80, 0x00, 13, 2, 0x00, 0x75}, ezspVersion, []byte{13, 2, 0x00, 0x75}, true},
		{7, []byte{1, 0x80, 0x00, 7, 2, 0x20, 0x66}, ezspVersion, []byte{7, 2, 0x20, 0x66}, true},
		{7, []byte{1, 0x90, 0xFF, 0x00, 0x19, 0x90}, ezspStackStatus, []byte{0x90}, true},
		{7, []byte{1, 0x90, 0xFF, 0x00}, 0, nil, false},
		{13, []byte{1, 0x90, 0x01, 0x19, 0x00, 0x90}, ezspStackStatus, []byte{0x90}, true},
		{13, []byte{1, 0x90, 0x01, 0x19, 0x01, 0x90}, 0x0119, []byte{0x90}, true},
		{13, []byte{1, 0x90, 0x01, 0x19}, 0, nil, false},
	} {
		seq, _, id, data, ok := ezspParse(c.protocol, c.frame)
		if ok != c.ok || ok && (seq != 1 || id != c.id || !bytes.Equal(data, c.data)) {
			t.Errorf("EZSP %d % x: %d 0x%04X % x %v", c.protocol, c.frame, seq, id, data, ok)
		}
	}
}

// TestVersion13 negotiates as with EmberZNet 7.5.0: a version command for 7 in the legacy format, then one for 13
// in the EZSP 8 format; every command after that has that format.
func TestVersion13(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte {
		switch id {
		case ezspVersion:
			return []byte{13, 2, 0x00, 0x75}
		case ezspGetNodeID:
			return []byte{0x34, 0x12}
		}
		return []byte{0}
	})
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	proto, _, stack, err := e.Version()
	if err != nil || proto != 13 || stack != 0x7500 {
		t.Fatalf("version %d %x %v", proto, stack, err)
	}
	for _, want := range [][]byte{{0, 0, ezspVersion, 7}, {1, 0, 0x01, ezspVersion, 0, 13}} {
		if got := <-n.sent; !bytes.Equal(got, want) {
			t.Fatalf("version command % x, want % x", got, want)
		}
	}
	nwk, err := e.NodeID()
	if err != nil || nwk != 0x1234 {
		t.Fatalf("getNodeId %x %v", nwk, err)
	}
	if got := <-n.sent; !bytes.Equal(got, []byte{2, 0, 0x01, ezspGetNodeID, 0}) {
		t.Fatalf("getNodeId % x", got)
	}
	n.data([]byte{0x00, 0x90, 0x01, ezspStackStatus, 0x00, emberNetworkUp})
	select {
	case cb := <-e.Callbacks:
		if cb.ID != ezspStackStatus || cb.Data[0] != emberNetworkUp {
			t.Fatalf("callback %+v", cb)
		}
	case <-time.After(time.Second):
		t.Fatal("no callback")
	}
}

func TestVersionUnsupported(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{14, 2, 0x00, 0x80} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	proto, _, _, err := e.Version()
	if err != nil || proto != 14 {
		t.Fatalf("version %d %v", proto, err)
	}
	<-n.sent
	if len(n.sent) > 0 || e.protocol != 0 {
		t.Fatalf("asked again for EZSP 14 (frame format %d)", e.protocol)
	}
}

func TestAddEndpointLayout(t *testing.T) {
	e, n := newPair(t, func(byte, []byte) []byte { return []byte{0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 7 // as after the version command
	if err := e.AddEndpoint(1, 0x0104, 0x0100, []uint16{0, 3, 6}, []uint16{6}); err != nil {
		t.Fatal(err)
	}
	got := <-n.sent
	want := []byte{0, 0, 0xFF, 0, ezspAddEndpoint, 1, 0x04, 0x01, 0x00, 0x01, 0, 3, 1, 0, 0, 3, 0, 6, 0, 6, 0}
	if !bytes.Equal(got, want) {
		t.Fatalf("addEndpoint\n got % x\nwant % x", got, want)
	}
	// the button's endpoint: no input clusters
	if err := e.AddEndpoint(2, 0x0104, 0x0000, nil, []uint16{6}); err != nil {
		t.Fatal(err)
	}
	got = <-n.sent
	want = []byte{1, 0, 0xFF, 0, ezspAddEndpoint, 2, 0x04, 0x01, 0x00, 0x00, 0, 0, 1, 6, 0}
	if !bytes.Equal(got, want) {
		t.Fatalf("addEndpoint\n got % x\nwant % x", got, want)
	}
}

func TestSetPolicyLayout(t *testing.T) {
	for _, c := range []struct {
		protocol byte
		want     []byte
	}{
		{7, []byte{0, 0, 0xFF, 0, ezspSetPolicy, 0x01, 0x11}},
		{13, []byte{0, 0, 0x01, ezspSetPolicy, 0, 0x01, 0x11}},
	} {
		e, n := newPair(t, func(byte, []byte) []byte { return []byte{0} })
		if err := e.ash.Reset(0, time.Second); err != nil {
			t.Fatal(err)
		}
		e.protocol = c.protocol
		if err := e.SetPolicy(ezspPolicyBinding, ezspAllowBinding); err != nil {
			t.Fatal(err)
		}
		if got := <-n.sent; !bytes.Equal(got, c.want) {
			t.Errorf("EZSP %d setPolicy\n got % x\nwant % x", c.protocol, got, c.want)
		}
	}
}

func TestTrustCenterJoinPolicyLayout(t *testing.T) {
	for _, c := range []struct {
		protocol byte
		decision byte
		want     []byte
	}{
		// EZSP ≥8: the decision is a bitmask, 0x03 = ALLOW_JOINS | ALLOW_UNSECURED_REJOINS.
		{13, ezspDecisionV8AllowJoinsRejoins, []byte{0, 0, 0x01, ezspSetPolicy, 0, 0, 0x03}},
		// EZSP ≤7: the decision is an enum8 where 0x03 would decode as
		// DISALLOW_ALL_JOINS_AND_REJOINS; the host must send 0x01 instead.
		{7, ezspDecisionV7PreconfiguredKey, []byte{0, 0, 0xFF, 0, ezspSetPolicy, 0, 0x01}},
	} {
		e, n := newPair(t, func(byte, []byte) []byte { return []byte{0} })
		if err := e.ash.Reset(0, time.Second); err != nil {
			t.Fatal(err)
		}
		e.protocol = c.protocol
		if err := e.SetPolicy(ezspPolicyTrustCenter, c.decision); err != nil {
			t.Fatal(err)
		}

		if got := <-n.sent; !bytes.Equal(got, c.want) {
			t.Errorf("set trust-center policy (EZSP %d)\n got % x\nwant % x", c.protocol, got, c.want)
		}
	}
}

func TestInitialSecurityStateLayout(t *testing.T) {
	e, n := newPair(t, func(byte, []byte) []byte { return []byte{0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	if err := e.SetInitialSecurityState(); err != nil {
		t.Fatal(err)
	}
	got := <-n.sent
	if len(got) != 5+43 || !bytes.Equal(got[:5], []byte{0, 0, 1, 0x68, 0}) {
		t.Fatalf("setInitialSecurityState header/length % x", got)
	}
	state := got[5:]
	if binary.LittleEndian.Uint16(state) != 0x1904 {
		t.Fatalf("security bitmask 0x%04X", binary.LittleEndian.Uint16(state))
	}
	if !bytes.Equal(state[2:18], []byte("ZigBeeAlliance09")) {
		t.Fatalf("preconfigured key %q", state[2:18])
	}
	for i, b := range state[18:] {
		if b != 0 {
			t.Fatalf("security state byte %d = 0x%02X", i+18, b)
		}
	}
}

func TestCountersLine(t *testing.T) {
	got := countersLine([]uint16{3, 9, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2})
	want := "macRx bcast=3 macTx bcast=9 JOIN ind=2"
	if got != want {
		t.Fatalf("countersLine\n got %q\nwant %q", got, want)
	}
	if countersLine(nil) != "all zero" {
		t.Fatal("empty counters")
	}
}

func TestReadCountersLayout(t *testing.T) {
	e, n := newPair(t, func(byte, []byte) []byte {
		return []byte{0x03, 0x00, 0x09, 0x00} // values [3, 9] as little-endian uint16s
	})
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	v, err := e.ReadCounters()
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 2 || v[0] != 3 || v[1] != 9 {
		t.Fatalf("counters %v", v)
	}
	want := []byte{0, 0, 1, 0xF1}
	if got := <-n.sent; !bytes.Equal(got[:4], want) {
		t.Fatalf("readCounters\n got % x\nwant % x", got[:4], want)
	}
}

func TestChildDataLayout(t *testing.T) {
	e, n := newPair(t, func(byte, []byte) []byte {
		return []byte{0, 0x12, 0x15, 0xCD, 0x3B, 0x90, 0x38, 0xC1, 0xA4, 0x04, 0x57, 0x97}
	})
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 7
	c, err := e.ChildData(3)
	if err != nil {
		t.Fatal(err)
	}
	if c.NWK != 0x9757 || c.IEEE != 0xA4C138903BCD1512 || c.Type != 4 {
		t.Fatalf("child data %+v", c)
	}
	want := []byte{0, 0, 0xFF, 0, 0x4A, 3}
	if got := <-n.sent; !bytes.Equal(got, want) {
		t.Fatalf("getChildData\n got % x\nwant % x", got, want)
	}
}

// TestEndpoint answers a Read Attributes of the Basic cluster as ZHA's interview sends it.
func TestEndpoint(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{0, 0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 7 // as after the version command
	h := &zigbeeHost{ezsp: e, led: newGatewayLED()}
	// incomingMessageHandler: unicast from 0x0000 ep 1 to ep 1, Basic, read manufacturer, model, 0x1234
	aps := APSFrame{Profile: 0x0104, Cluster: 0, SrcEP: 1, DstEP: 1, Seq: 9}
	zcl := []byte{0x00, 0x42, zclReadAttrs, 0x04, 0x00, 0x05, 0x00, 0x34, 0x12}
	d := aps.put([]byte{0})
	d = append(d, 0xFF, 0xC0, 0x00, 0x00, 0, 0, byte(len(zcl)))
	d = append(d, zcl...)
	in, ok := parseIncoming(d)
	if !ok || in.Sender != 0 || in.APS != aps || !bytes.Equal(in.Msg, zcl) {
		t.Fatalf("parseIncoming %+v %v", in, ok)
	}
	h.incoming(in)
	got := <-n.sent
	if got[4] != ezspSendUnicast {
		t.Fatalf("sent 0x%02X", got[4])
	}
	// type, destination, aps(11), tag, length, message
	msg := got[5+3+11+2:]
	want := []byte{0x18, 0x42, zclReadAttrsRsp, 0x04, 0x00, 0, 0x42, 6}
	want = append(want, "Xiaomi"...)
	want = append(want, 0x05, 0x00, 0, 0x42, byte(len(zbModel)))
	want = append(want, zbModel...)
	want = append(want, 0x34, 0x12, zclUnsupAttr)
	if !bytes.Equal(msg, want) {
		t.Fatalf("read response\n got % x\nwant % x", msg, want)
	}
	sentAPS, _ := parseAPS(got[8:])
	if sentAPS.DstEP != 1 || sentAPS.SrcEP != 1 || sentAPS.Cluster != 0 || sentAPS.Profile != 0x0104 {
		t.Fatalf("response APS %+v", sentAPS)
	}

	// a command for an unknown cluster gets a default response "unsupported cluster"
	in.APS.Cluster = 0x0201 // thermostat
	in.Msg = []byte{0x01, 0x43, 0x00}
	h.incoming(in)
	got = <-n.sent
	if msg := got[5+3+11+2:]; !bytes.Equal(msg, []byte{0x18, 0x43, zclDefaultRsp, 0x00, zclUnsupCluster}) {
		t.Fatalf("default response % x", msg)
	}

	// a group frame gets no answer
	in.Type = 2
	in.APS.Cluster = 0
	in.Msg = zcl
	h.incoming(in)
	select {
	case got := <-n.sent:
		t.Fatalf("answered a group frame: % x", got)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestReadButton(t *testing.T) {
	ev := func(typ uint16, value int32) []byte {
		b := make([]byte, 16)
		binary.LittleEndian.PutUint16(b[8:], typ)
		binary.LittleEndian.PutUint16(b[10:], 0x198)
		binary.LittleEndian.PutUint32(b[12:], uint32(value))
		return b
	}
	// as recorded on the gateway: key 102 value 0 (down), EV_SYN, value 1 (up), EV_SYN
	var in []byte
	in = append(in, ev(1, 0)...)
	in = append(in, ev(0, 0)...)
	in = append(in, ev(1, 1)...)
	in = append(in, ev(0, 0)...)
	in = append(in, ev(1, 1)...) // a stray up (the program started while the button was down): no press
	events := make(chan buttonEvent, 4)
	readButton(bytes.NewReader(in), events)
	if len(events) != 1 || (<-events) != buttonShort {
		t.Fatalf("%d events", len(events))
	}
}

func TestButtonClassifier(t *testing.T) {
	for n, want := range []buttonAction{buttonSingle, buttonDouble, buttonTriple, buttonMultiple, buttonMultiple} {
		var c buttonClassifier
		for i := 0; i <= n; i++ {
			c.short()
		}
		got, ok := c.flush()
		if !ok || got != want {
			t.Errorf("%d clicks: %q (want %q)", n+1, got, want)
		}
		if _, ok := c.flush(); ok {
			t.Error("flush did not reset the click count")
		}
	}
	var c buttonClassifier
	c.short()
	if got, _ := c.flush(); got != buttonSingle {
		t.Fatalf("first click %q", got)
	}
	if got, _ := c.flush(); got != "" {
		t.Fatalf("unexpected second action %q", got)
	}
}

func TestButtonZCL(t *testing.T) {
	for _, tc := range []struct {
		action  buttonAction
		cluster uint16
		cmd     byte
		payload []byte
		bind    bool
	}{
		{buttonSingle, clOnOff, 0x02, nil, true},
		{buttonDouble, clOnOff, 0x01, nil, true},
		{buttonTriple, clOnOff, 0x00, nil, true},
		{buttonMultiple, clOnOff, 0x40, []byte{0, 0}, false},
		{buttonLongPress, clIdentify, 0x00, []byte{3, 0}, false},
	} {
		cluster, cmd, payload, bind := buttonZCL(tc.action)
		if cluster != tc.cluster || cmd != tc.cmd || !bytes.Equal(payload, tc.payload) || bind != tc.bind {
			t.Errorf("%s: %04X %02X % x %v", tc.action, cluster, cmd, payload, bind)
		}
	}
}

func TestParseEPID(t *testing.T) {
	v, err := parseEPID("a7:50:56:db:25:eb:40:84")
	if err != nil || v != 0xa75056db25eb4084 || ieeeString(v) != "a7:50:56:db:25:eb:40:84" {
		t.Fatalf("%x %v", v, err)
	}
}

func TestColours(t *testing.T) {
	// every LED colour survives the round trip through the xy ZHA shows
	for i := 1; i < 8; i++ {
		c := [3]bool{i&4 != 0, i&2 != 0, i&1 != 0}
		if got := xyToPins(pinsToXY(c)); got != c {
			t.Errorf("%v -> %v", c, got)
		}
	}
	// as Home Assistant sends them (xy x 65535): orange (255, 165, 0: xy 0.562, 0.416) is nearest to yellow, red-orange
	// (255, 80, 0: xy 0.663, 0.331) to red, blue (0, 0, 255: xy 0.136, 0.040) to blue
	if got := xyToPins(36830, 27263); got != [3]bool{true, true, false} {
		t.Errorf("orange -> %v", got)
	}
	if got := xyToPins(43449, 21679); got != [3]bool{true, false, false} {
		t.Errorf("red-orange -> %v", got)
	}
	if got := xyToPins(8913, 2621); got != [3]bool{false, false, true} {
		t.Errorf("blue -> %v", got)
	}
}

func TestGetConfigLayout(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{0, 32, 0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	v, err := e.GetConfig(ezspConfigMaxEndDeviceChildren)
	if err != nil || v != 32 {
		t.Fatalf("getConfig = %d, %v", v, err)
	}
	want := []byte{0, 0, 1, ezspGetConfigValue, 0, ezspConfigMaxEndDeviceChildren}
	if got := <-n.sent; !bytes.Equal(got, want) {
		t.Fatalf("getConfigurationValue\n got % x\nwant % x", got, want)
	}
}

func TestNetworkInitLayout(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	if err := e.NetworkInit(); err != nil {
		t.Fatal(err)
	}
	want := []byte{0, 0, 1, ezspNetworkInit, 0, 0x00, 0x00}
	if got := <-n.sent; !bytes.Equal(got, want) {
		t.Fatalf("networkInit\n got % x\nwant % x", got, want)
	}
}

func TestImportTransientKeyLayout(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	if err := e.ImportTransientKey(0xFFFFFFFFFFFFFFFF, []byte("ZigBeeAlliance09")); err != nil {
		t.Fatal(err)
	}
	got := <-n.sent
	want := append([]byte{0, 0, 1, 0x11, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, []byte("ZigBeeAlliance09")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("importTransientKey\n got % x\nwant % x", got, want)
	}
}

func TestPermitOpenedSendsPermitJoining(t *testing.T) {
	e, n := newPair(t, func(id byte, p []byte) []byte { return []byte{0} })
	if err := e.ash.Reset(0, time.Second); err != nil {
		t.Fatal(err)
	}
	e.protocol = 13
	origPins := ledPins
	t.Cleanup(func() { ledPins = origPins })
	dir := t.TempDir()
	for i := range ledPins {
		ledPins[i] = filepath.Join(dir, string(rune('0'+i)))
		if err := os.WriteFile(ledPins[i], []byte("0"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := &zigbeeHost{ezsp: e, led: newGatewayLED()}
	h.ledBase(ledBlue)
	if got := readPins(); got != ledBlue {
		t.Fatalf("base LED = %v, want %v", got, ledBlue)
	}

	h.permitOpened(0x0000, 120, 1)
	if got := <-n.sent; !bytes.Equal(got, []byte{0, 0, 1, ezspPermitJoining, 0, 120}) {
		t.Fatalf("permitJoining open\n got % x", got)
	}
	if got := readPins(); got != ledGreen {
		t.Fatalf("permit LED = %v, want immediate %v", got, ledGreen)
	}
	// A short diagnostic flash must not permanently cancel the active permit-join window.
	h.led.flashColour(ledRed, 20*time.Millisecond, 30*time.Millisecond)
	time.Sleep(60 * time.Millisecond)
	h.led.mu.Lock()
	active := h.led.permitActive && h.led.identify != nil
	h.led.mu.Unlock()
	if !active {
		t.Fatal("permit-join blink did not resume after short flash")
	}

	h.permitOpened(0x0000, 0, 1)
	// drain readCounters frame if sent during permitOpened(120)
	var cmd []byte
	for len(cmd) == 0 {
		f := <-n.sent
		if f[3] == ezspPermitJoining {
			cmd = f
		}
	}
	if !bytes.Equal(cmd[3:], []byte{ezspPermitJoining, 0, 0}) {
		t.Fatalf("permitJoining close\n got % x", cmd)
	}
	if got := readPins(); got != ledBlue {
		t.Fatalf("after permit close LED = %v, want %v", got, ledBlue)
	}
}
