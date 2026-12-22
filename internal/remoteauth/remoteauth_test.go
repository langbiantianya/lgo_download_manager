// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	a, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestHashPassword(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(h, "correct horse battery staple") {
		t.Fatal("正确密码校验失败")
	}
	if VerifyPassword(h, "wrong") {
		t.Fatal("错误密码不应通过")
	}
	// 同一种子密码两次哈希必须不同（随机盐）。
	h2, _ := HashPassword("correct horse battery staple")
	if h == h2 {
		t.Fatal("两次哈希相同，盐未随机")
	}
	if VerifyPassword("not-a-valid-hash", "x") {
		t.Fatal("非法哈希应返回 false 而不是通过")
	}
}

func TestSingleBuiltinUser(t *testing.T) {
	a := newTestDB(t)
	first, err := a.ConfigureBuiltinUser("alice", "pw1")
	if err != nil {
		t.Fatal(err)
	}
	if first.Kind != UserBuiltin {
		t.Fatalf("内置用户类型 = %q, want builtin", first.Kind)
	}

	// 再次配置只覆盖，不产生第二个 builtin 行。
	updated, err := a.ConfigureBuiltinUser("bob", "pw2")
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != first.ID {
		t.Fatal("重复配置内置用户应复用同一 ID")
	}
	users, err := a.ListUsers()
	if err != nil || len(users) != 1 {
		t.Fatalf("内置用户应唯一, ListUsers = %d, err=%v", len(users), err)
	}
	if users[0].Username != "bob" {
		t.Fatalf("用户名未更新: %q", users[0].Username)
	}
	got, err := a.GetBuiltinUser()
	if err != nil || got == nil || got.ID != first.ID {
		t.Fatalf("GetBuiltinUser 失败: %v %+v", err, got)
	}
	if !VerifyPassword(got.PasswordHash, "pw2") || VerifyPassword(got.PasswordHash, "pw1") {
		t.Fatal("覆盖配置后密码未更新")
	}

	// 系统用户绑定记录可多条，与唯一内置用户共存。
	sys1, err := a.CreateSystemUser("root")
	if err != nil {
		t.Fatal(err)
	}
	sys2, err := a.CreateSystemUser("www-data")
	if err != nil {
		t.Fatal(err)
	}
	if sys1.Kind != UserSystem || sys2.Kind != UserSystem {
		t.Fatal("系统用户类型错误")
	}
	users, _ = a.ListUsers()
	if len(users) != 3 {
		t.Fatalf("1 内置 + 2 系统应共 3 条, got %d", len(users))
	}

	// 按用户名查询走 argon2id 校验；改密后旧密码失效。
	got, err = a.GetUserByUsername("bob")
	if err != nil || got == nil || got.ID != first.ID {
		t.Fatalf("按用户名查询失败: %v %+v", err, got)
	}
	if err := a.SetPassword(first.ID, "newpw"); err != nil {
		t.Fatal(err)
	}
	got, _ = a.GetUserByID(first.ID)
	if VerifyPassword(got.PasswordHash, "pw2") || !VerifyPassword(got.PasswordHash, "newpw") {
		t.Fatal("改密后旧密码仍通过或新密码不通过")
	}
}

func TestSessionLifecycle(t *testing.T) {
	a := newTestDB(t)
	u, _ := a.ConfigureBuiltinUser("alice", "pw")
	token, err := a.IssueSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 库中不应存明文 token。
	var stored string
	_ = a.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored)
	if stored == token || stored == "" {
		t.Fatal("会话不应存明文 token")
	}

	got, err := a.ResolveSession(token)
	if err != nil || got == nil || got.ID != u.ID {
		t.Fatalf("ResolveSession 失败: %v %+v", err, got)
	}

	if err := a.RevokeSession(token); err != nil {
		t.Fatal(err)
	}
	got, err = a.ResolveSession(token)
	if err != nil || got != nil {
		t.Fatalf("登出后会话应失效: %v %+v", err, got)
	}
}

