// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"lgo_download_manager/internal/urlkind"
)

// webdavDriver 基于 HTTP 语义实现 ProtocolDriver：使用 PROPFIND
// 探测大小与能力，使用字节区间（RFC 7233）进行分片获取。
// 当提供用户名/密码时发送 Basic Auth；如有需要后续可再加入 Digest。
//
// 下载与请求修饰逻辑全部复用内嵌的 httpBase，本类型只提供 Probe。
type webdavDriver struct {
	httpBase
}

// propfindResponse 镜像 WebDAV multistatus 响应体中我们关心的字段。
// 故意保持最小——引擎当前尚不需要完整的 RFC 4918 字段集。
type propfindResponse struct {
	XMLName   xml.Name           `xml:"multistatus"`
	Responses []propfindRespItem `xml:"response"`
}

type propfindRespItem struct {
	Href     string `xml:"href"`
	PropStat []struct {
		Prop struct {
			GetContentLength string `xml:"getcontentlength"`
			GetETag          string `xml:"getetag"`
			GetLastModified  string `xml:"getlastmodified"`
			DisplayName      string `xml:"displayname"`
			ResourceType     struct {
				Collection string `xml:"collection"`
			} `xml:"resourcetype"`
		} `xml:"prop"`
		Status string `xml:"status"`
	} `xml:"propstat"`
}

// newWebDAVDriver 是工厂入口。raw 已经是解析后的 http(s) URL
// （由工厂改写过 webdav://），因此与 httpDriver 唯一的差别
// 在于 Probe 实现。
func newWebDAVDriver(raw string, auth AuthOptions) (ProtocolDriver, error) {
	base, err := newHTTPBase("webdav", raw, auth)
	if err != nil {
		return nil, err
	}
	return &webdavDriver{httpBase: base}, nil
}

// Probe 探测 WebDAV 资源。默认使用 HTTP/1.1；服务器只接受 HTTP/2 时
// 切换到 h2 传输后重试一次。
func (d *webdavDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	caps, err := d.probeOnce(ctx)
	if err != nil && isHTTP2OnlyError(err) {
		d.enableHTTP2Fallback()
		caps, err = d.probeOnce(ctx)
	}
	return caps, err
}

// probeOnce 发起 PROPFIND Depth:0 请求并读取 getcontentlength。
func (d *webdavDriver) probeOnce(ctx context.Context) (*DriverCapabilities, error) {
	body := strings.NewReader(`<?xml version="1.0" encoding="utf-8"?>` +
		`<propfind xmlns="DAV:"><prop><getcontentlength xmlns="DAV:"/>` +
		`<getetag xmlns="DAV:"/><getlastmodified xmlns="DAV:"/>` +
		`<displayname xmlns="DAV:"/><resourcetype xmlns="DAV:"/></prop></propfind>`)
	probeCtx := ctx
	cancelProbe := func() {}
	if d.probeTimeout > 0 {
		probeCtx, cancelProbe = context.WithTimeout(ctx, d.probeTimeout)
	}
	req, err := http.NewRequestWithContext(probeCtx, "PROPFIND", d.url, body)
	if err != nil {
		cancelProbe()
		return nil, fmt.Errorf("webdav probe build: %w", err)
	}
	d.decorate(req)
	req.Header.Set("Depth", "0")
	req.Header.Set("Content-Type", "application/xml")

	resp, err := d.cli.Do(req)
	if err != nil {
		cancelProbe()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("webdav probe do: %w", err)
	}
	defer cancelProbe()
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return d.fallbackProbe(ctx)
	}

	var parsed propfindResponse
	dec := xml.NewDecoder(resp.Body)
	if err := dec.Decode(&parsed); err != nil {
		return d.fallbackProbe(ctx)
	}

	caps := &DriverCapabilities{
		SupportRange: true,
		TotalSize:    -1,
		Filename:     dispositionFilename(resp.Header.Values("Content-Disposition")),
	}
	captureValidators(caps, resp.Header)
	for _, r := range parsed.Responses {
		for _, ps := range r.PropStat {
			if ps.Status != "" && !strings.Contains(ps.Status, "200") {
				continue
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.GetContentLength), 10, 64); err == nil {
				caps.TotalSize = n
			}
			if caps.ETag == "" {
				caps.ETag = strings.TrimSpace(ps.Prop.GetETag)
			}
			if caps.LastModified == "" {
				caps.LastModified = strings.TrimSpace(ps.Prop.GetLastModified)
			}
			if caps.Filename == "" {
				caps.Filename = urlkind.SanitizeFilename(ps.Prop.DisplayName)
			}
		}
	}
	if caps.TotalSize < 0 {
		return d.fallbackProbe(ctx)
	}
	// PROPFIND 成功只证明 WebDAV 可用，并不保证底层服务器支持 Range。
	// 再发一个 1 字节 Range GET，避免 WebDAV 驱动把不支持区间的服务器
	// 当成多线程源而写坏文件。
	rangeCaps, rangeErr := d.probeWithRange(ctx)
	if rangeErr != nil {
		caps.SupportRange = false
	} else {
		caps.SupportRange = rangeCaps.SupportRange
		if rangeCaps.ETag != "" {
			caps.ETag = rangeCaps.ETag
		}
		if rangeCaps.LastModified != "" {
			caps.LastModified = rangeCaps.LastModified
		}
		if rangeCaps.ContentType != "" {
			caps.ContentType = rangeCaps.ContentType
		}
		if caps.Filename == "" {
			caps.Filename = rangeCaps.Filename
		}
	}
	d.setValidators(caps.ETag, caps.LastModified)
	return caps, nil
}

// fallbackProbe 在 PROPFIND 失败时改用 HEAD 进行探测。
func (d *webdavDriver) fallbackProbe(ctx context.Context) (*DriverCapabilities, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, d.url, nil)
	if err != nil {
		return nil, fmt.Errorf("webdav fallback head build: %w", err)
	}
	d.decorate(req)
	resp, err := d.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("webdav fallback head do: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return nil, newHTTPStatusError("webdav probe", resp)
	}
	caps := &DriverCapabilities{
		TotalSize:    parseInt64(resp.Header.Get("Content-Length")),
		SupportRange: strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes"),
		ServerInfo:   strings.Join(resp.Header["Server"], ", "),
		Filename:     dispositionFilename(resp.Header.Values("Content-Disposition")),
		ContentType:  resp.Header.Get("Content-Type"),
	}
	captureValidators(caps, resp.Header)
	d.setValidators(caps.ETag, caps.LastModified)
	return caps, nil
}
