// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// OAuthConfig 是设置页 RemoteOAuthConfig 字段的 JSON 结构（由表单序列化生成）。
// 端点可留空，届时从 issuer 的 OIDC discovery 文档补齐。
type OAuthConfig struct {
	Provider              string   `json:"provider"`
	Issuer                string   `json:"issuer"`
	ClientID              string   `json:"client_id"`
	ClientSecret          string   `json:"client_secret"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint"`
	Scopes                []string `json:"scopes"`
	UsernameClaim         string   `json:"username_claim"`
}

// ParseOAuthConfig 解析设置里的 OAuth JSON；空串表示未启用。
func ParseOAuthConfig(raw string) (*OAuthConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var cfg OAuthConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("remotehttp: OAuth 配置不是合法 JSON: %w", err)
	}
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	if cfg.Provider == "" {
		cfg.Provider = "oidc"
	}
	if cfg.Issuer == "" && (cfg.AuthorizationEndpoint == "" || cfg.TokenEndpoint == "" || cfg.UserinfoEndpoint == "") {
		return nil, errors.New("remotehttp: OAuth 需要 issuer 或完整的三个端点")
	}
	if cfg.ClientID == "" {
		return nil, errors.New("remotehttp: OAuth 缺少 client_id")
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "preferred_username"
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile"}
	}
	return &cfg, nil
}
