package main

// EZSP 7 (the gateway's stock EmberZNet 6.6.2) to 13 (EmberZNet 7.x). Only the commands and callbacks the Zigbee
// router needs; their layouts are the same in all of these versions (bellows/ezsp/v4..v13/commands.py).

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	ezspSetRadioPower                 = 0x99
	ezspAddTransientLinkKey           = 0xAF
	ezspImportTransientKey            = 0x0111
	ezspReadCounters                  = 0xF1
	ezspGetValue                      = 0xAA
	ezspSetValue                      = 0xAB
	ezspValueNwkFrameCounter          = 0x23
	ezspVersion                       = 0x00
	ezspAddEndpoint                   = 0x02
	ezspJoinNetwork                   = 0x1F
	ezspNetworkInit                   = 0x17
	ezspLeaveNetwork                  = 0x20
	ezspFindAndRejoinNetwork          = 0x21
	ezspPermitJoining                 = 0x22
	ezspNetworkState                  = 0x18
	ezspStackStatus                   = 0x19 // callback
	ezspGetEui64                      = 0x26
	ezspGetNodeID                     = 0x27
	ezspGetNetworkParams              = 0x28
	ezspGetBinding                    = 0x2C
	ezspSendUnicast                   = 0x34
	ezspSendBroadcast                 = 0x36
	ezspChildJoin                     = 0x23 // callback: a child joined or left
	ezspSendMulticast                 = 0x38
	ezspTrustCenterJoin               = 0x24 // callback: trust center join decision
	ezspMessageSent                   = 0x3F // callback
	ezspIncomingMessage               = 0x45 // callback
	ezspGetConfigValue                = 0x52
	ezspSetConfigValue                = 0x53
	ezspSetPolicy                     = 0x55
	ezspStartScan                     = 0x1A
	ezspEnergyScanResult              = 0x48 // callback: one channel's peak RSSI
	ezspLookupNodeID                  = 0x60
	ezspSecurityState                 = 0x69
	ezspInvalidCommand                = 0x58
	ezspCmdTimeout                    = 5 * time.Second
	ezspProtocolVersion               = 7  // asked for first
	ezspMaxProtocol                   = 13 // EZSP 14 changes command layouts (sl_Status)
	ezspConfigPacketBufs              = 0x01
	ezspConfigStackProf               = 0x0C
	ezspConfigSecLevel                = 0x0D
	ezspConfigMaxEndDeviceChildren    = 0x11
	ezspConfigTrustCenterAddressCache = 0x19
	ezspConfigAppZdoFlags             = 0x2A
	ezspAppReceivesSupportedZDO       = 0x01 // stack still answers; host also sees a copy (e.g. Mgmt_Permit_Join_req 0x0036)
	ezspPolicyTrustCenter             = 0x00 // TRUST_CENTER_POLICY
	ezspPolicyBinding                 = 0x01 // BINDING_MODIFICATION_POLICY
	ezspDecisionV7PreconfiguredKey    = 0x01 // ≤v7 EzspDecisionId: ALLOW_PRECONFIGURED_KEY_JOINS (v7 default)
	ezspDecisionV8AllowJoinsRejoins   = 0x03 // ≥v8 EzspDecisionBitmask: ALLOW_JOINS | ALLOW_UNSECURED_REJOINS (NCP boot default, as herdsman)
	ezspAllowBinding                  = 0x11 // ALLOW_BINDING_MODIFICATION
	ezspErrInvalidID                  = 0x37
	emberSuccess                      = 0x00
	emberNetworkUp                    = 0x90
	emberNetworkDown                  = 0x91
	emberNotJoined                    = 0x93
	emberNodeTypeRouter               = 0x02
	emberOutgoingDirect               = 0x00
	emberOutgoingBinding              = 0x02
	emberOutgoingMulticst             = 0x03
)

// APSFrame is EmberApsFrame.
type APSFrame struct {
	Profile, Cluster uint16
	SrcEP, DstEP     byte
	Options, Group   uint16
	Seq              byte
}

func (f APSFrame) put(b []byte) []byte {
	b = binary.LittleEndian.AppendUint16(b, f.Profile)
	b = binary.LittleEndian.AppendUint16(b, f.Cluster)
	b = append(b, f.SrcEP, f.DstEP)
	b = binary.LittleEndian.AppendUint16(b, f.Options)
	b = binary.LittleEndian.AppendUint16(b, f.Group)
	return append(b, f.Seq)
}

