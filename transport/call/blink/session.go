package blink

import (
	"fmt"
	headless "github.com/kulikov0/headless-client"
	"github.com/kulikov0/headless-client/webrtc"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing-box/transport/call/livekit"
	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing-box/transport/call/tunnel/rtc"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"
	"sync"
)

const (
	TunnelModeVideo = "video"
	TunnelModeDC    = "dc"
)

type SessionConfig struct {
	RoomToken              string
	ServerURL              string
	TunnelMode             string
	Obfuscator             *tunnel.TunnelObfuscator
	Logger                 logger.ContextLogger
	ConfigureSettingEngine func(*webrtc.SettingEngine)
	Dialer                 N.Dialer
	DNSRouter              adapter.DNSRouter
	VP8FPS                 int
	VP8Batch               int
	ReadBuf                int
	MaximumBufferedAmount  uint64
	ScreenShare            bool
	IsJoiner               bool
	Reliable               bool
}

type Session struct {
	config             SessionConfig
	client             *livekit.Client
	sampleTracks       []*webrtc.TrackLocalStaticSample
	sampleTransceivers []*webrtc.RTPTransceiver
	reliableChannel    *webrtc.DataChannel
	videoTunnel        *rtc.MultiTrackTunnel
	reliableTunnel     *rtc.MultiTrackKCPTunnel
	channelTunnel      *rtc.DCTunnel
	dcStarted          bool
	mu                 sync.Mutex
	tunnelDelivered    bool
	done               chan struct{}
	configAcked        chan struct{}
	configAckedOnce    sync.Once
	OnConnected        func(tunnel.DataTunnel)
	OnPeerRestart      func()
	OnRemoteCandidate  func(target int, candidateOrSDP string)
}

func NewSession(config SessionConfig) *Session {
	return &Session{
		config:      config,
		done:        make(chan struct{}),
		configAcked: make(chan struct{}),
	}
}

func (s *Session) MarkConfigAcked() {
	s.configAckedOnce.Do(func() {
		s.config.Logger.Debug("[lk] peer acked vp8 config")
		close(s.configAcked)
	})
}

func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Start() error {
	client, err := livekit.NewClient(livekit.Config{
		ServerURL:              s.config.ServerURL,
		Token:                  s.config.RoomToken,
		Origin:                 Origin,
		UserAgent:              headless.ChromeWindows.UserAgent(),
		Codec:                  livekit.ProtoCodec{},
		Logger:                 s.config.Logger,
		ConfigureSettingEngine: s.config.ConfigureSettingEngine,
		Dialer:                 s.config.Dialer,
		DNSRouter:              s.config.DNSRouter,
		SinglePeerConnection:   true,
	})
	if err != nil {
		return err
	}
	s.client = client
	s.client.OnReady = s.onLKReady
	s.client.OnTrack = s.onRemoteTrack
	s.client.OnPubConnected = s.startTunnel
	s.client.OnRemoteCandidate = func(target int, candidate webrtc.ICECandidateInit) {
		if s.OnRemoteCandidate != nil {
			s.OnRemoteCandidate(target, candidate.Candidate)
		}
	}
	s.client.OnRemoteSDP = func(target int, _, sdp string) {
		if s.OnRemoteCandidate != nil {
			s.OnRemoteCandidate(-1, sdp)
		}
	}
	if err := s.client.Connect(); err != nil {
		s.client.Close()
		return err
	}
	go s.client.PingLoop()
	go func() {
		if err := s.client.ReadLoop(); err != nil {
			s.config.Logger.Debug(fmt.Sprintf("[lk] read loop ended: %v", err))
		}
		s.stopTunnels()
		close(s.done)
	}()
	return nil
}

func (s *Session) Close() {
	if s.client != nil {
		s.client.Close()
	}
}

func (s *Session) AdaptTrackCount(peerCount int) {
	if peerCount < 1 {
		return
	}
	publisher := s.client.PubPC()
	if publisher == nil {
		return
	}
	s.mu.Lock()
	current := len(s.sampleTracks)
	s.mu.Unlock()
	if peerCount == current {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: peer=%d current=%d, no change", peerCount, current))
		return
	}
	if peerCount > current {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: scaling publisher tracks %d -> %d", current, peerCount))
		for slot := current; slot < peerCount; slot++ {
			if !s.addPublisherTrack(publisher, slot) {
				return
			}
		}
	} else {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: shrinking publisher tracks %d -> %d", current, peerCount))
		for remaining := current; remaining > peerCount; remaining-- {
			if !s.removePublisherTrack() {
				return
			}
		}
	}
	if err := s.client.Negotiate(); err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: negotiate: %v", err))
	}
}

