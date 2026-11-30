package vk

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing-box/transport/call/tunnel/rtc"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"
)

func ConnectCreator(ctx context.Context, cookieStr, joinLink string, readBuf int, dialer N.Dialer, dnsRouter adapter.DNSRouter, logger logger.ContextLogger, maximumBufferedAmounts ...uint64) (*tunnel.RelayBridge, string, error) {
	cfg, err := FetchConfig(logger)
	if err != nil {
		return nil, "", err
	}
	var callInfo *CallInfo
	if joinLink != "" {
		callInfo, err = JoinExistingCall(dialer, cookieStr, joinLink, cfg, logger)
	} else {
		callInfo, err = CreateAndJoinCall(dialer, cookieStr, "", cfg, logger)
	}
	if err != nil {
		return nil, "", err
	}
	if readBuf <= 0 {
		readBuf = 32768
	}
	obf, err := tunnel.NewTunnelObfuscator(tunnel.DeriveSecretFromJoinLink(callInfo.JoinLink))
	if err != nil {
		return nil, "", fmt.Errorf("vk: obfuscator init: %w", err)
	}
	maximumBufferedAmount := common.MaximumDataChannelBufferedAmount
	if len(maximumBufferedAmounts) > 0 && maximumBufferedAmounts[0] > 0 {
		maximumBufferedAmount = maximumBufferedAmounts[0]
	}
	bridge := &Bridge{
		dialer:    dialer,
		dnsRouter: dnsRouter,
		readBuf:   readBuf,
		logger:    logger,
	}
	bridge.newRelay = func() Relay {
		ur := NewTunnelRelay(dialer, logger)
		ur.dnsRouter = dnsRouter
		ur.readBufSize = readBuf
		ur.maximumBufferedAmount = maximumBufferedAmount
		ur.SetObfuscator(obf)
		ur.OnConnected = func(tun tunnel.DataTunnel) {
			bridgeReadBuf := common.VP8BufSize
			switch tun.(type) {
			case *rtc.DCTunnel, *rtc.MultiTrackKCPTunnel:
				bridgeReadBuf = readBuf
			}
			rb := tunnel.NewRelayBridge(tun, "creator", bridgeReadBuf, dialer, logger)
			rb.MarkReady()
			if st, ok := tun.(*rtc.SymmetricScreenTunnel); ok {
				rb.SetOnPeerConfig(func(fps, batch, trackCount int) {
					st.SetTrackCount(trackCount)
					bridge.setScreenSharing(trackCount > 1)
				})
			}
			bridge.mu.Lock()
			bridge.activeBridge = rb
			bridge.mu.Unlock()
		}
		return ur
	}
	go bridge.Run(callInfo, cookieStr, cfg)
	deadline := time.Now().Add(60 * time.Second)
	for {
		bridge.mu.Lock()
		rb := bridge.activeBridge
		bridge.mu.Unlock()
		if rb != nil {
			return rb, callInfo.JoinLink, nil
		}
		if time.Now().After(deadline) {
			return nil, "", fmt.Errorf("vk: creator tunnel timed out")
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func ConnectJoiner(ctx context.Context, joinLink, displayName string, readBuf int, dialer N.Dialer, dnsRouter adapter.DNSRouter, logger logger.ContextLogger, reliable ...bool) (*tunnel.RelayBridge, error) {
	if displayName == "" {
		displayName = "Joiner"
	}
	if readBuf <= 0 {
		readBuf = 32768
	}
	authJSON, err := RunVKAuth(dialer, joinLink, displayName, logger)
	if err != nil {
		return nil, fmt.Errorf("vk: auth: %w", err)
	}
	var params VKAuthParams
	if err := json.Unmarshal([]byte(authJSON), &params); err != nil {
		return nil, fmt.Errorf("vk: decode auth params: %w", err)
	}
	params.TunnelMode = "video"
	params.Reliable = len(reliable) > 0 && reliable[0]
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("vk: encode auth params: %w", err)
	}
	joiner := NewVKJoiner(
		logger,
		nil,
		common.AddTunnelTracks,
		common.ReadTrack,
		dialer,
		dnsRouter,
	)
	tunnelReady := make(chan tunnel.DataTunnel, 1)
	joiner.OnConnected = func(dataTunnel tunnel.DataTunnel) {
		select {
		case tunnelReady <- dataTunnel:
		default:
		}
	}
	joinerDone := make(chan error, 1)
	go func() {
		err := joiner.RunWithParams(string(paramsJSON))
		joiner.Close()
		joinerDone <- err
	}()
	select {
	case dataTunnel := <-tunnelReady:
		bridge := tunnel.NewRelayBridge(dataTunnel, "joiner", readBuf, dialer, logger)
		bridge.SetOnConfigAck(joiner.MarkConfigAcked)
		bridge.MarkReady()
		go func() {
			for {
				select {
				case dataTunnel := <-tunnelReady:
					bridge.SwapTunnel(dataTunnel)
				case err := <-joinerDone:
					if err != nil {
						logger.Warn("vk-joiner: ", err)
					}
					bridge.Close()
					return
				case <-ctx.Done():
					joiner.Close()
					bridge.Close()
					return
				}
			}
		}()
		return bridge, nil
	case err := <-joinerDone:
		if err == nil {
			err = fmt.Errorf("vk: joiner stopped before connecting")
		}
		return nil, err
	case <-ctx.Done():
		joiner.Close()
		return nil, ctx.Err()
	}
}