func parseAPS(b []byte) (APSFrame, bool) {
	if len(b) < 11 {
		return APSFrame{}, false
	}
	return APSFrame{
		Profile: binary.LittleEndian.Uint16(b), Cluster: binary.LittleEndian.Uint16(b[2:]),
		SrcEP: b[4], DstEP: b[5], Options: binary.LittleEndian.Uint16(b[6:]),
		Group: binary.LittleEndian.Uint16(b[8:]), Seq: b[10],
	}, true
}

// Callback is an asynchronous frame from the chip.
type Callback struct {
	ID   uint16
	Data []byte
}

type ezspReply struct {
	id   uint16
	data []byte
}

// EZSP sends one command at a time and hands callbacks to a channel.
type EZSP struct {
	ash       *ASH
	cmdMu     sync.Mutex
	mu        sync.Mutex
	seq       byte
	protocol  byte           // frame format: 0 legacy (until a version command is answered), else the EZSP version
	wait      chan ezspReply // the reply to the command in flight
	waitSeq   byte
	waiting   bool
	Callbacks chan Callback
}

func NewEZSP() *EZSP {
	return &EZSP{Callbacks: make(chan Callback, 32)}
}

// ezspHeader is the frame header for a protocol version (bellows v4, v5 and v8 _ezsp_frame_tx).
func ezspHeader(protocol, seq byte, id uint16) []byte {
	switch {
	case protocol == 0:
		return []byte{seq, 0x00, byte(id)}
	case protocol < 8:
		return []byte{seq, 0x00, 0xFF, 0x00, byte(id)}
	}
	return []byte{seq, 0x00, 0x01, byte(id), byte(id >> 8)}
}

// ezspParse splits a frame from the chip into sequence, frame control (low byte), frame id and parameters.
func ezspParse(protocol byte, f []byte) (seq, fc byte, id uint16, data []byte, ok bool) {
	switch {
	case protocol >= 8 && len(f) >= 5:
		return f[0], f[1], binary.LittleEndian.Uint16(f[3:]), f[5:], true
	case protocol >= 8 || len(f) < 3:
		return 0, 0, 0, nil, false
	case f[2] != 0xFF: // legacy: the reply to the first version command
		return f[0], f[1], uint16(f[2]), f[3:], true
	case len(f) >= 5:
		return f[0], f[1], uint16(f[4]), f[5:], true
	}
	return 0, 0, 0, nil, false
}

// Received is the ASH recv callback.
func (e *EZSP) Received(f []byte) {
	e.mu.Lock()
	protocol := e.protocol
	e.mu.Unlock()
	seq, fc, id, data, ok := ezspParse(protocol, f)
	if !ok {
		return
	}
	if fc&0x18 != 0 { // callback (synchronous or asynchronous)
		select {
		case e.Callbacks <- Callback{id, data}:
		default:
			logf("zigbee: callback queue full, dropped frame 0x%02X", id)
		}
		return
	}
	e.mu.Lock()
	ok = e.waiting && seq == e.waitSeq
	if ok {
		e.waiting = false
	}
	w := e.wait
	e.mu.Unlock()
	if !ok {
		debugf("zigbee: unexpected reply 0x%02X seq %d", id, seq)
		return
	}
	w <- ezspReply{id, data}
}

// Command sends a command and returns its reply's parameters.
func (e *EZSP) Command(id uint16, params []byte) ([]byte, error) {
	e.cmdMu.Lock()
	defer e.cmdMu.Unlock()
	w := make(chan ezspReply, 1)
	e.mu.Lock()
	seq := e.seq
	e.seq++
	e.wait, e.waitSeq, e.waiting = w, seq, true
	head := ezspHeader(e.protocol, seq, id)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.waiting = false
		e.mu.Unlock()
	}()
	if err := e.ash.Send(append(head, params...)); err != nil {
		return nil, err
	}
	select {
	case r := <-w:
		if r.id == ezspInvalidCommand {
			return nil, fmt.Errorf("ezsp: command 0x%02X rejected (status 0x%02X)", id, first(r.data))
		}
		if r.id != id {
			return nil, fmt.Errorf("ezsp: reply 0x%02X to command 0x%02X", r.id, id)
		}
		return r.data, nil
	case <-time.After(ezspCmdTimeout):
		return nil, fmt.Errorf("ezsp: no reply to command 0x%02X", id)
	case <-e.ash.done:
		return nil, errASHClosed
	}
}

