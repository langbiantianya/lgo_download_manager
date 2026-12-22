// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"encoding/json"
	"net/http"

	"lgo_download_manager/internal/logging"
)

// writeError 写出固定形状的错误体，与 httpx 的 {"ok":false,"error":"..."} 一致。
func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
}

// writeJSON 写出 JSON 成功响应。
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// recoverMiddleware 把 handler panic 转成 500，避免把整个监督者进程带走。
func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gw := &guardWriter{ResponseWriter: w}
		defer func() {
			if p := recover(); p != nil {
				logging.Panic("remotehttp "+r.URL.Path, p)
				if !gw.started {
					writeError(gw, http.StatusInternalServerError, "服务端内部错误")
				}
			}
		}()
		next.ServeHTTP(gw, r)
	})
}

// guardWriter 记住响应是否已开始写。
type guardWriter struct {
	http.ResponseWriter
	started bool
}

func (w *guardWriter) WriteHeader(code int) {
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *guardWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

func (w *guardWriter) Flush() {
	w.started = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *guardWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
