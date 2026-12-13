package clash

import (
	"strconv"

	"github.com/sagernet/sing-box/common"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

type XHTTPOptions struct {
	Mode             string                `yaml:"mode,omitempty"`
	Base             XHTTPBaseOptions      `yaml:",inline"`
	DownloadSettings *XHTTPDownloadOptions `yaml:"download-settings,omitempty"`
}

type XHTTPBaseOptions struct {
	Host                         *string                     `yaml:"host,omitempty"`
	Path                         *string                     `yaml:"path,omitempty"`
	Headers                      *map[string]string          `yaml:"headers,omitempty"`
	DomainStrategy               *XHTTPDomainStrategy        `yaml:"domain-strategy,omitempty"`
	XPaddingBytes                *XHTTPRange                 `yaml:"x-padding-bytes,omitempty"`
	NoGRPCHeader                 *bool                       `yaml:"no-grpc-header,omitempty"`
	NoSSEHeader                  *bool                       `yaml:"no-sse-header,omitempty"`
	MaxEachPostBytes             *XHTTPRange                 `yaml:"sc-max-each-post-bytes,omitempty"`
	MinPostsIntervalMilliseconds *XHTTPRange                 `yaml:"sc-min-posts-interval-ms,omitempty"`
	MaxBufferedPosts             *int64                      `yaml:"sc-max-buffered-posts,omitempty"`
	StreamUpServerSeconds        *XHTTPRange                 `yaml:"sc-stream-up-server-secs,omitempty"`
	ServerMaxHeaderBytes         *int                        `yaml:"server-max-header-bytes,omitempty"`
	TrustedXForwardedFor         *badoption.Listable[string] `yaml:"trusted-x-forwarded-for,omitempty"`
	XPaddingObfuscationMode      *bool                       `yaml:"x-padding-obfs-mode,omitempty"`
	XPaddingKey                  *string                     `yaml:"x-padding-key,omitempty"`
	XPaddingHeader               *string                     `yaml:"x-padding-header,omitempty"`
	XPaddingPlacement            *string                     `yaml:"x-padding-placement,omitempty"`
	XPaddingMethod               *string                     `yaml:"x-padding-method,omitempty"`
	UplinkHTTPMethod             *string                     `yaml:"uplink-http-method,omitempty"`
	SessionPlacement             *string                     `yaml:"session-placement,omitempty"`
	SessionKey                   *string                     `yaml:"session-key,omitempty"`
	SequencePlacement            *string                     `yaml:"seq-placement,omitempty"`
	SequenceKey                  *string                     `yaml:"seq-key,omitempty"`
	UplinkDataPlacement          *string                     `yaml:"uplink-data-placement,omitempty"`
	UplinkDataKey                *string                     `yaml:"uplink-data-key,omitempty"`
	UplinkChunkSize              *XHTTPRange                 `yaml:"uplink-chunk-size,omitempty"`
	SessionIDTable               *string                     `yaml:"session-id-table,omitempty"`
	SessionIDLength              *XHTTPRange                 `yaml:"session-id-length,omitempty"`
	CongestionController         *string                     `yaml:"congestion-controller,omitempty"`
	CongestionWindow             *int                        `yaml:"cwnd,omitempty"`
	SessionTable                 *string                     `yaml:"session-table,omitempty"`
	SessionLength                *XHTTPRange                 `yaml:"session-length,omitempty"`
	ReuseSettings                *XHTTPReuseSettings         `yaml:"reuse-settings,omitempty"`
	XMUX                         *XHTTPReuseSettings         `yaml:"xmux,omitempty"`
}

type XHTTPReuseSettings struct {
	MaxConcurrency     XHTTPRange           `yaml:"max-concurrency,omitempty"`
	MaxConnections     XHTTPRange           `yaml:"max-connections,omitempty"`
	MaxReuseTimes      XHTTPRange           `yaml:"c-max-reuse-times,omitempty"`
	MaxRequestTimes    XHTTPRange           `yaml:"h-max-request-times,omitempty"`
	MaxReusableSeconds XHTTPRange           `yaml:"h-max-reusable-secs,omitempty"`
	KeepAlivePeriod    XHTTPKeepAlivePeriod `yaml:"h-keep-alive-period,omitempty"`
}

type XHTTPDownloadOptions struct {
	Base                        XHTTPBaseOptions `yaml:",inline"`
	Server                      *string          `yaml:"server,omitempty"`
	Port                        *uint16          `yaml:"port,omitempty"`
	Detour                      string           `yaml:"detour,omitempty"`
	DialerProxy                 string           `yaml:"dialer-proxy,omitempty"`
	ServerName                  *string          `yaml:"servername,omitempty"`
	TLS                         *bool            `yaml:"tls,omitempty"`
	SNI                         *string          `yaml:"sni,omitempty"`
	SkipCertificateVerification *bool            `yaml:"skip-cert-verify,omitempty"`
	ALPN                        *[]string        `yaml:"alpn,omitempty"`
	ClientFingerprint           *string          `yaml:"client-fingerprint,omitempty"`
	CustomCA                    *string          `yaml:"ca,omitempty"`
	CustomCAString              *string          `yaml:"ca-str,omitempty"`
	Certificate                 *string          `yaml:"certificate,omitempty"`
	PrivateKey                  *string          `yaml:"private-key,omitempty"`
	ECHOptions                  *ECHOptions      `yaml:"ech-opts,omitempty"`
	RealityOptions              *RealityOptions  `yaml:"reality-opts,omitempty"`
}

type XHTTPRange badoption.Range[int]
type XHTTPKeepAlivePeriod int64
type XHTTPDomainStrategy option.DomainStrategy

func (x *XHTTPOptions) Build(server ServerOptions, parentTLS *TLSOptions) (option.V2RayXHTTPOptions, error) {
	transport := option.V2RayXHTTPOptions{
		Mode:                  x.Mode,
		V2RayXHTTPBaseOptions: x.Base.Build(option.V2RayXHTTPBaseOptions{}),
	}
	settings := x.DownloadSettings
	if settings != nil {
		download := &option.V2RayXHTTPDownloadOptions{
			V2RayXHTTPBaseOptions: settings.Base.Build(transport.V2RayXHTTPBaseOptions),
			ServerOptions:         server.Build(),
			Detour:                settings.Detour,
		}
		applyXHTTPOverride(&download.Server, settings.Server)
		applyXHTTPOverride(&download.ServerPort, settings.Port)
		if download.Detour == "" {
			download.Detour = settings.DialerProxy
		}
		var tlsOptions TLSOptions
		if parentTLS != nil {
			tlsOptions = *parentTLS
		}
		applyXHTTPOverride(&tlsOptions.TLS, settings.TLS)
		applyXHTTPOverride(&tlsOptions.SNI, settings.SNI)
		applyXHTTPOverride(&tlsOptions.SkipCertVerify, settings.SkipCertificateVerification)
		applyXHTTPOverride(&tlsOptions.ALPN, settings.ALPN)
		applyXHTTPOverride(&tlsOptions.ClientFingerprint, settings.ClientFingerprint)
		applyXHTTPOverride(&tlsOptions.CustomCA, settings.CustomCA)
		applyXHTTPOverride(&tlsOptions.CustomCAString, settings.CustomCAString)
		applyXHTTPOverride(&tlsOptions.Certificate, settings.Certificate)
		applyXHTTPOverride(&tlsOptions.PrivateKey, settings.PrivateKey)
		if settings.ECHOptions != nil {
			tlsOptions.ECHOpts = settings.ECHOptions
		}
		if settings.RealityOptions != nil {
			tlsOptions.RealityOpts = settings.RealityOptions
		}
		applyXHTTPOverride(&tlsOptions.SNI, settings.ServerName)
		if tlsOptions.TLS {
			download.OutboundTLSOptionsContainer = clashTLSOptions(download.Server, &tlsOptions)
		}
		transport.Download = download
	}
	if err := transport.Validate(); err != nil {
		return option.V2RayXHTTPOptions{}, err
	}
	return transport, nil
}

func (x *XHTTPBaseOptions) Build(options option.V2RayXHTTPBaseOptions) option.V2RayXHTTPBaseOptions {
	applyXHTTPOverride(&options.Host, x.Host)
	applyXHTTPOverride(&options.Path, x.Path)
	applyXHTTPOverride(&options.Headers, x.Headers)
	applyXHTTPOverride(&options.DomainStrategy, (*option.DomainStrategy)(x.DomainStrategy))
	applyXHTTPOverride(&options.XPaddingBytes, (*badoption.Range[int])(x.XPaddingBytes))
	applyXHTTPOverride(&options.NoGRPCHeader, x.NoGRPCHeader)
	applyXHTTPOverride(&options.NoSSEHeader, x.NoSSEHeader)
	if x.MaxEachPostBytes != nil {
		options.ScMaxEachPostBytes = (*badoption.Range[int])(x.MaxEachPostBytes)
	}
	if x.MinPostsIntervalMilliseconds != nil {
		options.ScMinPostsIntervalMs = (*badoption.Range[int])(x.MinPostsIntervalMilliseconds)
	}
	applyXHTTPOverride(&options.ScMaxBufferedPosts, x.MaxBufferedPosts)
	if x.StreamUpServerSeconds != nil {
		options.ScStreamUpServerSecs = (*badoption.Range[int])(x.StreamUpServerSeconds)
	}
	applyXHTTPOverride(&options.ServerMaxHeaderBytes, x.ServerMaxHeaderBytes)
	applyXHTTPOverride(&options.TrustedXForwardedFor, x.TrustedXForwardedFor)
	applyXHTTPOverride(&options.XPaddingObfsMode, x.XPaddingObfuscationMode)
	applyXHTTPOverride(&options.XPaddingKey, x.XPaddingKey)
	applyXHTTPOverride(&options.XPaddingHeader, x.XPaddingHeader)
	applyXHTTPOverride(&options.XPaddingPlacement, x.XPaddingPlacement)
	applyXHTTPOverride(&options.XPaddingMethod, x.XPaddingMethod)
	applyXHTTPOverride(&options.UplinkHTTPMethod, x.UplinkHTTPMethod)
	applyXHTTPOverride(&options.SessionPlacement, x.SessionPlacement)
	applyXHTTPOverride(&options.SessionKey, x.SessionKey)
	applyXHTTPOverride(&options.SeqPlacement, x.SequencePlacement)
	applyXHTTPOverride(&options.SeqKey, x.SequenceKey)
	applyXHTTPOverride(&options.UplinkDataPlacement, x.UplinkDataPlacement)
	applyXHTTPOverride(&options.UplinkDataKey, x.UplinkDataKey)
	if x.UplinkChunkSize != nil {
		options.UplinkChunkSize = (*badoption.Range[int])(x.UplinkChunkSize)
	}
	applyXHTTPOverride(&options.SessionIDTable, x.SessionIDTable)
	applyXHTTPOverride(&options.SessionIDLength, (*badoption.Range[int])(x.SessionIDLength))
	applyXHTTPOverride(&options.CongestionController, x.CongestionController)
	applyXHTTPOverride(&options.CWND, x.CongestionWindow)
	applyXHTTPOverride(&options.SessionIDTable, x.SessionTable)
	applyXHTTPOverride(&options.SessionIDLength, (*badoption.Range[int])(x.SessionLength))
	options.XPaddingBytes = options.GetNormalizedXPaddingBytes()
	reuse := x.ReuseSettings
	if reuse == nil {
		reuse = x.XMUX
	}
	if reuse != nil {
		options.Xmux = &option.V2RayXHTTPXmuxOptions{
			MaxConcurrency:   badoption.Range[int](reuse.MaxConcurrency),
			MaxConnections:   badoption.Range[int](reuse.MaxConnections),
			CMaxReuseTimes:   badoption.Range[int](reuse.MaxReuseTimes),
			HMaxRequestTimes: badoption.Range[int](reuse.MaxRequestTimes),
			HMaxReusableSecs: badoption.Range[int](reuse.MaxReusableSeconds),
			HKeepAlivePeriod: int64(reuse.KeepAlivePeriod),
		}
	}
	return options
}

func (r *XHTTPRange) UnmarshalText(text []byte) error {
	value, err := common.ParseXHTTPRange(string(text))
	if err != nil {
		return err
	}
	*r = XHTTPRange(value)
	return nil
}

func (p *XHTTPKeepAlivePeriod) UnmarshalText(text []byte) error {
	value, err := strconv.ParseInt(string(text), 10, 64)
	if err != nil {
		return err
	}
	*p = XHTTPKeepAlivePeriod(value)
	return nil
}

func (s *XHTTPDomainStrategy) UnmarshalText(text []byte) error {
	return (*option.DomainStrategy)(s).UnmarshalJSON([]byte(strconv.Quote(string(text))))
}

func applyXHTTPOverride[Value any](destination *Value, value *Value) {
	if value != nil {
		*destination = *value
	}
}
