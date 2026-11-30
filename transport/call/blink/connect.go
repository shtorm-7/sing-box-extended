package blink

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing-box/transport/call/tunnel/rtc"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"
)

type Config struct {
	JoinLink              string
	CookieString          string
	CredentialsPath       string
	Mode                  string
	ReadBuffer            int
	MaximumBufferedAmount uint64
	Creator               bool
	Dialer                N.Dialer
	DNSRouter             adapter.DNSRouter
	Logger                logger.ContextLogger
	InitializeBridge      func(*tunnel.RelayBridge)
}

func Connect(ctx context.Context, config Config) (*tunnel.RelayBridge, error) {
	client := common.HttpClient(config.Dialer)
	client.Timeout = 60 * time.Second
	tokenHeader := config.CookieString
	if config.CredentialsPath != "" {
		storedHeader, err := common.LoadCookies(config.CredentialsPath)
		if err == nil {
			tokenHeader = storedHeader
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	credentials := &credentials{ctx: ctx, path: config.CredentialsPath, client: client, logger: config.Logger, tokens: parseTokens(tokenHeader)}
	if credentials.tokens.Token == "" && credentials.tokens.RefreshToken == "" {
		if config.CredentialsPath == "" {
			return nil, fmt.Errorf("blink: configure credentials_path or provide Blink tokens in cookies")
		}
		if err := credentials.login(); err != nil {
			return nil, err
		}
	}
	var chatID int64
	var err error
	if config.Creator && config.JoinLink == "" {
		chatID, err = credentials.createChat(randomChatName())
	} else {
		chatID, err = credentials.resolveChatID(config.JoinLink)
	}
	if err != nil {
		return nil, err
	}
	obfuscator, err := tunnel.NewTunnelObfuscator(tunnel.DeriveSecretFromJoinLink(strconv.FormatInt(chatID, 10)))
	if err != nil {
		return nil, err
	}
	role := "joiner"
	if config.Creator {
		role = "creator"
		config.Logger.Notice("call[blink]: join_link=", JoinLink(chatID))
	}
	mode, reliable := strings.CutSuffix(config.Mode, "+kcp")
	if mode == "" && !config.Creator {
		mode = TunnelModeVideo
	}
	if mode != "" && mode != TunnelModeVideo && mode != TunnelModeDC {
		return nil, fmt.Errorf("blink: unsupported tunnel mode %q", config.Mode)
	}
	var activeBridge atomic.Pointer[tunnel.RelayBridge]
	ready := make(chan *tunnel.RelayBridge, 1)
	startupError := make(chan error, 1)
	go func() {
		for ctx.Err() == nil {
			connection, err := credentials.connectCall(chatID)
			if err == nil {
				session := NewSession(SessionConfig{
					RoomToken:             connection.Token,
					ServerURL:             connection.APIEndpoint,
					TunnelMode:            mode,
					Obfuscator:            obfuscator,
					Logger:                config.Logger,
					Dialer:                config.Dialer,
					DNSRouter:             config.DNSRouter,
					ReadBuf:               config.ReadBuffer,
					MaximumBufferedAmount: config.MaximumBufferedAmount,
					VP8FPS:                24,
					VP8Batch:              30,
					IsJoiner:              !config.Creator,
					Reliable:              reliable,
				})
				session.OnPeerRestart = func() {
					if bridge := activeBridge.Load(); bridge != nil {
						bridge.Reset()
					}
				}
				session.OnConnected = func(dataTunnel tunnel.DataTunnel) {
					if ctx.Err() != nil {
						return
					}
					bridge := activeBridge.Load()
					if bridge != nil {
						bridge.SetOnPeerConfig(func(_, _, trackCount int) { session.AdaptTrackCount(trackCount) })
						bridge.SetOnConfigAck(session.MarkConfigAcked)
						bridge.SwapTunnel(dataTunnel)
						return
					}
					readBuffer := common.VP8BufSize
					switch dataTunnel.(type) {
					case *rtc.DCTunnel, *rtc.MultiTrackKCPTunnel:
						readBuffer = config.ReadBuffer
					}
					bridge = tunnel.NewRelayBridge(dataTunnel, role, readBuffer, config.Dialer, config.Logger, func(bridge *tunnel.RelayBridge) {
						if config.InitializeBridge != nil {
							config.InitializeBridge(bridge)
						}
						bridge.SetOnPeerConfig(func(_, _, trackCount int) { session.AdaptTrackCount(trackCount) })
						bridge.SetOnConfigAck(session.MarkConfigAcked)
					})
					bridge.MarkReady()
					activeBridge.Store(bridge)
					ready <- bridge
				}
				err = session.Start()
				if err == nil {
					select {
					case <-ctx.Done():
					case <-session.Done():
					}
				}
				session.Close()
			}
			if err != nil {
				if activeBridge.Load() == nil {
					startupError <- err
					return
				}
				config.Logger.Warn("call[blink]: reconnect: ", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()
	select {
	case bridge := <-ready:
		return bridge, nil
	case err := <-startupError:
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
