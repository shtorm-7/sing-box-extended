package link

import (
	"encoding/json"
	"strconv"

	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	singjson "github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/common/json/badoption"
)

type XHTTPDownloadOptions struct {
	Server          *string                      `json:"server"`
	Port            XHTTPPort                    `json:"server_port"`
	Detour          string                       `json:"detour"`
	Security        string                       `json:"security"`
	TLS             *option.OutboundTLSOptions   `json:"tls"`
	TLSSettings     *XHTTPTLSOptions             `json:"tls_settings"`
	RealitySettings *XHTTPTLSOptions             `json:"reality_settings"`
	Base            option.V2RayXHTTPBaseOptions `json:"-"`
}

type XHTTPTLSOptions struct {
	ServerName            *string                    `json:"server_name"`
	ALPN                  badoption.Listable[string] `json:"alpn"`
	AllowInsecure         bool                       `json:"allow_insecure"`
	MinVersion            string                     `json:"min_version"`
	MaxVersion            string                     `json:"max_version"`
	Fingerprint           string                     `json:"fingerprint"`
	PublicKey             string                     `json:"public_key"`
	Password              string                     `json:"password"`
	ShortID               string                     `json:"short_id"`
	SupportX25519MLKEM768 bool                       `json:"support_x25519mlkem768"`
}

type XHTTPPort uint16

func (p *XHTTPPort) UnmarshalJSON(content []byte) error {
	var text string
	if err := json.Unmarshal(content, &text); err != nil {
		text = string(content)
	}
	port, err := strconv.ParseUint(text, 10, 16)
	if err != nil || port == 0 {
		return E.New("invalid download port")
	}
	*p = XHTTPPort(port)
	return nil
}

func (x *XHTTPDownloadOptions) Build(server option.ServerOptions) (*option.V2RayXHTTPDownloadOptions, error) {
	if x.Server != nil {
		server.Server = *x.Server
	}
	if x.Port != 0 {
		server.ServerPort = uint16(x.Port)
	}
	download := &option.V2RayXHTTPDownloadOptions{
		ServerOptions:         server,
		Detour:                x.Detour,
		V2RayXHTTPBaseOptions: x.Base,
	}
	download.XPaddingBytes = download.GetNormalizedXPaddingBytes()
	security := x.Security
	if security == "" {
		switch {
		case x.TLSSettings != nil:
			security = "tls"
		case x.RealitySettings != nil:
			security = "reality"
		}
	}
	switch security {
	case "":
		download.TLS = x.TLS
	case "none":
	case "tls":
		download.TLS = x.TLSSettings.Build(server.Server)
	case "reality":
		settings := x.RealitySettings
		if settings == nil {
			return nil, E.New("missing realitySettings")
		}
		publicKey := settings.PublicKey
		if publicKey == "" {
			publicKey = settings.Password
		}
		if publicKey == "" {
			return nil, E.New("missing REALITY public key")
		}
		download.TLS = settings.Build(server.Server)
		download.TLS.Reality = &option.OutboundRealityOptions{
			Enabled:               true,
			PublicKey:             publicKey,
			ShortID:               settings.ShortID,
			SupportX25519MLKEM768: settings.SupportX25519MLKEM768,
		}
	default:
		return nil, E.New("unsupported security: ", security)
	}
	return download, nil
}

func (x *XHTTPTLSOptions) Build(server string) *option.OutboundTLSOptions {
	options := &option.OutboundTLSOptions{Enabled: true, ServerName: server}
	if x == nil {
		return options
	}
	if x.ServerName != nil {
		options.ServerName = *x.ServerName
	}
	options.ALPN = x.ALPN
	options.Insecure = x.AllowInsecure
	options.MinVersion = x.MinVersion
	options.MaxVersion = x.MaxVersion
	if x.Fingerprint != "" {
		options.UTLS = &option.OutboundUTLSOptions{Enabled: true, Fingerprint: x.Fingerprint}
	}
	return options
}

func (x *XHTTPDownloadOptions) UnmarshalJSON(content []byte) error {
	type downloadOptions XHTTPDownloadOptions
	fields, err := decodeXHTTPSettings(content, (*downloadOptions)(x), map[string]string{
		"server": "address", "server_port": "port", "detour": "", "security": "", "tls": "",
		"tls_settings": "tlsSettings", "reality_settings": "realitySettings",
		"xhttp_settings": "xhttpSettings", "splithttp_settings": "splithttpSettings",
	})
	if err != nil {
		return err
	}
	if raw := fields["tls"]; raw != nil {
		var enabled struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.Unmarshal(raw, &enabled); err != nil || enabled.Enabled == nil {
			return E.New("missing tls.enabled")
		}
	}
	decodeXHTTPBase(fields, &x.Base)
	transport := fields["xhttp_settings"]
	if transport == nil {
		transport = fields["splithttp_settings"]
	}
	if transport != nil {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(transport, &nested); err != nil {
			return E.Cause(err, "invalid download transport")
		}
		decodeXHTTPBase(nested, &x.Base)
	}
	return nil
}

