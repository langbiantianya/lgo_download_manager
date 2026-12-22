// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

// staticHandler 托管 RemoteStaticDir 下的前端静态资源（仅 api_static 模式）。
//
//   - 静态资源不要求登录：前端登录页、JS/CSS 必须先能加载，再凭会话 token
//     调用业务 API（业务前缀由更具体的路由单独鉴权，不会被这里接管）；
//   - 只允许 GET/HEAD；
//   - 命中真实文件直接返回，不列目录（避免暴露目录结构）；
//   - 未命中且路径没有扩展名时回退到 index.html，支持 SPA 前端路由；
//   - 带扩展名但未命中返回 404，避免把缺失的脚本/样式伪装成 HTML。
func staticHandler(dir string) http.Handler {
	dirFS := os.DirFS(dir)
	fileServer := http.FileServerFS(dirFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "静态资源只支持 GET/HEAD")
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			serveStaticIndex(w, r, dirFS)
			return
		}
		info, err := fs.Stat(dirFS, name)
		switch {
		case err == nil && info.Mode().IsRegular():
			fileServer.ServeHTTP(w, r)
		case err == nil && info.IsDir():
			// 不列目录：目录只尝试其 index.html，否则按 SPA 路由回退。
			if idx, err := fs.Stat(dirFS, path.Join(name, "index.html")); err == nil && idx.Mode().IsRegular() {
				w.Header().Set("Cache-Control", "no-cache")
				fileServer.ServeHTTP(w, r)
				return
			}
			if path.Ext(name) == "" {
				serveStaticIndex(w, r, dirFS)
				return
			}
			http.NotFound(w, r)
		case path.Ext(name) == "":
			serveStaticIndex(w, r, dirFS)
		default:
			http.NotFound(w, r)
		}
	})
}

// serveStaticIndex 返回静态根目录的 index.html，并禁用缓存，保证前端更新后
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
