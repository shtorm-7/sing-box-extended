package rtc

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"sync"
	"sync/atomic"

	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing/common/logger"

	"github.com/kulikov0/headless-client/webrtc"
	"github.com/pion/datachannel"
)

const chunkSize = 994

type chunkBuf struct {
	chunks [][]byte
	count  int
	size   int
}

type DCTunnel struct {
	dc       *webrtc.DataChannel
	raw      datachannel.ReadWriteCloser
	writeRaw datachannel.ReadWriteCloser
	logger   logger.ContextLogger
	onData   func([]byte)
	onClose  func()
	obf      *tunnel.TunnelObfuscator
	chunked  bool
	readBuf  int
	flowGate *DCFlowGate

	recvBufs  sync.Map
	sendMsgID atomic.Uint32
}

func NewDCTunnel(channel *webrtc.DataChannel, obfuscator *tunnel.TunnelObfuscator, readBufferSize int, maximumBufferedAmount uint64, logger logger.ContextLogger) *DCTunnel {
	t := &DCTunnel{dc: channel, obf: obfuscator, readBuf: readBufferSize, flowGate: NewDCFlowGate(channel, maximumBufferedAmount), logger: logger}
	raw, err := channel.Detach()
	if err != nil {
		logger.Warn(fmt.Sprintf("dctunnel: detach failed, using callback mode: %v", err))
		channel.OnMessage(func(msg webrtc.DataChannelMessage) {
			t.deliverMessage(msg.Data)
		})
		channel.OnClose(func() {
			if t.onClose != nil {
				t.onClose()
			}
		})
		return t
	}
	t.raw = raw
	go t.readLoop()
	return t
}

func NewDCTunnelFromRaw(channel *webrtc.DataChannel, raw datachannel.ReadWriteCloser, obfuscator *tunnel.TunnelObfuscator, readBufferSize int, maximumBufferedAmount uint64, logger logger.ContextLogger) *DCTunnel {
	t := &DCTunnel{dc: channel, raw: raw, obf: obfuscator, readBuf: readBufferSize, flowGate: NewDCFlowGate(channel, maximumBufferedAmount), logger: logger}
	go t.readLoop()
	return t
}

func NewChunkedDCTunnel(readRaw datachannel.ReadWriteCloser, writeChannel *webrtc.DataChannel, obfuscator *tunnel.TunnelObfuscator, readBufferSize int, maximumBufferedAmount uint64, logger logger.ContextLogger) *DCTunnel {
	writeRaw, err := writeChannel.Detach()
	if err != nil {
		logger.Error(fmt.Sprintf("dctunnel: write DC detach failed: %v", err))
		return nil
	}
	t := &DCTunnel{raw: readRaw, writeRaw: writeRaw, obf: obfuscator, readBuf: readBufferSize, flowGate: NewDCFlowGate(writeChannel, maximumBufferedAmount), logger: logger, chunked: true}
	go t.readLoop()
	return t
}

func NewChunkedDCTunnelFromRaw(readRaw, writeRaw datachannel.ReadWriteCloser, writeChannel *webrtc.DataChannel, obfuscator *tunnel.TunnelObfuscator, readBufferSize int, maximumBufferedAmount uint64, logger logger.ContextLogger) *DCTunnel {
	t := &DCTunnel{raw: readRaw, writeRaw: writeRaw, obf: obfuscator, readBuf: readBufferSize, flowGate: NewDCFlowGate(writeChannel, maximumBufferedAmount), logger: logger, chunked: true}
	go t.readLoop()
	return t
}

func (t *DCTunnel) SendData(data []byte) {
	for len(data) >= 4 {
		frameLen := int(binary.BigEndian.Uint32(data[0:4]))
		if frameLen < 5 || 4+frameLen > len(data) {
			return
		}
		body := data[4 : 4+frameLen]
		wire := body
		if t.obf != nil {
			wire = t.obf.EncryptPayload(body)
			if wire == nil {
				data = data[4+frameLen:]
				continue
			}
		}
		applyBackpressure := body[4] == tunnel.MsgData && t.flowGate != nil
		if applyBackpressure {
			t.flowGate.Acquire()
		}
		if t.chunked {
			t.sendChunked(wire)
		} else {
			t.sendRaw(wire)
		}
		if applyBackpressure {
			t.flowGate.Release()
		}
		data = data[4+frameLen:]
	}
}

