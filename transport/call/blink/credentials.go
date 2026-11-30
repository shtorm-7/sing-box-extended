package blink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sagernet/sing-box/transport/call/common"
	"github.com/sagernet/sing/common/logger"
)

const (
	AccessTokenEntry          = "blink_access_token"
	AccessTokenExpiresAtEntry = "blink_access_token_expires_at"
	RefreshTokenEntry         = "blink_refresh_token"
	accessTokenRefreshMargin  = time.Hour
	loginPollInterval         = 5 * time.Second
	loginDefaultTTL           = 600
	loginRenewFraction        = 0.8
)

type credentials struct {
	ctx    context.Context
	path   string
	client *http.Client
	logger logger.ContextLogger
	tokens TokenPair
}

func (c *credentials) connectCall(chatID int64) (CallConnection, error) {
	return withAccessToken(c, "calls connect", func(accessToken string) (CallConnection, error) {
		return ConnectCall(c.client, accessToken, chatID)
	})
}

func (c *credentials) resolveChatID(room string) (int64, error) {
	inviteKey, isInvite := ParseInviteKey(room)
	if !isInvite {
		return ParseChatID(room)
	}
	return withAccessToken(c, "invite preview", func(accessToken string) (int64, error) {
		return FetchInviteChatID(c.client, accessToken, inviteKey)
	})
}

func (c *credentials) createChat(name string) (int64, error) {
	return withAccessToken(c, "group chat create", func(accessToken string) (int64, error) {
		accountID, err := FetchAccountID(c.client, accessToken)
		if err != nil {
			return 0, err
		}
		return CreateGroupChat(c.client, accessToken, accountID, name)
	})
}

func (c *credentials) accessToken() (string, error) {
	if c.tokens.Token != "" && (c.tokens.TokenExpiresAt == 0 || accessTokenFresh(c.tokens) || c.tokens.RefreshToken == "") {
		return c.tokens.Token, nil
	}
	if err := c.refresh(); err != nil {
		return "", err
	}
	return c.tokens.Token, nil
}

func (c *credentials) refresh() error {
	staleRefreshToken := c.tokens.RefreshToken
	if c.path != "" {
		header, err := common.LoadCookies(c.path)
		if err == nil {
			stored := parseTokens(header)
			if stored.RefreshToken != "" {
				c.tokens = stored
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			c.logger.Debug(fmt.Sprintf("blink: could not re-read credentials: %v", err))
		}
	}
	if c.tokens.RefreshToken != staleRefreshToken && accessTokenFresh(c.tokens) {
		return nil
	}
	if c.tokens.RefreshToken == "" {
		return fmt.Errorf("blink: missing %s", RefreshTokenEntry)
	}
	fresh, err := RefreshTokens(c.client, c.tokens.RefreshToken)
	if err != nil {
		return err
	}
	return c.updateTokens(fresh)
}

func (c *credentials) updateTokens(tokens TokenPair) error {
	c.tokens = tokens
	if c.path == "" {
		return nil
	}
	entries := []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}{
		{AccessTokenEntry, tokens.Token},
		{AccessTokenExpiresAtEntry, strconv.FormatInt(tokens.TokenExpiresAt, 10)},
		{RefreshTokenEntry, tokens.RefreshToken},
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(c.path), ".blink-credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), c.path)
}

func (c *credentials) login() error {
	ctx := c.ctx
	for ctx.Err() == nil {
		request, err := RequestLogin(c.client)
		if err != nil {
			return err
		}
		c.logger.Notice("call[blink]: open this link on the phone with the Blink app: ", LoginLink(request.WAT))
		lifetime := request.TTL
		if lifetime <= 0 {
			lifetime = loginDefaultTTL
		}
		renewAt := time.Now().Add(time.Duration(float64(lifetime)*loginRenewFraction) * time.Second)
		for time.Now().Before(renewAt) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(loginPollInterval):
			}
			tokens, err := PollLogin(c.client, request.WAT)
			if err == nil {
				return c.updateTokens(tokens)
			}
			if !errors.Is(err, ErrLoginPending) {
				c.logger.Debug(fmt.Sprintf("blink: login poll: %v", err))
			}
		}
		c.logger.Debug("blink: login link expired, requesting a new one")
	}
	return ctx.Err()
}

func withAccessToken[T any](credentials *credentials, operation string, request func(accessToken string) (T, error)) (T, error) {
	var empty T
	accessToken, err := credentials.accessToken()
	if err != nil {
		return empty, err
	}
	result, err := request(accessToken)
	if !IsUnauthorized(err) {
		return result, err
	}
	if credentials.tokens.RefreshToken != "" {
		credentials.logger.Debug(fmt.Sprintf("blink: %s returned 401, refreshing tokens", operation))
		if err = credentials.refresh(); err == nil {
			result, err = request(credentials.tokens.Token)
		}
	}
	if IsUnauthorized(err) && credentials.path != "" {
		if err := credentials.login(); err != nil {
			return empty, err
		}
		return request(credentials.tokens.Token)
	}
	return result, err
}

func parseTokens(header string) TokenPair {
	expiresAt, _ := strconv.ParseInt(common.CookieValue(header, AccessTokenExpiresAtEntry), 10, 64)
	return TokenPair{
		Token:          common.CookieValue(header, AccessTokenEntry),
		TokenExpiresAt: expiresAt,
		RefreshToken:   common.CookieValue(header, RefreshTokenEntry),
	}
}

func accessTokenFresh(tokens TokenPair) bool {
	expiresIn := time.Until(time.Unix(tokens.TokenExpiresAt, 0))
	return tokens.Token != "" && expiresIn > accessTokenRefreshMargin
}
