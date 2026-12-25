// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package engineinfo 读写下载引擎在配置目录里留下的通道发现文件。
//
// 托盘主进程拉起 lgdm-engine 后，把本次会话的监听地址、握手 token 与
// 传输协议写到 <config>/engine.json（权限 0600），供同机同用户的
// `lgdm config` 子命令直接连接正在运行的引擎，实现设置修改实时生效；
// 引擎退出时删除。文件缺失、内容损坏或连接失败时，CLI 会回退到离线
// 直接读写 SQLite。
package engineinfo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// FileName 是发现文件名，固定落在 --config 目录下。
	FileName = "engine.json"
	// Version 是发现文件格式版本，后续不兼容变更时递增。
	Version = 1
)

// Info 是发现文件的内容。
type Info struct {
	Version   int    `json:"version"`
	Addr      string `json:"addr"`
	Token     string `json:"token"`
	Transport string `json:"transport"`
	PID       int    `json:"pid"`
	ConfigDir string `json:"config_dir,omitempty"`
}

// Path 返回发现文件路径；配置目录为空时返回空串。
func Path(configDir string) string {
	if configDir == "" {
		return ""
	}
	return filepath.Join(configDir, FileName)
}

// Write 原子写入发现文件，权限收紧到 0600。先写同目录临时文件再 rename，
// 避免 CLI 读到半截 JSON。
func Write(configDir string, info Info) error {
	path := Path(configDir)
	if path == "" {
		return errors.New("engineinfo: 配置目录为空")
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return fmt.Errorf("engineinfo: 创建配置目录: %w", err)
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("engineinfo: 编码: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(configDir, ".engine-*.json.tmp")
	if err != nil {
		return fmt.Errorf("engineinfo: 创建临时文件: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("engineinfo: 设置权限: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("engineinfo: 写入: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("engineinfo: 落盘: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("engineinfo: 关闭临时文件: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("engineinfo: 替换发现文件: %w", err)
	}
	committed = true
	return nil
}

// Read 读取发现文件。
func Read(configDir string) (Info, error) {
	path := Path(configDir)
	if path == "" {
		return Info{}, errors.New("engineinfo: 配置目录为空")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(data, &info); err != nil {
		return Info{}, fmt.Errorf("engineinfo: 解析发现文件: %w", err)
	}
	return info, nil
}

// RemoveIfToken 只在发现文件仍属于 token 对应的引擎会话时删除它，避免
// 旧会话收尾时误删已经由新会话写好的文件。文件不存在视为成功。
func RemoveIfToken(configDir, token string) error {
	if configDir == "" || token == "" {
		return nil
	}
	path := Path(configDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var info Info
	if err := json.Unmarshal(data, &info); err != nil {
		// 不是本模块认得的文件内容，保守地不删除。
		return nil
	}
	if info.Token != token {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