func (t *DCTunnel) SetOnData(fn func([]byte))  { t.onData = fn }
func (t *DCTunnel) OnData() func([]byte)       { return t.onData }
func (t *DCTunnel) SetOnClose(fn func())       { t.onClose = fn }
func (t *DCTunnel) Reconfigure(fps, batch int) {}

func (t *DCTunnel) readLoop() {
	buf := make([]byte, t.readBuf)
	for {
		n, isString, err := t.raw.ReadDataChannel(buf)
		if err != nil {
			if err != io.EOF {
				t.logger.Warn(fmt.Sprintf("dctunnel: read error: %v", err))
			}
			if t.onClose != nil {
				t.onClose()
			}
			return
		}
		if isString {
			continue
		}
		if t.chunked && n >= 6 {
			t.handleChunk(buf[:n])
		} else if n > 0 {
			t.deliverMessage(buf[:n])
		}
	}
}

func (t *DCTunnel) handleChunk(data []byte) {
	id := uint16(data[0])<<8 | uint16(data[1])
	idx := int(uint16(data[2])<<8 | uint16(data[3]))
	total := int(uint16(data[4])<<8 | uint16(data[5]))
	payload := data[6:]
	if total == 1 {
		cp := make([]byte, len(payload))
		copy(cp, payload)
		t.deliverMessage(cp)
		return
	}
	val, _ := t.recvBufs.LoadOrStore(id, &chunkBuf{chunks: make([][]byte, total)})
	cb := val.(*chunkBuf)
	if idx < len(cb.chunks) && cb.chunks[idx] == nil {
		cp := make([]byte, len(payload))
		copy(cp, payload)
		cb.chunks[idx] = cp
		cb.count++
		cb.size += len(cp)
	}
	if cb.count == total {
		t.recvBufs.Delete(id)
		out := make([]byte, 0, cb.size)
		for _, c := range cb.chunks {
			out = append(out, c...)
		}
		t.deliverMessage(out)
	}
}

func (t *DCTunnel) deliverMessage(data []byte) {
	if len(data) == 0 {
		return
	}
	if t.obf != nil {
		pt, ok := t.obf.DecryptPayload(data)
		if !ok {
			t.logger.Debug(fmt.Sprintf("dctunnel: decrypt failed, dropping %d bytes", len(data)))
			return
		}
		data = pt
	}
	if t.onData != nil && len(data) > 0 {
		frame := make([]byte, 4+len(data))
		binary.BigEndian.PutUint32(frame[0:4], uint32(len(data)))
		copy(frame[4:], data)
		t.onData(frame)
	}
}

func (t *DCTunnel) sendChunked(data []byte) {
	w := t.writeRaw
	if w == nil {
		w = t.raw
	}
	if w == nil {
		return
	}
	total := int(math.Ceil(float64(len(data)) / float64(chunkSize)))
	if total == 0 {
		total = 1
	}
	id := uint16(t.sendMsgID.Add(1)) & 0xFFFF
	for i := 0; i < total; i++ {
		start := i * chunkSize
		end := min(start+chunkSize, len(data))
		p := data[start:end]
		f := make([]byte, 6+len(p))
		f[0] = byte(id >> 8)
		f[1] = byte(id & 0xFF)
		f[2] = byte(i >> 8)
		f[3] = byte(i & 0xFF)
		f[4] = byte(total >> 8)
		f[5] = byte(total & 0xFF)
		copy(f[6:], p)
		w.Write(f)
	}
}

func (t *DCTunnel) sendRaw(data []byte) {
	w := t.writeRaw
	if w == nil {
		w = t.raw
	}
	if w != nil {
		w.Write(data)
		return
	}
	if t.dc == nil || t.dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	t.dc.Send(data)
}
