package link

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/sagernet/sing-box/common"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/json/badoption"
)

func parseVLESSLink(link string) (option.Outbound, error) {
	linkURL, err := url.Parse(link)
	if err != nil {
		return option.Outbound{}, err
	}
	if linkURL.User == nil || linkURL.User.Username() == "" {
		return option.Outbound{}, E.New("missing uuid")
	}
	var options option.VLESSOutboundOptions
	TLSOptions := option.OutboundTLSOptions{
		ECH:     &option.OutboundECHOptions{},
		UTLS:    &option.OutboundUTLSOptions{},
		Reality: &option.OutboundRealityOptions{},
	}
	options.UUID = linkURL.User.Username()
	options.Server = linkURL.Hostname()
	TLSOptions.ServerName = linkURL.Hostname()
	options.ServerPort = common.StringToType[uint16](linkURL.Port())
	proxy := map[string]string{}
	for key, values := range linkURL.Query() {
		value := values[0]
		switch key {
		case "key", "alpn", "seed", "path", "host":
			proxy[key] = value
		default:
			proxy[key] = value
		}
	}
	postQuantumSupport, exists := proxy["support-x25519mlkem768"]
	if !exists {
		postQuantumSupport = proxy["support_x25519mlkem768"]
	}
	TLSOptions.Reality.SupportX25519MLKEM768 = strings.EqualFold(postQuantumSupport, "true") || postQuantumSupport == "1"
	for key, value := range proxy {
		switch key {
		case "type":
			Transport := option.V2RayTransportOptions{
				HTTPOptions: option.V2RayHTTPOptions{
					Host:    badoption.Listable[string]{},
					Headers: badoption.HTTPHeader{},
				},
				GRPCOptions: option.V2RayGRPCOptions{},
			}
			switch value {
			case "ws":
				Transport.Type = C.V2RayTransportTypeWebsocket
				Transport.WebsocketOptions = v2rayTransportWs(proxy["host"], proxy["path"])
			case "http":
				Transport.Type = C.V2RayTransportTypeHTTP
				if host, exists := proxy["host"]; exists && host != "" {
					Transport.HTTPOptions.Host = strings.Split(host, ",")
				}
				if path, exists := proxy["path"]; exists && path != "" {
					Transport.HTTPOptions.Path = path
				}
			case "grpc":
				Transport.Type = C.V2RayTransportTypeGRPC
				if serviceName, exists := proxy["serviceName"]; exists && serviceName != "" {
					Transport.GRPCOptions.ServiceName = serviceName
				}
			case "xhttp":
				Transport.Type = C.V2RayTransportTypeXHTTP
				if alpn, exists := proxy["alpn"]; exists && alpn != "" {
					TLSOptions.ALPN = strings.Split(alpn, ",")
				} else {
					TLSOptions.ALPN = []string{"h2", "http/1.1"}
				}
				transport := &Transport.XHTTPOptions
				if padding := proxy["x_padding_bytes"]; padding != "" {
					if paddingRange, err := common.ParseXHTTPRange(padding); err == nil {
						transport.XPaddingBytes = paddingRange
					}
				}
				if extra := proxy["extra"]; extra != "" {
					decodedExtra, err := common.DecodeBase64URLSafe(extra)
					if err != nil {
						return option.Outbound{}, E.Cause(err, "invalid XHTTP extra")
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal([]byte(decodedExtra), &fields); err != nil {
						return option.Outbound{}, E.Cause(err, "invalid XHTTP extra")
					}
					if fields == nil {
						return option.Outbound{}, E.New("invalid XHTTP extra: null")
					}
					decodeOption(fields, "mode", "mode", &transport.Mode)
					decodeXHTTPBase(fields, &transport.V2RayXHTTPBaseOptions)
					download := fields["download_settings"]
					if download == nil {
						download = fields["downloadSettings"]
					}
					if download == nil && string(fields["download"]) != "null" {
						download = fields["download"]
					}
					if download != nil {
						var settings XHTTPDownloadOptions
						if err := json.Unmarshal(download, &settings); err != nil {
							return option.Outbound{}, E.Cause(err, "invalid XHTTP download settings")
						}
						transport.Download, err = settings.Build(options.ServerOptions)
						if err != nil {
							return option.Outbound{}, E.Cause(err, "build XHTTP download settings")
						}
					}
				}
				if host, exists := proxy["host"]; exists && host != "" {
					transport.Host = host
				}
				if path, exists := proxy["path"]; exists && path != "" {
					transport.Path = path
				}
				if mode, exists := proxy["mode"]; exists && mode != "" {
					transport.Mode = mode
				}
				transport.XPaddingBytes = transport.GetNormalizedXPaddingBytes()
				if err := transport.Validate(); err != nil {
					return option.Outbound{}, err
				}
			default:
				continue
			}
			options.Transport = &Transport
		case "security":
			if value == "tls" {
				TLSOptions.Enabled = true
			} else if value == "reality" {
				TLSOptions.Enabled = true
				TLSOptions.Reality.Enabled = true
			}
		case "insecure", "skip-cert-verify":
			if value == "1" || value == "true" {
				TLSOptions.Insecure = true
			}
		case "serviceName", "sni", "peer":
			TLSOptions.ServerName = value
		case "alpn":
			TLSOptions.ALPN = strings.Split(value, ",")
		case "fp":
			TLSOptions.UTLS.Enabled = true
			TLSOptions.UTLS.Fingerprint = value
		case "encryption":
			options.Encryption = value
		case "flow":
			if value == "xtls-rprx-vision" {
				options.Flow = "xtls-rprx-vision"
			}
		case "pbk":
			TLSOptions.Reality.PublicKey = value
		case "sid":
			TLSOptions.Reality.ShortID = value
		case "tfo", "tcp-fast-open", "tcp_fast_open":
			if value == "1" || value == "true" {
				options.TCPFastOpen = true
			}
		}
	}
	outbound := option.Outbound{
		Type: C.TypeVLESS,
		Tag:  linkURL.Fragment,
	}
	if TLSOptions.Enabled {
		options.TLS = &TLSOptions
	}
	outbound.Options = &options
	return outbound, nil
}
