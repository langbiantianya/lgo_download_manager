// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"lgo_download_manager/internal/webassets"
	"lgo_download_manager/locales"
)

// sensitiveStaticRoots 是禁止作为静态资源根目录的系统目录（含其子目录）。
//
// 目录覆盖是「免登录托管」的：把它指到 /etc 之类的地方等于开了一个匿名读
// 文件的接口。管理端配错、或远程会话改写设置，都可能造成这种后果，所以
// 在服务构造期就拒绝，而不是等到请求时才发现。
var sensitiveStaticRoots = []string{
	"/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/proc", "/root",
	"/run", "/sbin", "/sys", "/usr", "/var/lib", "/var/run", "/var/spool",
}

// staticSource 决定静态资源从哪来：
//
//   - 默认托管内嵌的前端资源（构建期打进二进制），运行期不读文件系统；
//   - 显式配置了 RemoteStaticDir 时以目录为准（自建前端/私有部署），但目录
//     必须通过安全校验，且用 os.Root 打开：软链接不能把读取带出根目录。
func staticSource(cfg Config) (fs.FS, error) {
	dir := strings.TrimSpace(cfg.StaticDir)
	if dir == "" {
		if webassets.Available() {
			return webassets.FS(), nil
		}
		return nil, errors.New("remotehttp: api_static 模式需要内嵌前端资源或配置静态资源目录")
	}
	if err := validateStaticDir(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("remotehttp: 打开静态资源目录: %w", err)
	}
	return root.FS(), nil
}

// validateStaticDir 校验目录覆盖：必须是绝对路径、存在、是目录，且不在系统
// 敏感目录之下。
func validateStaticDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("remotehttp: 静态资源目录必须是绝对路径: %s", dir)
	}
	clean := filepath.Clean(dir)
	if isSensitiveStaticPath(clean) {
		return fmt.Errorf("remotehttp: 静态资源目录不能位于系统目录之下: %s", clean)
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("remotehttp: 静态资源目录不可用: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("remotehttp: 静态资源目录不是目录: %s", clean)
	}
	return nil
}

// isSensitiveStaticPath 报告路径是否是文件系统根或位于系统敏感目录之下。
func isSensitiveStaticPath(p string) bool {
	if p == "/" || p == "." {
		return true
	}
	for _, root := range sensitiveStaticRoots {
		if p == root || strings.HasPrefix(p, root+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// isHiddenName 报告路径片段是否以 "." 开头（隐藏文件/目录）。
//
// 隐藏文件通常正是敏感内容所在（.ssh、.config、.aws、.gnupg），目录覆盖
// 一律不托管它们，即便根目录本身是管理员自己选的普通目录。
func isHiddenName(name string) bool {
	base := path.Base(name)
	return base != "." && base != ".." && strings.HasPrefix(base, ".")
}

// staticHandler 托管前端静态资源（仅 api_static 模式）。
//
//   - 静态资源不要求登录：前端登录页、JS/CSS 必须先能加载，再凭会话 token
//     调用业务 API（业务前缀由更具体的路由单独鉴权，不会被这里接管）；
//   - 只允许 GET/HEAD；
//   - 命中真实文件直接返回，不列目录（避免暴露目录结构）；
//   - /locales/<lang>.json 在静态目录未提供时回退到共享的 locales/ 内嵌语言包，
//     Web 与桌面端共用同一份语言源文件；
//   - 未命中且路径没有扩展名时回退到 index.html，支持 SPA 前端路由；
//   - 带扩展名但未命中返回 404，避免把缺失的脚本/样式伪装成 HTML；
//   - 隐藏文件（. 开头）一律 404。
func staticHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "静态资源只支持 GET/HEAD")
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			serveStaticIndex(w, r, fsys)
			return
		}
		if isHiddenName(name) {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(fsys, name)
		switch {
		case err == nil && info.Mode().IsRegular():
			serveStaticFile(w, r, fileServer)
		case err == nil && info.IsDir():
			// 不列目录：目录只尝试其 index.html，否则按 SPA 路由回退。
			if idx, err := fs.Stat(fsys, path.Join(name, "index.html")); err == nil && idx.Mode().IsRegular() {
				serveStaticFile(w, r, fileServer)
				return
			}
			if path.Ext(name) == "" {
				serveStaticIndex(w, r, fsys)
				return
			}
			http.NotFound(w, r)
		default:
			if serveSharedLocale(w, r, name) {
				return
			}
			if path.Ext(name) == "" {
				serveStaticIndex(w, r, fsys)
				return
			}
			http.NotFound(w, r)
		}
	})
}

// serveSharedLocale 在静态目录没有对应文件时，从内嵌的共享语言包返回
// /locales/<lang>.json。只接受 locales/ 下一层的 .json 文件名。
func serveSharedLocale(w http.ResponseWriter, r *http.Request, name string) bool {
	const prefix = "locales/"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	rest := strings.TrimPrefix(name, prefix)
	if rest == "" || strings.Contains(rest, "/") || path.Ext(rest) != ".json" {
		return false
	}
	data, err := fs.ReadFile(locales.Files(), rest)
	if err != nil {
		return false
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, rest, time.Time{}, bytes.NewReader(data))
	return true
}

// serveStaticFile 吐出一个静态资源，并要求浏览器每次都回源校验。
//
// 前端资源是随二进制一起分发的：二进制升级后前端也跟着换新。但不给
// Cache-Control 时浏览器会按「启发式缓存」自行推一个过期时间直接用旧
// 副本（Go 的 FileServer 只给 Last-Modified），于是升级完还是旧界面，
// 而且极难排查。no-cache 不是「不缓存」而是「可以缓存，但每次回源
// 校验」：内容没变就回 304，代价只是一次条件请求。
func serveStaticFile(w http.ResponseWriter, r *http.Request, fileServer http.Handler) {
	w.Header().Set("Cache-Control", "no-cache")
	fileServer.ServeHTTP(w, r)
}

// serveStaticIndex 返回根目录的 index.html，并禁用缓存，保证前端更新后
// 浏览器尽快拿到新入口。
func serveStaticIndex(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	data, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
