// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"lgo_download_manager/locales"
)

// handoffInfo 对应托盘主进程写入的 handoff.json。
// 刻意不在 UI 生产代码里 import internal/handoff：lgdm-ui 是独立子进程，
// 只应依赖契约层，不能链接主进程的 handoff 包。
type handoffInfo struct {
	App     string `json:"app"`
	API     int    `json:"api"`
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

const handoffInfoFileName = "handoff.json"

// handoffPingClient 探测本地扩展通道；短超时避免设置页被卡住。
var handoffPingClient = &http.Client{Timeout: 400 * time.Millisecond}

// readHandoffInfo 读取托盘主进程写入的 handoff.json。
func readHandoffInfo(configDir string) (handoffInfo, bool) {
	configDir = filepath.Clean(configDir)
	if configDir == "" || configDir == "." {
		return handoffInfo{}, false
	}
	data, err := os.ReadFile(filepath.Join(configDir, handoffInfoFileName))
	if err != nil {
		return handoffInfo{}, false
	}
	var info handoffInfo
	if err := json.Unmarshal(data, &info); err != nil || info.Port <= 0 {
		return handoffInfo{}, false
	}
	return info, true
}

// pingHandoff 对本地端口发起 /ping，确认记录的监听信息确实可达。
func pingHandoff(port int) bool {
	if port <= 0 {
		return false
	}
	resp, err := handoffPingClient.Get(fmt.Sprintf("http://127.0.0.1:%d/ping", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var info struct {
		App  string `json:"app"`
		Port int    `json:"port"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return false
	}
	return info.App == "lgo_download_manager" && (info.Port == 0 || info.Port == port)
}

// handoffStatusText 根据配置目录与本地探测生成扩展通道状态文案。
func handoffStatusText(configDir string) string {
	info, ok := readHandoffInfo(configDir)
	if !ok {
		return locales.SettingsHandoffStopped()
	}
	if pingHandoff(info.Port) {
		return locales.SettingsHandoffRunning(strconv.Itoa(info.Port), strconv.Itoa(info.PID))
	}
	return locales.SettingsHandoffStale(strconv.Itoa(info.Port))
}
