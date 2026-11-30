package wtsignal

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"fmt"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/common"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	headless "github.com/kulikov0/headless-client"
	"github.com/kulikov0/headless-client/quic"
	"github.com/kulikov0/headless-client/quic/http3"
	"github.com/kulikov0/headless-client/quic/quicvarint"
)

const (
	dialTimeout     = 15 * time.Second
	keepAlivePeriod = 15 * time.Second
	maxIdleTimeout  = 30 * time.Second
	maxMessageSize  = 8 << 20

	webTransportFrameType     uint64 = 0x41
	webTransportUniStreamType uint64 = 0x54

	settingsQPACKMaxTableCapacity      = 0x01
	settingsMaxFieldSectionSize        = 0x06
	settingsQPACKBlockedStreams        = 0x07
	settingsDatagram                   = 0x33
	settingsDatagramDraft04            = 0xffd277
	settingsEnableWebtransportDraft06  = 0x2b603742
	settingsWebTransportEnabled        = 0x2c7cf000
	settingsWebTransportMaxSessions    = 0x14e9cd29
	settingsWebTransportMaxSessionsStd = 0xc671706a

	closeSessionCapsuleType http3.CapsuleType = 0x2843

	protocolHeaderLegacy = "webtransport"
)

type Conn struct {
	conn     *quic.Conn
	stream   *quic.Stream
	reader   *bufio.Reader
	compress bool
	writeMu  sync.Mutex
}

func Dial(endpoint, origin string, dialer N.Dialer, dnsRouter adapter.DNSRouter) (*Conn, error) {
	target, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	port := uint64(443)
	if target.Port() != "" {
		port, err = strconv.ParseUint(target.Port(), 10, 16)
		if err != nil {
			return nil, err
		}
	}
	compress := target.Query().Get("compression") == "deflate-raw"
	dialContext, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	addresses, err := common.ResolveHost(dialContext, dnsRouter, dialer, target.Hostname())
	if err != nil {
		return nil, err
	}
	if dialer == nil {
		return nil, fmt.Errorf("wt: missing sing-box dialer")
	}
	destination := M.SocksaddrFrom(addresses[0], uint16(port))
	packetConnection, err := dialer.ListenPacket(dialContext, destination)
	if err != nil {
		return nil, err
	}
	tlsConfig, quicConfig := headless.ChromeWindows.QUICConfig(headless.QUICOptions{
		Transport:          headless.QUICWebTransport,
		ServerName:         target.Hostname(),
		InsecureSkipVerify: true,
		EnableDatagrams:    true,
		KeepAlivePeriod:    keepAlivePeriod,
		MaxIdleTimeout:     maxIdleTimeout,
	})
	transport := &quic.Transport{Conn: packetConnection}
	qconn, err := transport.DialEarly(dialContext, destination.UDPAddr(), tlsConfig, quicConfig)
	if err != nil {
		transport.Close()
		packetConnection.Close()
		return nil, fmt.Errorf("wt dial: %w", err)
	}
	context.AfterFunc(qconn.Context(), func() {
		transport.Close()
		packetConnection.Close()
	})

	// The SFU advertises HTTP/3 datagrams but never negotiates them at the QUIC
	// layer, and only EnableDatagrams feeds the check that closes the connection.
	tr := &http3.Transport{
		EnableDatagrams:    false,
		SendGreaseFrames:   true,
		DisableCompression: true,
		AdditionalSettings: map[uint64]uint64{
			settingsQPACKMaxTableCapacity:     65536,
			settingsMaxFieldSectionSize:       16384,
			settingsQPACKBlockedStreams:       100,
			settingsDatagram:                  1,
			settingsDatagramDraft04:           1,
			settingsEnableWebtransportDraft06: 1,
		},
	}
	control := tr.NewRawClientConn(qconn)
	context.AfterFunc(qconn.Context(), func() { tr.Close() })

	go acceptStreams(qconn, control)
	go acceptUniStreams(qconn, control)

	select {
	case <-control.ReceivedSettings():
	case <-dialContext.Done():
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt settings: %w", dialContext.Err())
	}
	settings := control.Settings()
	if !settings.EnableExtendedConnect {
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt: server did not enable extended connect")
	}

	if settings.Other[settingsWebTransportEnabled] == 0 &&
		settings.Other[settingsEnableWebtransportDraft06] == 0 &&
		settings.Other[settingsWebTransportMaxSessions] == 0 &&
		settings.Other[settingsWebTransportMaxSessionsStd] == 0 {
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt: server did not enable webtransport")
	}

	requestStr, err := control.OpenRequestStream(dialContext)
	if err != nil {
		qconn.CloseWithError(0, "")
		return nil, err
	}

	req := (&http.Request{
		Method: http.MethodConnect,
		Header: headless.ChromeWindows.WebTransportConnectHeader(origin),
		Proto:  protocolHeaderLegacy,
		Host:   target.Host,
		URL:    target,
	}).WithContext(dialContext)
	if err := requestStr.SendRequestHeader(req); err != nil {
		qconn.CloseWithError(0, "")
		return nil, err
	}
	rsp, err := requestStr.ReadResponse()
	if err != nil {
		qconn.CloseWithError(0, "")
		return nil, err
	}
	if rsp.StatusCode < 200 || rsp.StatusCode >= 300 {
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt: connect status %d", rsp.StatusCode)
	}
	sessionID := uint64(requestStr.StreamID())

	go watchSessionClose(requestStr, qconn)

	stream, err := qconn.OpenStreamSync(context.Background())
	if err != nil {
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt open stream: %w", err)
	}
	streamHdr := quicvarint.Append(nil, webTransportFrameType)
	streamHdr = quicvarint.Append(streamHdr, sessionID)
	if _, err := stream.Write(streamHdr); err != nil {
		qconn.CloseWithError(0, "")
		return nil, fmt.Errorf("wt stream header: %w", err)
	}
	stream.SetReliableBoundary()

	return &Conn{
		conn:     qconn,
		stream:   stream,
		reader:   bufio.NewReader(stream),
		compress: compress,
	}, nil
}