func (x *XHTTPTLSOptions) UnmarshalJSON(content []byte) error {
	type tlsOptions XHTTPTLSOptions
	_, err := decodeXHTTPSettings(content, (*tlsOptions)(x), map[string]string{
		"server_name": "serverName", "alpn": "", "allow_insecure": "allowInsecure",
		"min_version": "minVersion", "max_version": "maxVersion", "fingerprint": "",
		"public_key": "publicKey", "password": "", "short_id": "shortId",
		"support_x25519mlkem768": "supportX25519MLKEM768",
	})
	return err
}

func decodeXHTTPSettings(content []byte, destination any, aliases map[string]string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, E.New("unexpected null")
	}
	for name, alias := range aliases {
		if alias != "" && fields[name] == nil && fields[alias] != nil {
			fields[name] = fields[alias]
			delete(fields, alias)
		}
		if string(fields[name]) == "null" {
			return nil, E.New("invalid ", name, ": null")
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return fields, singjson.Unmarshal(normalized, destination)
}

func decodeXHTTPBase(fields map[string]json.RawMessage, options *option.V2RayXHTTPBaseOptions) {
	decodeOption(fields, "host", "host", &options.Host)
	decodeOption(fields, "path", "path", &options.Path)
	decodeOption(fields, "domain_strategy", "domainStrategy", &options.DomainStrategy)
	decodeOption(fields, "trusted_x_forwarded_for", "trustedXForwardedFor", &options.TrustedXForwardedFor)
	decodeOption(fields, "congestion_controller", "congestionController", &options.CongestionController)
	decodeOption(fields, "cwnd", "cwnd", &options.CWND)
	decodeOption(fields, "headers", "headers", &options.Headers)
	decodeOption(fields, "x_padding_bytes", "xPaddingBytes", &options.XPaddingBytes)
	decodeOption(fields, "x_padding_obfs_mode", "xPaddingObfsMode", &options.XPaddingObfsMode)
	decodeOption(fields, "x_padding_key", "xPaddingKey", &options.XPaddingKey)
	decodeOption(fields, "x_padding_header", "xPaddingHeader", &options.XPaddingHeader)
	decodeOption(fields, "x_padding_placement", "xPaddingPlacement", &options.XPaddingPlacement)
	decodeOption(fields, "x_padding_method", "xPaddingMethod", &options.XPaddingMethod)
	decodeOption(fields, "no_grpc_header", "noGRPCHeader", &options.NoGRPCHeader)
	decodeOption(fields, "no_sse_header", "noSSEHeader", &options.NoSSEHeader)
	decodeOption(fields, "sc_max_each_post_bytes", "scMaxEachPostBytes", &options.ScMaxEachPostBytes)
	decodeOption(fields, "sc_min_posts_interval_ms", "scMinPostsIntervalMs", &options.ScMinPostsIntervalMs)
	decodeOption(fields, "sc_max_buffered_posts", "scMaxBufferedPosts", &options.ScMaxBufferedPosts)
	decodeOption(fields, "sc_stream_up_server_secs", "scStreamUpServerSecs", &options.ScStreamUpServerSecs)
	decodeOption(fields, "server_max_header_bytes", "serverMaxHeaderBytes", &options.ServerMaxHeaderBytes)
	decodeOption(fields, "uplink_http_method", "uplinkHTTPMethod", &options.UplinkHTTPMethod)
	decodeOption(fields, "uplink_data_placement", "uplinkDataPlacement", &options.UplinkDataPlacement)
	decodeOption(fields, "uplink_data_key", "uplinkDataKey", &options.UplinkDataKey)
	decodeOption(fields, "uplink_chunk_size", "uplinkChunkSize", &options.UplinkChunkSize)
	decodeOption(fields, "session_placement", "sessionPlacement", &options.SessionPlacement)
	decodeOption(fields, "session_key", "sessionKey", &options.SessionKey)
	decodeOption(fields, "session_table", "sessionTable", &options.SessionIDTable)
	decodeOption(fields, "session_length", "sessionLength", &options.SessionIDLength)
	decodeOption(fields, "session_id_table", "sessionIDTable", &options.SessionIDTable)
	decodeOption(fields, "session_id_length", "sessionIDLength", &options.SessionIDLength)
	decodeOption(fields, "seq_placement", "seqPlacement", &options.SeqPlacement)
	decodeOption(fields, "seq_key", "seqKey", &options.SeqKey)
	var multiplexFields map[string]json.RawMessage
	decodeOption(fields, "xmux", "xmux", &multiplexFields)
	if multiplexFields != nil {
		multiplexOptions := &option.V2RayXHTTPXmuxOptions{}
		decodeOption(multiplexFields, "max_concurrency", "maxConcurrency", &multiplexOptions.MaxConcurrency)
		decodeOption(multiplexFields, "max_connections", "maxConnections", &multiplexOptions.MaxConnections)
		decodeOption(multiplexFields, "c_max_reuse_times", "cMaxReuseTimes", &multiplexOptions.CMaxReuseTimes)
		decodeOption(multiplexFields, "h_max_request_times", "hMaxRequestTimes", &multiplexOptions.HMaxRequestTimes)
		decodeOption(multiplexFields, "h_max_reusable_secs", "hMaxReusableSecs", &multiplexOptions.HMaxReusableSecs)
		decodeOption(multiplexFields, "h_keep_alive_period", "hKeepAlivePeriod", &multiplexOptions.HKeepAlivePeriod)
		options.Xmux = multiplexOptions
	}
}
