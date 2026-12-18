// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strconv"
	"sync"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// Status 是托盘工具提示与图标需要展示的任务摘要。
type Status struct {
	Downloading int
	Failed      int
	SpeedBPS    float64
}

type trayState uint8

const (
	stateIdle trayState = iota
	stateDownloading
	stateError
)

func (s Status) state() trayState {
	if s.Downloading > 0 {
		return stateDownloading
	}
	if s.Failed > 0 {
		return stateError
	}
	return stateIdle
}

// Tracker 根据引擎事件流维护任务状态摘要，供托盘主进程更新图标/提示。
type Tracker struct {
	mu       sync.Mutex
	statuses map[string]api.Status
	speedBPS float64
}

// NewTracker 创建空的托盘状态跟踪器。
func NewTracker() *Tracker {
	return &Tracker{statuses: make(map[string]api.Status)}
}

// Reset 清空所有跟踪状态（引擎会话结束/空闲释放时调用）。
func (t *Tracker) Reset() {
	t.mu.Lock()
	t.statuses = make(map[string]api.Status)
	t.speedBPS = 0
	t.mu.Unlock()
}

// SetTasks 用一次全量任务列表快照覆盖当前状态。
func (t *Tracker) SetTasks(tasks []*api.Task) Status {
	t.mu.Lock()
	t.statuses = make(map[string]api.Status, len(tasks))
	for _, tk := range tasks {
		if tk != nil && tk.ID != "" {
			t.statuses[tk.ID] = tk.Status
		}
	}
	st := t.snapshotLocked()
	t.mu.Unlock()
	return st
}

// Apply 应用一条引擎事件并返回最新状态。
func (t *Tracker) Apply(ev api.Event) Status {
	t.mu.Lock()
	if ev.Why == "speed" {
		t.speedBPS = ev.SpeedBPS
	} else if ev.Task != nil && ev.Task.ID != "" {
		if ev.Why == "deleted" {
			delete(t.statuses, ev.Task.ID)
		} else {
			t.statuses[ev.Task.ID] = ev.Task.Status
		}
	}
	st := t.snapshotLocked()
	t.mu.Unlock()
	return st
}

// Snapshot 返回当前状态摘要。
func (t *Tracker) Snapshot() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshotLocked()
}

func (t *Tracker) snapshotLocked() Status {
	st := Status{SpeedBPS: t.speedBPS}
	for _, status := range t.statuses {
		switch status {
		case api.StatusDownloading, api.StatusPending:
			st.Downloading++
		case api.StatusFailed:
			st.Failed++
		}
	}
	return st
}

// NeedsSync 报告事件是否缺少任务 ID、需要重新拉一次全量列表。
func NeedsSync(ev api.Event) bool {
	return ev.Why == "deleted" && (ev.Task == nil || ev.Task.ID == "")
}

func statusTooltip(st Status) string {
	switch st.state() {
	case stateDownloading:
		return locales.TrayTooltipDownloading(strconv.Itoa(st.Downloading), formatTraySpeed(st.SpeedBPS))
	case stateError:
		return locales.TrayTooltipFailed(strconv.Itoa(st.Failed))
	default:
		return locales.MainWindowTitle()
	}
}

// formatTraySpeed 把字节/秒格式化为自适应单位文本，与主窗口状态栏风格一致。
func formatTraySpeed(bps float64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	const (
		KB = 1 << 10
		MB = 1 << 20
		GB = 1 << 30
		TB = 1 << 40
	)
	n := bps
	switch {
	case n >= TB:
		return strconv.FormatFloat(n/TB, 'f', 2, 64) + " TB/s"
	case n >= GB:
		return strconv.FormatFloat(n/GB, 'f', 2, 64) + " GB/s"
	case n >= MB:
		return strconv.FormatFloat(n/MB, 'f', 1, 64) + " MB/s"
	case n >= KB:
		return strconv.FormatFloat(n/KB, 'f', 1, 64) + " KB/s"
	default:
		return strconv.FormatInt(int64(n), 10) + " B/s"
	}
}

// trayIconForStatus 根据状态返回带状态徽标的托盘图标。
func trayIconForStatus(st Status) []byte {
	return trayIconWithState(st.state())
}

func trayIconWithState(state trayState) []byte {
	base := trayIconForPlatform()
	if state == stateIdle {
		return base
	}
	c := color.RGBA{R: 0xe7, G: 0x4c, B: 0x3c, A: 0xff}
	if state == stateDownloading {
		c = color.RGBA{R: 0x2e, G: 0xcc, B: 0x71, A: 0xff}
	}
	if badged, err := badgePNG(base, c); err == nil {
		return badged
	}
	return base
}

// badgePNG 在图标右下角画一个带白边的状态圆点。
func badgePNG(base []byte, c color.RGBA) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(base))
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, bounds, img, bounds.Min, draw.Src)

	w, h := bounds.Dx(), bounds.Dy()
	size := w
	if h < size {
		size = h
	}
	radius := size / 4
	if radius < 2 {
		radius = 2
	}
	cx := bounds.Max.X - radius - 1
	cy := bounds.Max.Y - radius - 1
	ring := radius + 1
	white := color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	for y := cy - ring; y <= cy+ring; y++ {
		for x := cx - ring; x <= cx+ring; x++ {
			if x < bounds.Min.X || y < bounds.Min.Y || x >= bounds.Max.X || y >= bounds.Max.Y {
				continue
			}
			dx, dy := x-cx, y-cy
			d2 := dx*dx + dy*dy
			if d2 <= radius*radius {
				dst.SetRGBA(x, y, c)
			} else if d2 <= ring*ring {
				dst.SetRGBA(x, y, white)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
