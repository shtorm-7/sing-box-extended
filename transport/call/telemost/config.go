package telemost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing/common/logger"
	N "github.com/sagernet/sing/common/network"

	"github.com/kulikov0/headless-client"
)

const (
	fallbackAppVersion = "211.2.0"
	fallbackSDKVersion = "5.28.0"
)

var (
	globalParamsPattern = regexp.MustCompile(`var globalParams\s*=\s*`)
	appBundlePattern    = regexp.MustCompile(`src="([^"]+app\.js)"`)

	sdkVersionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`buildInfo\s*=\s*\{version:"(\d+\.\d+\.\d+)"`),
		regexp.MustCompile(`goloom-sdk@(\d+\.\d+\.\d+)`),
		regexp.MustCompile(`goloom_sdk_version:"(\d+\.\d+\.\d+)"`),
		regexp.MustCompile(`"@yandex-video-platform/goloom-sdk":"(\d+\.\d+\.\d+)"`),
		regexp.MustCompile(`goloom-sdk\.(\d+\.\d+\.\d+)\.js`),
	}
)

type TelemostConfig struct {
	AppVersion string
	SDKVersion string
}

func FetchConfig(dialer N.Dialer, logger logger.ContextLogger) TelemostConfig {
	var config TelemostConfig
	client := common.HttpClient(dialer)
	page, err := getConfigResource(client, "https://telemost.yandex.ru/", headless.DestDocument)
	if err != nil {
		logger.Debug(fmt.Sprintf("[config] failed to fetch telemost.yandex.ru: %v", err))
		return finishConfig(config, logger)
	}
	config.AppVersion = parseAppVersion(page, logger)
	config.SDKVersion = fetchSDKVersion(client, page, logger)
	return finishConfig(config, logger)
}

func parseAppVersion(page []byte, logger logger.ContextLogger) string {
	location := globalParamsPattern.FindIndex(page)
	if location == nil {
		logger.Debug("[config] globalParams not found in page")
		return ""
	}
	var params struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(bytes.NewReader(page[location[1]:])).Decode(&params); err != nil {
		logger.Debug(fmt.Sprintf("[config] failed to parse globalParams: %v", err))
		return ""
	}
	if params.Version == "" {
		logger.Debug("[config] version not found in globalParams")
	}
	return params.Version
}

func fetchSDKVersion(client *http.Client, page []byte, logger logger.ContextLogger) string {
	bundleURL := parseBundleURL(page)
	if bundleURL == "" {
		logger.Debug("[config] app bundle URL not found in page")
		return ""
	}
	logger.Debug(fmt.Sprintf("[config] Found bundle: %s", bundleURL))
	bundle, err := getConfigResource(client, bundleURL, headless.DestScript)
	if err != nil {
		logger.Debug(fmt.Sprintf("[config] failed to fetch bundle: %v", err))
		return ""
	}
	for _, pattern := range sdkVersionPatterns {
		if match := pattern.FindSubmatch(bundle); match != nil {
			return string(match[1])
		}
	}
	logger.Debug("[config] goloom SDK version not found in bundle")
	return ""
}

func parseBundleURL(page []byte) string {
	match := appBundlePattern.FindSubmatch(page)
	if match == nil {
		return ""
	}
	bundleURL := string(match[1])
	if strings.HasPrefix(bundleURL, "//") {
		bundleURL = "https:" + bundleURL
	}
	return bundleURL
}

func finishConfig(config TelemostConfig, logger logger.ContextLogger) TelemostConfig {
	if config.AppVersion == "" {
		config.AppVersion = fallbackAppVersion
		logger.Debug(fmt.Sprintf("[config] page scrape missed appVersion, using pinned %s", fallbackAppVersion))
	}
	if config.SDKVersion == "" {
		config.SDKVersion = fallbackSDKVersion
		logger.Debug(fmt.Sprintf("[config] bundle scrape missed sdkVersion, using pinned %s", fallbackSDKVersion))
	}
	logger.Debug(fmt.Sprintf("[config] app=%s sdk=%s", config.AppVersion, config.SDKVersion))
	return config
}

func getConfigResource(client *http.Client, endpoint string, destination headless.RequestDest) ([]byte, error) {
	request, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header = headless.ChromeWindows.Headers(destination)
	if destination == headless.DestScript {
		request.Header.Set("Referer", "https://telemost.yandex.ru/")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(response.Body)
}
