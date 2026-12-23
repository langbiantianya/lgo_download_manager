// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package appservice

import (
	"errors"
	"fmt"
	"strings"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
)

// 远程 HTTP 服务的管理端点。它们走的是 UI → 引擎的已鉴权本地业务通道，
// 不是对外 HTTP 口：客户端拿到的是配置快照，密码哈希永远留在引擎进程里。

func (s *Service) remoteDB() (*remoteauth.DB, error) {
	if s.remoteAuth == nil {
		return nil, errors.New("appservice: 远程认证库未初始化（仅在完整引擎中可用）")
	}
	return s.remoteAuth, nil
}

func (s *Service) remoteBuiltinGet(out *api.RemoteBuiltinConfig) error {
	db, err := s.remoteDB()
	if err != nil {
		return err
	}
	u, err := db.GetBuiltinUser()
	if err != nil {
		return err
	}
	if u == nil {
		// 尚未配置：返回空快照，设置页据此提示用户先设密码。
		out.Username = ""
		return nil
	}
	out.Username = u.Username
	out.Disabled = u.Disabled
	out.Password = "" // 绝不回传哈希，也不回传原文。
	out.Paths, err = db.GetPaths(u.ID)
	return err
}

func (s *Service) remoteBuiltinConfigure(in api.RemoteBuiltinConfig) error {
	db, err := s.remoteDB()
	if err != nil {
		return err
	}
	username := strings.TrimSpace(in.Username)
	password := in.Password
	if username == "" {
		return errors.New("appservice: 内置用户名不能为空")
	}
	existing, err := db.GetBuiltinUser()
	if err != nil {
		return err
	}
	if existing == nil && password == "" {
		return errors.New("appservice: 首次配置内置用户必须设置密码")
	}
	var u *remoteauth.User
	if password != "" {
		u, err = db.ConfigureBuiltinUser(username, password)
	} else {
		// 密码留空表示只改用户名：改名后重新读一次，免得后面拿到的
		// 还是改名前的旧对象（用户名已变、状态字段却是旧的）。
		if err = db.SetBuiltinUsername(username); err == nil {
			u, err = db.GetBuiltinUser()
		}
	}
	if err != nil {
		return fmt.Errorf("appservice: 配置内置用户: %w", err)
	}
	if u == nil {
		return errors.New("appservice: 配置内置用户后未拿到用户记录")
	}
	if err := db.SetPaths(u.ID, in.Paths); err != nil {
		return fmt.Errorf("appservice: 设置内置用户目录: %w", err)
	}
	// 禁用状态按「请求里的目标状态」对齐，不看用户是不是新建的：首次配置
	// 时用户刚建好（disabled=0），若请求要求禁用，同样要落库。只在状态
	// 真的变化时才写——SetDisabled 会顺带撤销该用户的全部会话，无谓调用
	// 会把正在用的会话踢掉。
	if u.Disabled != in.Disabled {
		if err := db.SetDisabled(u.ID, in.Disabled); err != nil {
			return fmt.Errorf("appservice: 设置内置用户状态: %w", err)
		}
	}
	return nil
}

func (s *Service) oauthBindingList(out *api.OAuthBindingList) error {
	db, err := s.remoteDB()
	if err != nil {
		return err
	}
	ids, err := db.ListIdentities()
	if err != nil {
		return err
	}
	for _, id := range ids {
		u, err := db.GetUserByID(id.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			continue // 绑定对应的用户已被删除，跳过而不是输出空用户名。
		}
		out.Bindings = append(out.Bindings, api.OAuthBinding{
			Provider: id.Provider,
			Subject:  id.Subject,
			Username: u.Username,
		})
	}
	return nil
}

func (s *Service) oauthBindingDelete(in api.OAuthBindingDelete) error {
	db, err := s.remoteDB()
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.Provider) == "" || strings.TrimSpace(in.Subject) == "" {
		return errors.New("appservice: 解绑需要 provider 与 subject")
	}
	return db.DeleteIdentity(in.Provider, in.Subject)
}