func first(b []byte) byte {
	if len(b) == 0 {
		return 0xFF
	}
	return b[0]
}

// status runs a command whose reply starts with a status byte, and fails unless it is 0.
func (e *EZSP) status(name string, id uint16, params []byte) ([]byte, error) {
	r, err := e.Command(id, params)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(r) == 0 {
		return nil, fmt.Errorf("%s: empty reply", name)
	}
	if r[0] != emberSuccess {
		return r, &StatusError{name, r[0]}
	}
	return r[1:], nil
}

// StatusError is a command that the chip answered with a status other than success.
type StatusError struct {
	Cmd    string
	Status byte
}

func (s *StatusError) Error() string { return fmt.Sprintf("%s: status 0x%02X", s.Cmd, s.Status) }

func isStatus(err error, status byte) bool {
	var s *StatusError
	return errors.As(err, &s) && s.Status == status
}

// Version negotiates the protocol as bellows does: the first version command (legacy format) asks for EZSP 7; a
// chip with another version answers with it, and a supported one is asked again for it, in that version's format.
// The caller checks the returned protocol.
func (e *EZSP) Version() (protocol, stackType byte, stack uint16, err error) {
	protocol, stackType, stack, err = e.version(ezspProtocolVersion)
	if err != nil || protocol <= ezspProtocolVersion || protocol > ezspMaxProtocol {
		return
	}
	want := protocol
	e.mu.Lock()
	e.protocol = want
	e.mu.Unlock()
	if protocol, stackType, stack, err = e.version(want); err == nil && protocol != want {
		err = fmt.Errorf("version: asked for EZSP %d, the chip answered %d", want, protocol)
	}
	return
}

func (e *EZSP) version(want byte) (protocol, stackType byte, stack uint16, err error) {
	r, err := e.Command(ezspVersion, []byte{want})
	if err != nil {
		return 0, 0, 0, fmt.Errorf("version: %w", err)
	}
	if len(r) < 4 {
		return 0, 0, 0, errors.New("version: short reply")
	}
	if r[0] == want {
		e.mu.Lock()
		e.protocol = want
		e.mu.Unlock()
	}
	return r[0], r[1], binary.LittleEndian.Uint16(r[2:]), nil
}

func (e *EZSP) GetConfig(id byte) (uint16, error) {
	r, err := e.status(fmt.Sprintf("getConfigurationValue 0x%02X", id), ezspGetConfigValue, []byte{id})
	if err != nil {
		return 0, err
	}
	if len(r) < 2 {
		return 0, fmt.Errorf("getConfigurationValue 0x%02X: short reply", id)
	}
	return binary.LittleEndian.Uint16(r), nil
}

func (e *EZSP) SetConfig(id byte, value uint16) error {
	_, err := e.status(fmt.Sprintf("setConfigurationValue 0x%02X", id), ezspSetConfigValue, binary.LittleEndian.AppendUint16([]byte{id}, value))
	return err
}

func (e *EZSP) SetPolicy(id, decision byte) error {
	_, err := e.status(fmt.Sprintf("setPolicy 0x%02X", id), ezspSetPolicy, []byte{id, decision})
	return err
}

// StartScan starts a network/energy scan; per-channel results arrive as
// ezspEnergyScanResult callbacks (one per masked channel).
func (e *EZSP) StartScan(kind, duration byte, mask uint32) error {
	b := binary.LittleEndian.AppendUint32([]byte{kind}, mask)
	b = append(b, duration)
	_, err := e.status("startScan", ezspStartScan, b)
	return err
}

func (e *EZSP) AddEndpoint(ep byte, profile, device uint16, in, out []uint16) error {
	b := binary.LittleEndian.AppendUint16([]byte{ep}, profile)
	b = binary.LittleEndian.AppendUint16(b, device)
	b = append(b, 0, byte(len(in)), byte(len(out)))
	for _, c := range append(append([]uint16{}, in...), out...) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	_, err := e.status("addEndpoint", ezspAddEndpoint, b)
	return err
}

// ChildData is one entry of the NCP child table.
type ChildData struct {
	NWK  uint16
	IEEE uint64
	Type byte
}