func TestSessionExpiryAndSliding(t *testing.T) {
	a := newTestDB(t)
	u, _ := a.ConfigureBuiltinUser("alice", "pw")
	token, _ := a.IssueSession(u.ID)

	// 把过期时间改到「即将过期」（剩余 < 滑动窗口），解析时应自动续期。
	soon := time.Now().UTC().Add(time.Minute)
	_, err := a.db.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, soon, hashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResolveSession(token); err != nil {
		t.Fatal(err)
	}
	var expires time.Time
	_ = a.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash=?`, hashToken(token)).Scan(&expires)
	if expires.Sub(time.Now().UTC()) < SessionSliding {
		t.Fatal("滑动续期未生效")
	}

	// 改成已过期，解析应返回 nil 并清理。
	past := time.Now().UTC().Add(-time.Minute)
	_, _ = a.db.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, past, hashToken(token))
	got, err := a.ResolveSession(token)
	if err != nil || got != nil {
		t.Fatalf("过期会话应失效: %v %+v", err, got)
	}
}

func TestOAuthBindAndPaths(t *testing.T) {
	a := newTestDB(t)
	u, _ := a.ConfigureBuiltinUser("alice", "pw")

	if found, err := a.FindIdentityBySubject("github", "s-1"); err != nil || found != nil {
		t.Fatalf("未绑定时应返回 nil: %v %+v", err, found)
	}
	if err := a.BindIdentity("github", "s-1", u.ID); err != nil {
		t.Fatal(err)
	}
	found, err := a.FindIdentityBySubject("github", "s-1")
	if err != nil || found == nil || found.ID != u.ID {
		t.Fatalf("绑定后查询失败: %v %+v", err, found)
	}

	if err := a.SetPaths(u.ID, []string{"/data/a", "/data/b", "/data/a"}); err != nil {
		t.Fatal(err)
	}
	paths, _ := a.GetPaths(u.ID)
	if len(paths) != 2 {
		t.Fatalf("路径去重后应为 2, got %v", paths)
	}
	if err := a.AddPaths(u.ID, []string{"/data/c", "/data/a"}); err != nil {
		t.Fatal(err)
	}
	paths, _ = a.GetPaths(u.ID)
	if len(paths) != 3 {
		t.Fatalf("追加去重后应为 3, got %v", paths)
	}
	if err := a.DeleteIdentity("github", "s-1"); err != nil {
		t.Fatal(err)
	}
	found, _ = a.FindIdentityBySubject("github", "s-1")
	if found != nil {
		t.Fatal("解绑后不应再查到")
	}
}

func TestLoginLimiter(t *testing.T) {
	l := NewLoginLimiter()
	for i := 0; i < loginMaxFailures; i++ {
		if ok, _ := l.Allow("1.2.3.4", "user"); !ok {
			t.Fatalf("第 %d 次尝试不应被封禁", i+1)
		}
		l.Fail("1.2.3.4", "user")
	}
	if ok, _ := l.Allow("1.2.3.4", "user"); ok {
		t.Fatal("超过失败阈值后应被临时封禁")
	}
	l.Clear("1.2.3.4", "user")
	if ok, _ := l.Allow("1.2.3.4", "user"); !ok {
		t.Fatal("登录成功后应清除失败记录")
	}
}

func TestLoginLimiterIPDimension(t *testing.T) {
	l := NewLoginLimiter()
	// 每个用户名只失败 2 次（低于单账号阈值），但同一 IP 累计超过 IP 阈值。
	for i := 0; i < loginIPMaxFailures/2+1; i++ {
		user := fmt.Sprintf("user-%d", i)
		l.Fail("5.6.7.8", user)
		l.Fail("5.6.7.8", user)
	}
	if ok, _ := l.Allow("5.6.7.8", "brand-new-user"); ok {
		t.Fatal("轮换用户名不应绕过 IP 维度封禁")
	}
	if ok, _ := l.Allow("9.9.9.9", "brand-new-user"); !ok {
		t.Fatal("不同 IP 不应被连带封禁")
	}
}

func TestConfigureBuiltinUserRejectsEmptyPassword(t *testing.T) {
	a := newTestDB(t)
	if _, err := a.ConfigureBuiltinUser("alice", ""); err == nil {
		t.Fatal("空密码应被拒绝")
	}
	if _, err := a.ConfigureBuiltinUser("alice", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPassword("whatever", ""); err == nil {
		t.Fatal("SetPassword 空密码应被拒绝")
	}
}

func TestPasswordChangeRevokesSessions(t *testing.T) {
	a := newTestDB(t)
	u, _ := a.ConfigureBuiltinUser("alice", "pw1")
	token, _ := a.IssueSession(u.ID)
	if got, _ := a.ResolveSession(token); got == nil {
		t.Fatal("签发后应能解析会话")
	}

	// 覆盖配置但密码不变：会话必须保留（设置页每次保存都会走这里）。
	if _, err := a.ConfigureBuiltinUser("alice", "pw1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.ResolveSession(token); got == nil {
		t.Fatal("密码未变时不应踢掉会话")
	}

	// 密码真的变了：旧会话立即失效。
	if _, err := a.ConfigureBuiltinUser("alice", "pw2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.ResolveSession(token); got != nil {
		t.Fatal("改密后旧会话应失效")
	}
}

func TestCreateSystemUserIdempotent(t *testing.T) {
	a := newTestDB(t)
	u1, err := a.CreateSystemUser("root")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := a.CreateSystemUser("root")
	if err != nil {
		t.Fatal(err)
	}
	if u1.ID != u2.ID {
		t.Fatal("重复登记同一系统账号应复用绑定行")
	}
	users, _ := a.ListUsers()
	if len(users) != 1 {
		t.Fatalf("重复登记不应产生多行, got %d", len(users))
	}
}