func (s *Session) stopTunnels() {
	s.mu.Lock()
	video := s.videoTunnel
	reliableTunnel := s.reliableTunnel
	s.mu.Unlock()
	if reliableTunnel != nil {
		reliableTunnel.Stop()
	}
	if video != nil {
		video.Stop()
	}
}

func (s *Session) onLKReady() {
	publisher := s.client.PubPC()
	if publisher == nil {
		return
	}
	trackCam, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
	)
	if err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] create local cam track: %v", err))
		return
	}
	tracks := []*webrtc.TrackLocalStaticSample{trackCam}
	if s.config.ScreenShare {
		trackScreen, err := webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		)
		if err != nil {
			s.config.Logger.Debug(fmt.Sprintf("[lk] create local screen track: %v", err))
			return
		}
		tracks = append(tracks, trackScreen)
	}
	transceivers := make([]*webrtc.RTPTransceiver, 0, len(tracks))
	for _, track := range tracks {
		transceiver, err := publisher.AddTransceiverFromTrack(track,
			webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if err != nil {
			s.config.Logger.Debug(fmt.Sprintf("[lk] add transceiver: %v", err))
			return
		}
		transceivers = append(transceivers, transceiver)
		go rtc.DrainSenderRTCP(transceiver.Sender())
	}
	s.mu.Lock()
	s.sampleTracks = tracks
	s.sampleTransceivers = transceivers
	s.mu.Unlock()
	reliableChannel := s.client.ReliableDataChannel()
	if reliableChannel == nil {
		s.config.Logger.Debug("[lk] no reliable DC")
		return
	}
	s.mu.Lock()
	s.reliableChannel = reliableChannel
	s.mu.Unlock()
	reliableChannel.OnOpen(func() {
		s.config.Logger.Debug("[lk] reliable DC open")
		s.maybeStartDCTunnel()
	})
	for index, track := range tracks {
		source := livekit.TrackSourceCamera
		if index > 0 {
			source = livekit.TrackSourceScreenShare
		}
		if err := s.client.SendAddTrack(track.ID(), "videochannel",
			livekit.TrackTypeVideo, source, 1280, 720); err != nil {
			s.config.Logger.Debug(fmt.Sprintf("[lk] send add-track: %v", err))
			return
		}
	}
	if err := s.client.Negotiate(); err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] negotiate: %v", err))
	}
}

func (s *Session) startTunnel() {
	s.mu.Lock()
	if s.videoTunnel != nil || len(s.sampleTracks) == 0 {
		s.mu.Unlock()
		return
	}
	subTunnels := make([]*rtc.VP8DataTunnel, 0, len(s.sampleTracks))
	for _, track := range s.sampleTracks {
		subTunnels = append(subTunnels, rtc.NewVP8DataTunnelWithQueue(track, s.config.Obfuscator, s.config.Logger, rtc.KCPCarrierQueueDepth))
	}
	s.videoTunnel = rtc.NewMultiTrackTunnel(subTunnels)
	s.videoTunnel.SetOnPeerRestart(func() {
		s.config.Logger.Debug("[blink] peer epoch changed, signalling peer-restart")
		s.rearmAutoDetect()
		if s.OnPeerRestart != nil {
			s.OnPeerRestart()
		}
	})
	s.videoTunnel.Start(s.config.VP8FPS, s.config.VP8Batch)
	videoTunnel := s.videoTunnel
	s.mu.Unlock()
	s.config.Logger.Debug(fmt.Sprintf("[lk] vp8 tunnel writer started tracks=%d", len(subTunnels)))
	var active tunnel.DataTunnel = videoTunnel
	if s.config.TunnelMode == TunnelModeVideo && s.config.Reliable {
		active = s.maybeWrapReliable(videoTunnel)
	}
	if s.config.IsJoiner && s.config.TunnelMode != TunnelModeDC {
		go s.configPingPong(active, len(subTunnels))
	}
	if s.config.TunnelMode == TunnelModeVideo {
		s.fireOnConnected(active)
		return
	}
	if s.config.TunnelMode == "" {
		videoTunnel.SetOnData(func(payload []byte) { s.activate(videoTunnel, payload) })
	}
}

func (s *Session) configPingPong(dataTunnel tunnel.DataTunnel, trackCount int) {
	tunnel.SendVP8ConfigUntilAcked(s.configAcked, nil, s.done, dataTunnel,
		s.config.VP8FPS, s.config.VP8Batch, trackCount, s.config.Logger, "[lk]")
}