func acceptStreams(qconn *quic.Conn, control *http3.RawClientConn) {
	for {
		stream, err := qconn.AcceptStream(context.Background())
		if err != nil {
			return
		}
		go func() {
			typ, err := quicvarint.Peek(stream)
			if err != nil {
				return
			}
			if typ != webTransportFrameType {
				control.HandleBidirectionalStream(stream)
				return
			}
			if _, err := quicvarint.Read(quicvarint.NewReader(stream)); err != nil {
				return
			}
			if _, err := quicvarint.Read(quicvarint.NewReader(stream)); err != nil {
				return
			}
			io.Copy(io.Discard, stream)
		}()
	}
}

func acceptUniStreams(qconn *quic.Conn, control *http3.RawClientConn) {
	for {
		stream, err := qconn.AcceptUniStream(context.Background())
		if err != nil {
			return
		}
		go func() {
			typ, err := quicvarint.Peek(stream)
			if err != nil {
				return
			}
			if typ != webTransportUniStreamType {
				control.HandleUnidirectionalStream(stream)
				return
			}
			if _, err := quicvarint.Read(quicvarint.NewReader(stream)); err != nil {
				return
			}
			if _, err := quicvarint.Read(quicvarint.NewReader(stream)); err != nil {
				return
			}
			io.Copy(io.Discard, stream)
		}()
	}
}

func watchSessionClose(requestStr *http3.RequestStream, qconn *quic.Conn) {
	for {
		typ, r, err := http3.ParseCapsule(quicvarint.NewReader(requestStr))
		if err != nil {
			qconn.CloseWithError(0, "")
			return
		}
		if typ == closeSessionCapsuleType {
			qconn.CloseWithError(0, "")
			return
		}
		io.Copy(io.Discard, r)
	}
}

func (c *Conn) Send(payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.compress {
		compressed, err := deflateRaw(payload)
		if err != nil {
			return err
		}
		payload = compressed
	}
	buf := quicvarint.Append(make([]byte, 0, len(payload)+8), uint64(len(payload)))
	buf = append(buf, payload...)
	_, err := c.stream.Write(buf)
	return err
}

func (c *Conn) Recv() ([]byte, error) {
	length, err := quicvarint.Read(c.reader)
	if err != nil {
		return nil, err
	}
	if length > maxMessageSize {
		return nil, fmt.Errorf("wt message too large: %d", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return nil, err
	}
	if c.compress {
		return inflateRaw(payload)
	}
	return payload, nil
}

func deflateRaw(payload []byte) ([]byte, error) {
	var buf bytes.Buffer
	writer, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func inflateRaw(payload []byte) ([]byte, error) {
	reader := flate.NewReader(bytes.NewReader(payload))
	defer reader.Close()
	return io.ReadAll(reader)
}

func (c *Conn) Close() error {
	if c.conn != nil {
		return c.conn.CloseWithError(0, "")
	}
	return nil
}
