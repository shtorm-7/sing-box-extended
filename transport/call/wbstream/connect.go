package wbstream

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing-box/transport/call/tunnel/rtc"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"
)

func ConnectCreator(ctx context.Context, cookieString, roomID, mode string, readBuf int, dialer N.Dialer, dnsRouter adapter.DNSRouter, logger logger.ContextLogger, maximumBufferedAmounts ...uint64) (*tunnel.RelayBridge, string, error) {
	bearer := common.CookieValue(cookieString, AccessTokenEntry)
	if bearer == "" {
		return nil, "", fmt.Errorf("wbstream: cookies missing %s, log into WB Stream and export the cookies again", AccessTokenEntry)
	}
	httpClient := common.HttpClient(dialer)
	requestedRoom := ParseRoomID(roomID)
	resolvedRoomID, roomToken, accessToken, serverURL, err := AuthAsLoggedIn(httpClient, bearer, requestedRoom, "Creator")
	if err != nil {
		return nil, "", fmt.Errorf("wbstream: auth: %w", err)
	}
	if readBuf <= 0 {
		readBuf = 32768
	}
	if mode == "" {
		mode = TunnelModeDC
	}
	obf, err := tunnel.NewTunnelObfuscator(tunnel.DeriveSecretFromJoinLink(resolvedRoomID))
	if err != nil {
		return nil, "", fmt.Errorf("wbstream: obfuscator init: %w", err)
	}

	maximumBufferedAmount := common.MaximumDataChannelBufferedAmount
	if len(maximumBufferedAmounts) > 0 && maximumBufferedAmounts[0] > 0 {
		maximumBufferedAmount = maximumBufferedAmounts[0]
	}
	var relay *tunnel.RelayBridge
	joinSession := func(token, access, server string) (*Session, <-chan tunnel.DataTunnel) {
		tunCh := make(chan tunnel.DataTunnel, 1)
		sess := NewSession(SessionConfig{
			RoomToken:             token,
			ServerURL:             server,
			DisplayName:           "Creator",
			TunnelMode:            mode,
			Obfuscator:            obf,
			Logger:                logger,
			Dialer:                dialer,
			DNSRouter:             dnsRouter,
			RoomID:                resolvedRoomID,
			AccessToken:           access,
			ReadBuf:               readBuf,
			MaximumBufferedAmount: maximumBufferedAmount,
		})
		sess.OnConnected = func(tun tunnel.DataTunnel) {
			select {
			case tunCh <- tun:
			default:
			}
		}
		sess.OnPeerRestart = func() {
			if relay != nil {
				relay.Reset()
			}
		}
		return sess, tunCh
	}

	sess, tunCh := joinSession(roomToken, accessToken, serverURL)
	if err := sess.Start(); err != nil {
		return nil, "", fmt.Errorf("wbstream: session start: %w", err)
	}
	var firstTun tunnel.DataTunnel
	select {
	case firstTun = <-tunCh:
	case <-ctx.Done():
		sess.Close()
		return nil, "", ctx.Err()
	case <-time.After(60 * time.Second):
		sess.Close()
		return nil, "", fmt.Errorf("wbstream: creator tunnel timed out")
	}

	relay = tunnel.NewRelayBridge(firstTun, "creator", bridgeReadBufFor(firstTun, readBuf), dialer, logger)
	go creatorReconnectLoop(ctx, relay, sess, joinSession, httpClient, bearer, resolvedRoomID, readBuf, logger)
	return relay, APIBase + "/room/" + resolvedRoomID, nil
}

func ConnectJoiner(ctx context.Context, roomID, displayName, mode string, readBuf int, dialer N.Dialer, dnsRouter adapter.DNSRouter, logger logger.ContextLogger, maximumBufferedAmounts ...uint64) (*tunnel.RelayBridge, error) {
	roomID = ParseRoomID(roomID)
	if displayName == "" {
		displayName = "Joiner"
	}
	if mode == "" {
		mode = TunnelModeDC
	}
	if readBuf <= 0 {
		readBuf = 32768
	}
	joiner := NewWBStreamJoiner(logger, dialer, dnsRouter, nil)
	if len(maximumBufferedAmounts) > 0 {
		joiner.maximumBufferedAmount = maximumBufferedAmounts[0]
	}
	tunCh := make(chan tunnel.DataTunnel, 1)
	joiner.OnConnected = func(tun tunnel.DataTunnel) {
		select {
		case tunCh <- tun:
		default:
		}
	}
	params := fmt.Sprintf(`{"roomId":%q,"displayName":%q,"tunnelMode":%q}`, roomID, displayName, mode)
	go joiner.RunWithParams(params)
	select {
	case tun := <-tunCh:
		rb := tunnel.NewRelayBridge(tun, "joiner", bridgeReadBufFor(tun, readBuf), dialer, logger)
		rb.SetOnConfigAck(joiner.MarkConfigAcked)
		rb.MarkReady()
		return rb, nil
	case <-ctx.Done():
		joiner.Close()
		return nil, ctx.Err()
	}
}

func creatorReconnectLoop(
	ctx context.Context,
	relay *tunnel.RelayBridge,
	sess *Session,
	joinSession func(token, access, server string) (*Session, <-chan tunnel.DataTunnel),
	httpClient *http.Client,
	bearer, roomID string,
	readBuf int,
	logger logger.ContextLogger,
) {
	current := sess
	for {
		select {
		case <-current.Done():
		case <-ctx.Done():
			return
		}
		current.Close()
		if relay.IsClosed() {
			return
		}
		logger.Debug("wbstream: creator session ended, rejoining")

		var newTun tunnel.DataTunnel
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			if relay.IsClosed() {
				return
			}
			_, roomToken, accessToken, serverURL, err := AuthAsLoggedIn(httpClient, bearer, roomID, "Creator")
			if err != nil {
				logger.Warn(fmt.Sprintf("wbstream: rejoin auth failed: %v, retrying in 5s", err))
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}
			newSess, tunCh := joinSession(roomToken, accessToken, serverURL)
			if err := newSess.Start(); err != nil {
				logger.Warn(fmt.Sprintf("wbstream: rejoin session start failed: %v, retrying", err))
				continue
			}
			select {
			case newTun = <-tunCh:
			case <-ctx.Done():
				newSess.Close()
				return
			case <-time.After(60 * time.Second):
				logger.Warn("wbstream: rejoin tunnel timed out, retrying")
				newSess.Close()
				continue
			}
			current = newSess
			break
		}
		relay.SwapTunnel(newTun)
		logger.Info(fmt.Sprintf("wbstream: creator tunnel reconnected, buf=%d", bridgeReadBufFor(newTun, readBuf)))
	}
}

func bridgeReadBufFor(tun tunnel.DataTunnel, readBuf int) int {
	switch tun.(type) {
	case *rtc.DCTunnel, *rtc.MultiTrackKCPTunnel:
		return readBuf
	}
	return common.VP8BufSize
}
