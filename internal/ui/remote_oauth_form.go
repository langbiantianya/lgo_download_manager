// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"errors"
	"strings"
)

// UI 边界约定（见 boundary_test.go）：ui 包不能直接 import remotehttp，
// 这里用同名字段的结构体读写 Settings.RemoteOAuthConfig，序列化字段与
// remotehttp.OAuthConfig 保持一致。
var (
	errOAuthClientIDRequired = errors.New("oauth client_id required")
	errOAuthIssuerRequired   = errors.New("oauth issuer or endpoints required")
)

type oauthFormValues struct {
	Enabled          bool
	Provider         string
	Issuer           string
	ClientID         string
	ClientSecret     string
	Scopes           string
	UsernameClaim    string
	AuthEndpoint     string
	TokenEndpoint    string
	UserinfoEndpoint string
}

type oauthConfigJSON struct {
	Provider              string   `json:"provider"`
	Issuer                string   `json:"issuer,omitempty"`
	ClientID              string   `json:"client_id"`
	ClientSecret          string   `json:"client_secret,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint,omitempty"`
	Scopes                []string `json:"scopes"`
	UsernameClaim         string   `json:"username_claim"`
}

// parseOAuthForm 把持久化的 JSON 拆成表单字段；空串表示未启用 OAuth。
func parseOAuthForm(raw string) oauthFormValues {
	v := oauthFormValues{
		Enabled:       strings.TrimSpace(raw) != "",
		Provider:      "oidc",
		Scopes:        "openid profile",
		UsernameClaim: "preferred_username",
	}
	if strings.TrimSpace(raw) == "" {
		return v
	}
	var j oauthConfigJSON
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return v
	}
	if s := strings.TrimSpace(j.Provider); s != "" {
		v.Provider = s
	}
	v.Issuer = j.Issuer
	v.ClientID = j.ClientID
	v.ClientSecret = j.ClientSecret
	if len(j.Scopes) > 0 {
		v.Scopes = strings.Join(j.Scopes, " ")
	}
	if s := strings.TrimSpace(j.UsernameClaim); s != "" {
		v.UsernameClaim = s
	}
	v.AuthEndpoint = j.AuthorizationEndpoint
	v.TokenEndpoint = j.TokenEndpoint
	v.UserinfoEndpoint = j.UserinfoEndpoint
	return v
}

// buildOAuthConfigJSON 把表单字段序列化为稳定结构的 JSON。
// 固定字段顺序保证「没改 OAuth 直接点保存」产出的字符串与之前一致，
// 不会因 JSON 文本变化触发远程监听器无谓的热重启。
func buildOAuthConfigJSON(v oauthFormValues) (string, error) {
	if !v.Enabled {
		return "", nil
	}
	provider := strings.TrimSpace(v.Provider)
	if provider == "" {
		provider = "oidc"
	}
	issuer := strings.TrimSpace(v.Issuer)
	clientID := strings.TrimSpace(v.ClientID)
	authEP := strings.TrimSpace(v.AuthEndpoint)
	tokenEP := strings.TrimSpace(v.TokenEndpoint)
	userinfoEP := strings.TrimSpace(v.UserinfoEndpoint)
	if clientID == "" {
		return "", errOAuthClientIDRequired
	}
	if issuer == "" && (authEP == "" || tokenEP == "" || userinfoEP == "") {
		return "", errOAuthIssuerRequired
	}
	scopes := strings.FieldsFunc(v.Scopes, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile"}
	}
	usernameClaim := strings.TrimSpace(v.UsernameClaim)
	if usernameClaim == "" {
		usernameClaim = "preferred_username"
	}
	out, err := json.Marshal(oauthConfigJSON{
		Provider:              provider,
		Issuer:                issuer,
		ClientID:              clientID,
		ClientSecret:          v.ClientSecret,
		AuthorizationEndpoint: authEP,
		TokenEndpoint:         tokenEP,
		UserinfoEndpoint:      userinfoEP,
		Scopes:                scopes,
		UsernameClaim:         usernameClaim,
	})
	if err != nil {
		return "", err
	}
	return string(out), nil
}