// ChildData returns entry i. Empty entries and indexes past the table return a StatusError.
func (e *EZSP) ChildData(i byte) (ChildData, error) {
	r, err := e.status("getChildData", 0x4A, []byte{i})
	if err != nil {
		return ChildData{}, err
	}
	if len(r) < 11 {
		return ChildData{}, errors.New("getChildData: short reply")
	}
	// EmberChildData is serialized as eui64, type, then node id on this EZSP 13 NCP.
	return ChildData{NWK: binary.LittleEndian.Uint16(r[9:]), IEEE: binary.LittleEndian.Uint64(r), Type: r[8]}, nil
}

func (e *EZSP) PermitJoining(seconds byte) error {
	_, err := e.status("permitJoining", ezspPermitJoining, []byte{seconds})
	return err
}

func (e *EZSP) SetInitialSecurityState() error {
	// ZigBeeAlliance09, the default trust-center link key used by ZHA and Z2M.
	state := make([]byte, 43)
	// Keep NWK/APS counters when re-entering the same network, as zigpy does; resetting them makes peers reject replayed frames.
	binary.LittleEndian.PutUint16(state, 0x1904) // GLOBAL_LINK_KEY | HAVE_PRECONFIGURED_KEY | REQUIRE_ENCRYPTED_KEY | NO_FRAME_COUNTER_RESET
	copy(state[2:18], []byte("ZigBeeAlliance09"))
	_, err := e.status("setInitialSecurityState", 0x68, state)
	return err
}

func (e *EZSP) NetworkInit() error {
	// Match zigbee.py: no END_DEVICE_REJOIN_ON_REBOOT (0x02) flag for a router.
	_, err := e.status("networkInit", ezspNetworkInit, []byte{0x00, 0})
	return err
}

// LeaveNetwork leaves the current network (the chip forgets its parent, but keeps the network keys:
// findAndRejoinNetwork below re-associates with them). Used to rebuild the parent/neighbor tables
// after a firmware flash leaves the stack thinking every neighbor is a sibling.
func (e *EZSP) LeaveNetwork() error {
	_, err := e.status("leaveNetwork", ezspLeaveNetwork, nil)
	return err
}

// FindAndRejoinNetwork re-associates with the stored network keys without a fresh permit-join:
// the coordinator sees it as a secured rejoin. allChannels is the standard channels 11-26 mask.
func (e *EZSP) FindAndRejoinNetwork(haveCurrentNetworkKey bool, channelMask uint32) error {
	params := []byte{0}
	if haveCurrentNetworkKey {
		params[0] = 1
	}
	params = binary.LittleEndian.AppendUint32(params, channelMask)
	_, err := e.status("findAndRejoinNetwork", ezspFindAndRejoinNetwork, params)
	return err
}

// NetworkState is EmberNetworkStatus: 0 no network, 1 joining, 2 joined, 3 joined without parent, 4 leaving.
func (e *EZSP) NetworkState() (byte, error) {
	r, err := e.Command(ezspNetworkState, nil)
	if err != nil {
		return 0, fmt.Errorf("networkState: %w", err)
	}
	return first(r), nil
}

func (e *EZSP) Eui64() (uint64, error) {
	r, err := e.Command(ezspGetEui64, nil)
	if err != nil {
		return 0, fmt.Errorf("getEui64: %w", err)
	}
	if len(r) < 8 {
		return 0, errors.New("getEui64: short reply")
	}
	return binary.LittleEndian.Uint64(r), nil
}

func (e *EZSP) NodeID() (uint16, error) {
	r, err := e.Command(ezspGetNodeID, nil)
	if err != nil {
		return 0, fmt.Errorf("getNodeId: %w", err)
	}
	if len(r) < 2 {
		return 0, errors.New("getNodeId: short reply")
	}
	return binary.LittleEndian.Uint16(r), nil
}

// NetParams is the part of getNetworkParameters the router checks.
type NetParams struct {
	NodeType byte
	ExtPanID uint64
	PanID    uint16
	Channel  byte
}

func (e *EZSP) NetworkParams() (NetParams, error) {
	r, err := e.status("getNetworkParameters", ezspGetNetworkParams, nil)
	if err != nil {
		return NetParams{}, err
	}
	// nodeType, then EmberNetworkParameters: extendedPanId(8) panId(2) radioTxPower(1) radioChannel(1) ...
	if len(r) < 13 {
		return NetParams{}, errors.New("getNetworkParameters: short reply")
	}
	return NetParams{NodeType: r[0], ExtPanID: binary.LittleEndian.Uint64(r[1:]), PanID: binary.LittleEndian.Uint16(r[9:]), Channel: r[12]}, nil
}