func (s *Session) maybeStartDCTunnel() {
	s.mu.Lock()
	reliableChannel := s.reliableChannel
	if reliableChannel == nil || s.dcStarted {
		s.mu.Unlock()
		return
	}
	if reliableChannel.ReadyState() != webrtc.DataChannelStateOpen {
		s.mu.Unlock()
		return
	}
	s.dcStarted = true
	s.mu.Unlock()
	rawChannel, err := reliableChannel.Detach()
	if err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] detach reliable DC: %v", err))
		return
	}
	wrapped := livekit.NewDataPacketWrapper(rawChannel, livekit.DataPacketKindReliable)
	readBufferSize := s.config.ReadBuf
	if readBufferSize == 0 {
		readBufferSize = common.DCBufSize
	}
	maximumBufferedAmount := s.config.MaximumBufferedAmount
	if maximumBufferedAmount == 0 {
		maximumBufferedAmount = common.MaximumDataChannelBufferedAmount
	}
	channelTunnel := rtc.NewChunkedDCTunnelFromRaw(wrapped, wrapped, reliableChannel, s.config.Obfuscator, readBufferSize, maximumBufferedAmount, s.config.Logger)
	s.mu.Lock()
	s.channelTunnel = channelTunnel
	s.mu.Unlock()
	s.config.Logger.Debug("[lk] dc tunnel ready over _reliable")
	if s.config.TunnelMode == TunnelModeDC {
		s.fireOnConnected(channelTunnel)
		return
	}
	if s.config.TunnelMode == "" {
		channelTunnel.SetOnData(func(payload []byte) { s.activate(channelTunnel, payload) })
	}
}

func (s *Session) fireOnConnected(dataTunnel tunnel.DataTunnel) {
	s.mu.Lock()
	if s.tunnelDelivered {
		s.mu.Unlock()
		return
	}
	s.tunnelDelivered = true
	s.mu.Unlock()
	if s.OnConnected != nil {
		s.OnConnected(dataTunnel)
	}
}

func (s *Session) activate(dataTunnel tunnel.DataTunnel, payload []byte) {
	s.mu.Lock()
	if s.tunnelDelivered {
		s.mu.Unlock()
		return
	}
	s.tunnelDelivered = true
	s.mu.Unlock()
	var delivered tunnel.DataTunnel = dataTunnel
	useKCP := false
	if _, ok := dataTunnel.(*rtc.MultiTrackTunnel); ok && !tunnel.LooksLikeRelayFrame(payload) {
		delivered = s.maybeWrapReliable(dataTunnel)
		useKCP = true
	}
	s.config.Logger.Debug(fmt.Sprintf("[lk] auto-detected active tunnel: %T", delivered))
	if s.OnConnected != nil {
		s.OnConnected(delivered)
	}
	switch typed := dataTunnel.(type) {
	case *rtc.DCTunnel:
		if forward := typed.OnData(); forward != nil {
			forward(payload)
		}
	case *rtc.MultiTrackTunnel:
		if useKCP {
			if kcpTunnel, ok := delivered.(*rtc.MultiTrackKCPTunnel); ok {
				kcpTunnel.InjectSegment(payload)
			}
		} else {
			typed.DeliverData(payload)
		}
	}
}

func (s *Session) maybeWrapReliable(dataTunnel tunnel.DataTunnel) tunnel.DataTunnel {
	videoTunnel, ok := dataTunnel.(*rtc.MultiTrackTunnel)
	if !ok {
		return dataTunnel
	}
	wrapped := rtc.NewMultiTrackKCPTunnel(videoTunnel, s.config.Logger)
	s.mu.Lock()
	if s.reliableTunnel != nil {
		s.reliableTunnel.StopLayer()
	}
	s.reliableTunnel = wrapped
	s.mu.Unlock()
	s.config.Logger.Debug("[lk] per-track kcp reliability active over video tunnel")
	return wrapped
}

func (s *Session) currentVP8Tun() *rtc.MultiTrackTunnel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.videoTunnel
}

func (s *Session) removePublisherTrack() bool {
	s.mu.Lock()
	if len(s.sampleTransceivers) <= 1 || len(s.sampleTracks) <= 1 {
		s.mu.Unlock()
		s.config.Logger.Debug("[lk] adapt-track-count: refusing to remove cam slot")
		return false
	}
	last := len(s.sampleTransceivers) - 1
	transceiver := s.sampleTransceivers[last]
	s.sampleTransceivers = s.sampleTransceivers[:last]
	s.sampleTracks = s.sampleTracks[:last]
	videoTunnel := s.videoTunnel
	kcpTunnel := s.reliableTunnel
	s.mu.Unlock()
	if kcpTunnel != nil {
		kcpTunnel.RemoveLastSession()
	}
	if videoTunnel != nil {
		videoTunnel.RemoveLastSubTunnel()
	}
	if err := transceiver.Stop(); err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: stop transceiver: %v", err))
		return false
	}
	return true
}

