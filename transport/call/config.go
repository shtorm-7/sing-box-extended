package call

import (
	"context"
	"fmt"
	"net"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/transport/call/bitrix"
	"github.com/sagernet/sing-box/transport/call/blink"
	"github.com/sagernet/sing-box/transport/call/dion"
	"github.com/sagernet/sing-box/transport/call/telemost"
	"github.com/sagernet/sing-box/transport/call/tunnel"
	"github.com/sagernet/sing-box/transport/call/vk"
	"github.com/sagernet/sing-box/transport/call/wbstream"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"
)

type Role int

const (
	RoleCreator Role = iota
	RoleJoiner
)

type Config struct {
	Platform          string
	Mode              string
	JoinLink          string
	Cookies           string
	CookieString      string
	CredentialsPath   string
	Email             string
	Password          string
	ReadBuffer        int
	MaxBufferedAmount int
	Role              Role
	Dialer            N.Dialer
	DNSRouter         adapter.DNSRouter
	Logger            logger.ContextLogger
	InitializeBridge  func(*Bridge)
}

func Connect(ctx context.Context, cfg Config) (*Bridge, error) {
	readBuf := cfg.ReadBuffer
	if readBuf <= 0 {
		readBuf = 32768
	}
	maximumBufferedAmount := uint64(max(cfg.MaxBufferedAmount, 0))
	log := cfg.Logger
	if log == nil {
		log = logger.NOP()
	}
	cookieStr := cfg.CookieString
	if cookieStr == "" {
		cookieStr = cfg.Cookies
	}
	switch cfg.Platform {
	case "telemost":
		switch cfg.Role {
		case RoleCreator:
			relay, joinLink, err := telemost.ConnectCreator(ctx, cookieStr, cfg.JoinLink, readBuf, cfg.Dialer, cfg.DNSRouter, log)
			if err != nil {
				return nil, err
			}
			log.Notice(fmt.Sprintf("call[telemost]: join_link=%s", joinLink))
			return &Bridge{relay: relay}, nil
		case RoleJoiner:
			relay, err := telemost.ConnectJoiner(ctx, cfg.JoinLink, "", readBuf, cfg.Dialer, cfg.DNSRouter, log)
			if err != nil {
				return nil, err
			}
			return &Bridge{relay: relay}, nil
		}
	case "blink":
		if cfg.Role != RoleCreator && cfg.Role != RoleJoiner {
			break
		}
		blinkContext, cancel := context.WithCancel(ctx)
		relay, err := blink.Connect(blinkContext, blink.Config{
			JoinLink:              cfg.JoinLink,
			CookieString:          cookieStr,
			CredentialsPath:       cfg.CredentialsPath,
			Mode:                  cfg.Mode,
			ReadBuffer:            readBuf,
			MaximumBufferedAmount: maximumBufferedAmount,
			Creator:               cfg.Role == RoleCreator,
			Dialer:                cfg.Dialer,
			DNSRouter:             cfg.DNSRouter,
			Logger:                log,
			InitializeBridge: func(relay *tunnel.RelayBridge) {
				if cfg.InitializeBridge != nil {
					cfg.InitializeBridge(NewBridge(relay))
				}
			},
		})
		if err != nil {
			cancel()
			return nil, err
		}
		return &Bridge{relay: relay, cancel: cancel}, nil
	case "wbstream":
		switch cfg.Role {
		case RoleCreator:
			relay, joinLink, err := wbstream.ConnectCreator(ctx, cookieStr, cfg.JoinLink, cfg.Mode, readBuf, cfg.Dialer, cfg.DNSRouter, log, maximumBufferedAmount)
			if err != nil {
				return nil, err
			}
			log.Notice(fmt.Sprintf("call[wbstream]: join_link=%s", joinLink))
			return &Bridge{relay: relay}, nil
		case RoleJoiner:
			relay, err := wbstream.ConnectJoiner(ctx, cfg.JoinLink, "", cfg.Mode, readBuf, cfg.Dialer, cfg.DNSRouter, log, maximumBufferedAmount)
			if err != nil {
				return nil, err
			}
			return &Bridge{relay: relay}, nil
		}
	case "vk":
		switch cfg.Role {
		case RoleCreator:
			relay, joinLink, err := vk.ConnectCreator(ctx, cookieStr, cfg.JoinLink, readBuf, cfg.Dialer, cfg.DNSRouter, log, maximumBufferedAmount)
			if err != nil {
				return nil, err
			}
			log.Notice(fmt.Sprintf("call[vk]: join_link=%s", joinLink))
			return &Bridge{relay: relay}, nil
		case RoleJoiner:
			joinerContext, cancel := context.WithCancel(ctx)
			relay, err := vk.ConnectJoiner(joinerContext, cfg.JoinLink, "", readBuf, cfg.Dialer, cfg.DNSRouter, log, cfg.Mode == "video+kcp")
			if err != nil {
				cancel()
				return nil, err
			}
			return &Bridge{relay: relay, cancel: cancel}, nil
		}
	case "bitrix":
		switch cfg.Role {
		case RoleJoiner:
			relay, err := bitrix.ConnectJoiner(ctx, cfg.JoinLink, "", cfg.Mode, readBuf, cfg.Dialer, cfg.DNSRouter, log, maximumBufferedAmount)
			if err != nil {
				return nil, err
			}
			return &Bridge{relay: relay}, nil
		}
	case "dion":
		switch cfg.Role {
		case RoleCreator:
			relay, joinLink, err := dion.ConnectCreator(ctx, cookieStr, cfg.JoinLink, cfg.Email, cfg.Password, readBuf, cfg.Dialer, cfg.DNSRouter, log)
			if err != nil {
				return nil, err
			}
			log.Notice(fmt.Sprintf("call[dion]: join_link=%s", joinLink))
			return &Bridge{relay: relay}, nil
		case RoleJoiner:
			relay, err := dion.ConnectJoiner(ctx, cfg.JoinLink, "", readBuf, cfg.Dialer, cfg.DNSRouter, log)
			if err != nil {
				return nil, err
			}
			return &Bridge{relay: relay}, nil
		}
	}
	return nil, E.New("call: unsupported platform ", cfg.Platform)
}

type Bridge struct {
	relay  *tunnel.RelayBridge
	cancel context.CancelFunc
}

func NewBridge(relay *tunnel.RelayBridge) *Bridge {
	return &Bridge{relay: relay}
}

func (b *Bridge) Close() error {
	if b.cancel != nil {
		b.cancel()
	}
	b.relay.Close()
	return nil
}

func (b *Bridge) DialContext(ctx context.Context, destination string) (net.Conn, error) {
	return b.relay.DialContext(ctx, destination)
}

func (b *Bridge) ListenPacket(ctx context.Context, destination string) (net.Conn, error) {
	return b.relay.ListenPacket(ctx, destination)
}

func (b *Bridge) SetAcceptHandler(fn func(conn net.Conn, destination string)) {
	b.relay.SetAcceptHandler(fn)
}

func (b *Bridge) SetUDPAcceptHandler(fn func(conn net.Conn, destination string)) {
	b.relay.SetUDPAcceptHandler(fn)
}