// Binding is the part of EmberBindingTableEntry the router uses.
type Binding struct {
	Type     byte // 1 unicast, 2 many to one, 3 multicast (group)
	Local    byte
	Cluster  uint16
	Remote   byte
	Identity uint64 // IEEE address, or the group id in the low 2 bytes
}

// Binding returns entry i of the chip's binding table (Type 0: unused). Past the end of the table it fails with
// a StatusError.
func (e *EZSP) Binding(i byte) (Binding, error) {
	r, err := e.status("getBinding", ezspGetBinding, []byte{i})
	if err != nil {
		return Binding{}, err
	}
	if len(r) < 14 {
		return Binding{}, errors.New("getBinding: short reply")
	}
	return Binding{Type: r[0], Local: r[1], Cluster: binary.LittleEndian.Uint16(r[2:]), Remote: r[4], Identity: binary.LittleEndian.Uint64(r[5:])}, nil
}

// TrustCenter returns the trust center's IEEE address (in ZHA: the coordinator).
func (e *EZSP) TrustCenter() (uint64, error) {
	r, err := e.status("getCurrentSecurityState", ezspSecurityState, nil)
	if err != nil {
		return 0, err
	}
	if len(r) < 10 { // bitmask(2) trustCenterLongAddress(8)
		return 0, errors.New("getCurrentSecurityState: short reply")
	}
	return binary.LittleEndian.Uint64(r[2:]), nil
}

// NodeIDOf returns the node id of an IEEE address the chip knows (0xFFFF: unknown).
func (e *EZSP) NodeIDOf(ieee uint64) (uint16, error) {
	r, err := e.Command(ezspLookupNodeID, binary.LittleEndian.AppendUint64(nil, ieee))
	if err != nil {
		return 0, fmt.Errorf("lookupNodeIdByEui64: %w", err)
	}
	if len(r) < 2 {
		return 0, errors.New("lookupNodeIdByEui64: short reply")
	}
	return binary.LittleEndian.Uint16(r), nil
}

// SendUnicast sends to a node id directly (kind emberOutgoingDirect) or through binding table entry `dest`.
func (e *EZSP) SendUnicast(kind byte, dest uint16, aps APSFrame, tag byte, msg []byte) error {
	b := binary.LittleEndian.AppendUint16([]byte{kind}, dest)
	b = aps.put(b)
	b = append(append(b, tag, byte(len(msg))), msg...)
	_, err := e.status("sendUnicast", ezspSendUnicast, b)
	return err
}

// SendMulticast sends to the group in aps.Group.
func (e *EZSP) SendMulticast(aps APSFrame, tag byte, msg []byte) error {
	b := aps.put(nil)
	b = append(append(b, 0, 7, tag, byte(len(msg))), msg...) // hops 0 (= maximum), nonmember radius 7
	_, err := e.status("sendMulticast", ezspSendMulticast, b)
	return err
}

func (e *EZSP) SendBroadcast(dest uint16, aps APSFrame, tag byte, msg []byte) error {
	b := binary.LittleEndian.AppendUint16(nil, dest)
	b = aps.put(b)
	b = append(append(b, 0, tag, byte(len(msg))), msg...) // radius 0 = maximum
	_, err := e.status("sendBroadcast", ezspSendBroadcast, b)
	return err
}

// SetRadioPower sets the radio TX power in dBm (EZSP setRadioPower 0x99, dropped in EmberZNet 7.x —
// the error is informational).
func (e *EZSP) SetRadioPower(power int8) error {
	_, err := e.status("setRadioPower", ezspSetRadioPower, []byte{byte(power)})
	return err
}

// AddTransientLinkKey imports a transient link key (EZSP addTransientLinkKey 0xAF). Herdsman imports
// the well-known "ZigBeeAlliance09" key under the blank EUI64 before every permit-join window; some
// NCP builds silently refuse associations while the transient key table is empty.
func (e *EZSP) AddTransientLinkKey(eui64 uint64, key []byte) error {
	b := binary.LittleEndian.AppendUint64(nil, eui64)
	b = append(b, key...)
	_, err := e.status("addTransientLinkKey", ezspAddTransientLinkKey, b)
	return err
}