func (s *Session) addPublisherTrack(publisher *webrtc.PeerConnection, slot int) bool {
	source := livekit.TrackSourceScreenShare
	if slot == 0 {
		source = livekit.TrackSourceCamera
	}
	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
	)
	if err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: new track slot=%d: %v", slot, err))
		return false
	}
	transceiver, err := publisher.AddTransceiverFromTrack(track,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: add transceiver slot=%d: %v", slot, err))
		return false
	}
	go rtc.DrainSenderRTCP(transceiver.Sender())
	if err := s.client.SendAddTrack(track.ID(), "videochannel",
		livekit.TrackTypeVideo, source, 1280, 720); err != nil {
		s.config.Logger.Debug(fmt.Sprintf("[lk] adapt-track-count: send add-track slot=%d: %v", slot, err))
		return false
	}
	s.mu.Lock()
	s.sampleTracks = append(s.sampleTracks, track)
	s.sampleTransceivers = append(s.sampleTransceivers, transceiver)
	videoTunnel := s.videoTunnel
	kcpTunnel := s.reliableTunnel
	s.mu.Unlock()
	if videoTunnel != nil {
		newSubTunnel := rtc.NewVP8DataTunnelWithQueue(track, s.config.Obfuscator, s.config.Logger, rtc.KCPCarrierQueueDepth)
		videoTunnel.AddSubTunnel(newSubTunnel)
		if kcpTunnel != nil {
			kcpTunnel.AddSession(newSubTunnel)
		}
	}
	return true
}

func (s *Session) rearmAutoDetect() {
	if s.config.TunnelMode != "" {
		return
	}
	s.mu.Lock()
	s.tunnelDelivered = false
	orphanKCP := s.reliableTunnel
	s.reliableTunnel = nil
	videoTunnel := s.videoTunnel
	channelTunnel := s.channelTunnel
	s.mu.Unlock()
	if orphanKCP != nil {
		orphanKCP.StopLayer()
	}
	if videoTunnel != nil {
		videoTunnel.SetOnData(func(payload []byte) { s.activate(videoTunnel, payload) })
	}
	if channelTunnel != nil {
		channelTunnel.SetOnData(func(payload []byte) { s.activate(channelTunnel, payload) })
	}
}

func (s *Session) onRemoteTrack(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
	if track.Codec().MimeType != webrtc.MimeTypeVP8 {
		go rtc.DrainTrack(track)
		return
	}
	go s.readVP8Track(track)
}

func (s *Session) readVP8Track(track *webrtc.TrackRemote) {
	var vp8Packet codecs.VP8Packet
	var frameBuffer []byte
	var lastSequence uint16
	var haveLastSequence bool
	frameValid := false
	var receivedFrames int
	readBuffer := make([]byte, common.RTPBufSize)
	for {
		readBytes, _, err := track.Read(readBuffer)
		if err != nil {
			return
		}
		packet := &rtp.Packet{}
		if packet.Unmarshal(readBuffer[:readBytes]) != nil {
			continue
		}
		if haveLastSequence && packet.SequenceNumber != lastSequence+1 {
			frameValid = false
			frameBuffer = frameBuffer[:0]
		}
		lastSequence = packet.SequenceNumber
		haveLastSequence = true
		vp8Payload, err := vp8Packet.Unmarshal(packet.Payload)
		if err != nil {
			frameValid = false
			frameBuffer = frameBuffer[:0]
			continue
		}
		if vp8Packet.S == 1 {
			frameBuffer = frameBuffer[:0]
			frameValid = true
		}
		if !frameValid {
			continue
		}
		frameBuffer = append(frameBuffer, vp8Payload...)
		if !packet.Marker {
			continue
		}
		receivedFrames++
		if receivedFrames <= 3 || receivedFrames%200 == 0 {
			s.config.Logger.Debug(fmt.Sprintf("[lk-video] recv vp8 frame #%d %d bytes", receivedFrames, len(frameBuffer)))
		}
		videoTunnel := s.currentVP8Tun()
		if videoTunnel != nil {
			videoTunnel.HandleFrame(frameBuffer)
		}
		frameBuffer = frameBuffer[:0]
		frameValid = false
	}
}
