// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package appservice

import (
	"context"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
)

func TestRemoteBuiltinManagement(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(nil, nil)
	svc.SetRemoteAuth(db)
	ctx := context.Background()

	// 首次必须设密码。
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure,
		&api.RemoteBuiltinConfig{Username: "alice"}, &api.Empty{}); err == nil {
		t.Fatal("首次配置空密码应当被拒绝")
	}
	in := &api.RemoteBuiltinConfig{
		Username: "alice", Password: "secret", Paths: []string{"/data/a", "/data/b"},
	}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure, in, &api.Empty{}); err != nil {
		t.Fatalf("配置内置用户: %v", err)
	}
	out := &api.RemoteBuiltinConfig{}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatalf("读取内置用户: %v", err)
	}
	if out.Username != "alice" || out.Password != "" || len(out.Paths) != 2 {
		t.Fatalf("读取结果不对: %+v", out)
	}

	// 密码留空：保留原密码、只改用户名与目录，不能把用户删掉重建。
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure,
		&api.RemoteBuiltinConfig{Username: "alice2", Paths: []string{"/data/c"}}, &api.Empty{}); err != nil {
		t.Fatalf("留空密码改名: %v", err)
	}
	out = &api.RemoteBuiltinConfig{}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatal(err)
	}
	if out.Username != "alice2" || len(out.Paths) != 1 || out.Paths[0] != "/data/c" {
		t.Fatalf("改名+目录覆盖失败: %+v", out)
	}
	if !remoteauth.VerifyPassword(mustHash(t, "alice2", db), "secret") {
		t.Fatal("留空密码不应修改原密码哈希的身份校验")
	}
}

// TestRemoteBuiltinDisabledState 锁定内置用户禁用状态的语义：
//   - 首次配置时请求禁用必须真的落库（旧实现只在 existing != nil 时才写，
//     首次配置的禁用请求被静默忽略）；
//   - 后续保存不回传状态时不能动已有状态；
//   - 状态真的变化时才写，且写完用户仍能读到正确状态。
func TestRemoteBuiltinDisabledState(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(nil, nil)
	svc.SetRemoteAuth(db)
	ctx := context.Background()

	// 首次配置 + 禁用：必须生效。
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure, &api.RemoteBuiltinConfig{
		Username: "alice", Password: "secret", Disabled: true,
	}, &api.Empty{}); err != nil {
		t.Fatalf("首次配置内置用户: %v", err)
	}
	out := &api.RemoteBuiltinConfig{}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatal(err)
	}
	if !out.Disabled {
		t.Fatal("首次配置时的禁用请求应落库")
	}
	u, err := db.GetBuiltinUser()
	if err != nil || u == nil || !u.Disabled {
		t.Fatalf("认证库里内置用户应为禁用状态: %v %+v", err, u)
	}

	// 状态没变时不重复写：改密码不应连带把禁用状态改回去。
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure, &api.RemoteBuiltinConfig{
		Username: "alice", Password: "secret2", Disabled: true,
	}, &api.Empty{}); err != nil {
		t.Fatalf("改密码: %v", err)
	}
	out = &api.RemoteBuiltinConfig{}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatal(err)
	}
	if !out.Disabled {
		t.Fatal("状态未变时不应被改回启用")
	}

	// 显式解除禁用：应落库。
	if err := svc.Call(ctx, api.MethodRemoteBuiltinConfigure, &api.RemoteBuiltinConfig{
		Username: "alice", Password: "secret2", Disabled: false,
	}, &api.Empty{}); err != nil {
		t.Fatalf("解除禁用: %v", err)
	}
	out = &api.RemoteBuiltinConfig{}
	if err := svc.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatal(err)
	}
	if out.Disabled {
		t.Fatal("显式请求启用后应落库")
	}
}

func TestOAuthBindingListAndDelete(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(nil, nil)
	svc.SetRemoteAuth(db)
	ctx := context.Background()

	u, err := db.ConfigureBuiltinUser("alice", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BindIdentity("oidc", "sub-1", u.ID); err != nil {
		t.Fatal(err)
	}
	list := &api.OAuthBindingList{}
	if err := svc.Call(ctx, api.MethodOAuthBindingList, &api.Empty{}, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 1 || list.Bindings[0].Username != "alice" {
		t.Fatalf("绑定列表不对: %+v", list)
	}
	if err := svc.Call(ctx, api.MethodOAuthBindingDelete,
		&api.OAuthBindingDelete{Provider: "oidc", Subject: "sub-1"}, &api.Empty{}); err != nil {
		t.Fatal(err)
	}
	list = &api.OAuthBindingList{}
	if err := svc.Call(ctx, api.MethodOAuthBindingList, &api.Empty{}, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 0 {
		t.Fatalf("解绑后仍有绑定: %+v", list)
	}
}

func mustHash(t *testing.T, username string, db *remoteauth.DB) string {
	t.Helper()
	u, err := db.GetBuiltinUser()
	if err != nil || u == nil {
		t.Fatalf("取内置用户失败: %v", err)
	}
	if u.Username != username {
		t.Fatalf("用户名 = %q, want %q", u.Username, username)
	}
	return u.PasswordHash
}