// ImportTransientKey is the EZSP 13 replacement for addTransientLinkKey (0xAF, removed from this
// firmware: it answers EMBER_LIBRARY_NOT_PRESENT). Signature: secManImportTransientKey(eui64, plaintext_key).
func (e *EZSP) ImportTransientKey(eui64 uint64, key []byte) error {
	b := binary.LittleEndian.AppendUint64(nil, eui64)
	b = append(b, key...)
	_, err := e.status("importTransientKey", ezspImportTransientKey, b)
	return err
}

// NwkFrameCounter reads VALUE_NWK_FRAME_COUNTER (uint32).
func (e *EZSP) NwkFrameCounter() (uint32, error) {
	r, err := e.status("getValue", ezspGetValue, []byte{ezspValueNwkFrameCounter})
	if err != nil {
		return 0, err
	}
	if len(r) < 5 || int(r[0]) < 4 {
		return 0, errors.New("getValue nwk frame counter: short reply")
	}
	return binary.LittleEndian.Uint32(r[1:5]), nil
}

// SetNwkFrameCounter writes VALUE_NWK_FRAME_COUNTER (uint32), so that after a chip reset the
// counter stays above what the peers have seen: they otherwise drop the frames as replays.
func (e *EZSP) SetNwkFrameCounter(v uint32) error {
	b := append([]byte{ezspValueNwkFrameCounter, 4}, 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(b[2:], v)
	_, err := e.status("setValue", ezspSetValue, b)
	return err
}

// Incoming is an incomingMessageHandler callback.

type Incoming struct {
	Type   byte
	APS    APSFrame
	LQI    byte
	Sender uint16
	Msg    []byte
}

func parseIncoming(d []byte) (Incoming, bool) {
	// type(1) apsFrame(11) lastHopLqi(1) lastHopRssi(1) sender(2) bindingIndex(1) addressIndex(1) length(1) message
	if len(d) < 19 {
		return Incoming{}, false
	}
	aps, _ := parseAPS(d[1:])
	n := int(d[18])
	if len(d) < 19+n {
		return Incoming{}, false
	}
	return Incoming{Type: d[0], APS: aps, LQI: d[12], Sender: binary.LittleEndian.Uint16(d[14:]), Msg: d[19 : 19+n]}, true
}

// ReadCounters returns the NCP's stack counters (EZSP readCounters 0xF1, cumulative). Some firmwares prefix a
// status byte, which makes the reply odd-sized; both layouts parse.
func (e *EZSP) ReadCounters() ([]uint16, error) {
	r, err := e.Command(ezspReadCounters, nil)
	if err != nil {
		return nil, fmt.Errorf("readCounters: %w", err)
	}
	if len(r)%2 == 1 {
		r = r[1:]
	}
	if len(r) == 0 {
		return nil, errors.New("readCounters: empty reply")
	}
	v := make([]uint16, len(r)/2)
	for i := range v {
		v[i] = binary.LittleEndian.Uint16(r[2*i:])
	}
	return v, nil
}

// counterNames are the EZSP counter types in reply order (bellows EmberCounterType).
var counterNames = [...]string{
	"macRx bcast", "macTx bcast", "macRx unicast", "macTx uni ok", "macTx uni retry", "macTx uni fail",
	"apsRx bcast", "apsTx bcast", "apsRx uni", "apsTx uni ok", "apsTx uni retry", "apsTx uni fail",
	"route discovery", "nb added", "nb removed", "nb stale",
	"JOIN ind", "child removed", "ash overflow", "ash framing", "ash overrun",
	"nwk fc fail", "aps fc fail", "utility", "aps key unauthorized",
	"nwk decrypt fail", "aps decrypt fail", "pktbuf alloc fail", "relayed unicast",
	"phy2mac queue full", "pkt validate drop", "nwk retry overflow", "cca fail", "bcast table full",
}

// countersLine formats the non-zero counters (names past the table print as index).
func countersLine(v []uint16) string {
	var b strings.Builder
	for i, n := range v {
		if n == 0 {
			continue
		}
		name := fmt.Sprintf("counter %d", i)
		if i < len(counterNames) {
			name = counterNames[i]
		}
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		fmt.Fprintf(&b, "%s=%d", name, n)
	}
	if b.Len() == 0 {
		return "all zero"
	}
	return b.String()
}
