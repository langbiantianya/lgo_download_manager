// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package ui 为下载管理器提供基于 mygo 的原生图形界面。
//
// 界面跑在独立的 UI 子进程里（cmd/lgdm-ui），通过 rpc.Client 连回托盘
// 主进程。mygo 是保留式 + 信号驱动的模型：视图函数只在窗口显示时运行一次，
// 之后所有变化都写 ui.Signal，由框架自己重绘受影响的元素。所以这里没有
// 后台 goroutine 直接写信号，由 mygo 在主线程重绘。
package ui

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/diskstat"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/locales"
)

// diskRefreshInterval 是状态栏磁盘空间信息的刷新间隔。磁盘占用会因为
// 其它进程的写入而变化，只在启动时算一次会长期显示过期数据。
const diskRefreshInterval = 30 * time.Second

// searchDebounceDelay 是搜索框的输入合并窗口。每敲一个字符就换一次
// 过滤条件等于每敲一个字符发一次 List 往返，等用户停下来再查即可。
const searchDebounceDelay = 200 * time.Millisecond

// MainWindow 保存主窗口的全部状态。
//
// 它不持有控件：控件由 view() 在窗口显示时创建一次，之后的变化都通过
// 下面这些信号表达。
type MainWindow struct {
	svc rpc.Client
	win *mygo.Window

	// filter 是当前状态筛选（all/downloading/seeding/paused/completed/failed/filelost），
	// 与侧边栏的选中 ID 直接对应，不再需要「标签↔筛选值」的映射。
	filter *ui.Signal[string]
	// searchDraft 是搜索框正在编辑的文本；searchApplied 是去抖之后真正
	// 生效的搜索词（列表只跟随后者）。
	searchDraft   *ui.Signal[string]
	searchApplied *ui.Signal[string]
	searchInput   ui.Element
	// settingsPage 为 true 时显示设置页而不是主视图。
	settingsPage *ui.Signal[bool]
	// settingsRevision 递增时重建设置页表单，刷新未绑定的控件初值与文案。
	settingsRevision *ui.Signal[uint64]

	taskList *taskList

	// 状态栏
	diskLabel *ui.Signal[string]
	diskPct   *ui.Signal[float64]

	// 状态栏的全局上下行速度。downBPS/upBPS 保存最近一次 speed 事件的
	// 数值（字节/秒），切语言时按它们重写两个信号。
	speedDown *ui.Signal[string]
	speedUp   *ui.Signal[string]
	downBPS   float64
	upBPS     float64

	// 状态栏最左侧的全局累计流量：所有任务已下载/已上传的总量。
	// totalDownBytes/totalUpBytes 保存最近一次 speed 事件带来的字节数，
	// 切语言时按它们重写两个信号。
	totalDown      *ui.Signal[string]
	totalUp        *ui.Signal[string]
	totalDownBytes int64
	totalUpBytes   int64

	// 队列与任务统计：taskStatuses 跟踪所有任务的最新状态（来自初始
	// 全量列表与事件流），queueStats 显示在工具栏，taskStats 显示在状态栏。
	taskStatuses  map[string]api.Status
	taskGroups    map[string]string
	groupList     *ui.Signal[[]string]
	sidebarCounts map[string]*ui.Signal[string]
	queueStats    *ui.Signal[string]
	taskStats     *ui.Signal[string]

	// suppressPersist 用于在重建设置页期间屏蔽其内控件的写回。
	// 重建（切语言时）会重新写入一次信号，若不挡住就会把刚切完的语言
	// 再写回一次，业务侧 dispatch → SetLanguage → 语言控制消息 →
	// applyLanguage 形成无限循环。
	suppressPersist bool

	unsub  func()
	events *uiEventPump

	// searchDebounce 合并搜索框的连续输入；窗口关闭时停掉待触发的查询。
	searchDebounce *debouncer

	// diskTicker 周期性刷新状态栏的磁盘空间；关闭 diskDone 即退出该循环。
	diskTicker *time.Ticker
	diskDone   chan struct{}

	// clipboardOff 是剪贴板监视的取消函数（未开启时为 nil）；
	// clipboardLast 记录最近一次处理过的剪贴板文本，避免重复弹窗。
	clipboardOff  func()
	clipboardLast string

	// quitting 置位后 OnClose 放行默认关闭流程，避免主动退出时被主窗口
	// 的关闭拦截再次 PreventDefault 而取消 mygo 的 App.Quit()。
	quitting atomic.Bool
}

// NewMainWindow 建立主窗口的状态。
//
// 它不创建任何元素——mygo 的元素必须在视图函数里创建。窗口本体由
// child.go 创建，再交给 attach()。
func NewMainWindow(svc rpc.Client) *MainWindow {
	GlobalSettings = svc.Settings()
	setGlobalSvc(svc)
	m := &MainWindow{
		svc:              svc,
		filter:           ui.NewSignal("all"),
		searchDraft:      ui.NewSignal(""),
		searchApplied:    ui.NewSignal(""),
		settingsPage:     ui.NewSignal(false),
		settingsRevision: ui.NewSignal(uint64(0)),
		diskLabel:        ui.NewSignal(locales.MainStatusDiskDetecting()),
		diskPct:          ui.NewSignal(0.0),
		speedDown:        ui.NewSignal(""),
		speedUp:          ui.NewSignal(""),
		totalDown:        ui.NewSignal(locales.MainStatusTotalDownFormat(formatBytes(0))),
		totalUp:          ui.NewSignal(locales.MainStatusTotalUpFormat(formatBytes(0))),
		taskStatuses:     make(map[string]api.Status),
		taskGroups:       make(map[string]string),
		groupList:        ui.NewSignalFunc([]string(nil), slices.Equal),
		sidebarCounts:    make(map[string]*ui.Signal[string], len(sidebarFilters)),
		queueStats:       ui.NewSignal(""),
		taskStats:        ui.NewSignal(""),
		searchDebounce: &debouncer{
			delay: searchDebounceDelay,
		},
	}
	m.taskList = newTaskList(svc, m.filter)
	m.taskList.onSortChange = func(sort api.TaskSort) {
		snap := GlobalSettings
		snap.TaskSort = sort
		go func() {
			if err := svc.SaveSettings(snap); err != nil {
				logging.Printf("ui: persist task sort: %v", err)
			}
		}()
	}
	m.applyLanguage()
	// 会起 goroutine 的活（事件订阅、磁盘探测、列表取数）全部留到 attach：
	// 那时窗口已存在，后台回调才能安全地把信号写入投递回主线程。
	return m
}

// quitUIApp 请求 mygo 事件循环退出。抽成变量便于无头测试替换。
var quitUIApp = func() {
	if mygo.App.IsReady() {
		mygo.App.Quit()
	}
}

// proceedClose 执行真正的关闭动作：轻量模式退出 UI 子进程，否则隐藏窗口。
func (m *MainWindow) proceedClose(win *mygo.Window) {
	if GlobalSettings.LightMode {
		// LightMode（默认）：整个 UI 子进程退出，内存由操作系统彻底
		// 回收；托盘与引擎不受影响，可随时重新拉起 UI。
		m.quitting.Store(true)
		go func() {
			m.Close()
			quitUIApp()
		}()
		return
	}
	// 需要「关闭即隐藏、由托盘恢复」时隐藏窗口。
	if win != nil {
		win.Hide()
	}
}

// handleWindowClose 处理主窗口的关闭请求：正常点击关闭时拦截并确认，
// 主动退出（已置位 quitting）时放行，让 mygo 完成窗口销毁与事件循环退出。
func (m *MainWindow) handleWindowClose(e *mygo.CloseEvent, win *mygo.Window) {
	if e == nil || m.quitting.Load() {
		return
	}
	e.PreventDefault()
	confirmExitBeforeClose(win, m.svc,
		func(n int) string { return locales.ExitConfirmWindowMessage(strconv.Itoa(n)) },
		locales.ExitConfirmCloseBtn(),
		func() { m.proceedClose(win) })
}

// activeTaskCount 统计正在下载或等待中的任务数。
func activeTaskCount(svc rpc.Client) (int, error) {
	if svc == nil {
		return 0, nil
	}
	total := 0
	for _, filter := range []api.StatusFilter{api.FilterDownloading, api.FilterPending} {
		tasks, err := svc.List(filter, api.SortCreatedDesc)
		if err != nil {
			return 0, err
		}
		for _, tk := range tasks {
			if tk == nil {
				continue
			}
			if tk.Status == api.StatusDownloading || tk.Status == api.StatusPending {
				total++
			}
		}
	}
	return total, nil
}

// confirmExitBeforeClose 在关闭主窗口前检查活动下载：有任务时弹确认框，
// 用户取消则什么也不做；确认后才切回主线程执行 onProceed。
func confirmExitBeforeClose(parent *mygo.Window, svc rpc.Client, message func(int) string, confirmText string, onProceed func()) {
	if svc == nil || !GlobalSettings.ConfirmBeforeExit {
		onProceed()
		return
	}
	go func() {
		count, err := activeTaskCount(svc)
		if err != nil {
			logging.Printf("ui: count active tasks before close: %v", err)
		}
		if count == 0 {
			postMain(onProceed)
			return
		}
		showExitConfirmDialog(parent, locales.ExitConfirmTitle(), message(count), confirmText, func(dontAsk bool) {
			if dontAsk {
				GlobalSettings.ConfirmBeforeExit = false
				snap := GlobalSettings
				go func() {
					if err := svc.SaveSettings(snap); err != nil {
						logging.Printf("ui: persist confirm-before-exit: %v", err)
					}
				}()
			}
			onProceed()
		})
	}()
}

// post 把这个 MainWindow 的信号写入排到主线程上。
//
// 主窗口还没建好时退回 postMain(有窗口就投递,没有就就地执行),这样无头
// 测试里行为不变,而真实运行时后台 goroutine 一律切回主线程再写信号。
func (m *MainWindow) post(fn func()) {
	if m.win != nil {
		m.win.Update(fn)
		return
	}
	postMain(fn)
}

// attach 把已创建好的窗口交给 MainWindow：登记全局引用、接上关闭行为。
func (m *MainWindow) attach(win *mygo.Window) {
	m.win = win
	setGlobalWindow(win)
	// 从这里开始才能起后台任务:它们回来时经 win.Update 切回主线程写信号。
	// 顺序很重要——窗口引用必须在这些 goroutine 启动之前就绪。
	m.taskList.refresh()
	m.subscribe()
	m.loadTaskStats()
	m.refreshDiskSpace()
	m.startDiskTicker()
	m.syncClipboardWatch()
	win.OnFileDrop(func(e *mygo.FileDropEvent) {
		if e == nil || len(e.Paths) == 0 {
			return
		}
		paths := append([]string(nil), e.Paths...)
		handleDroppedPaths(paths, func(torrents []string) {
			m.post(func() {
				m.ShowFromTray()
				showAddTaskDialogWithPreset(win, m.svc, addTaskPreset{URL: strings.Join(torrents, "\n")})
			})
		}, func() {
			showError(win, errors.New(locales.DropTorrentOnly()))
		})
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		m.handleWindowClose(e, win)
	})
}

// view 是主窗口的根视图：工具栏 + 侧边栏/列表 + 状态栏。
// 窗口里只有两个互斥的整窗页面:主视图与设置页。
//
// 必须整窗切换,不能只替换中间那块:迁移前的 Fyne 版是
// win.SetContent(设置页) 直接换掉整个内容,工具栏与状态栏随之消失;改成
// 「工具栏固定 + 下面换内容」之后,设置页上方还浮着新建/暂停/恢复/设置
// 一排按钮,而且仍然可点——点了会真的去暂停全部任务。
func (m *MainWindow) view() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill))).Children(func() {
		ui.Show(func() bool { return m.settingsPage.Get() }, func() {
			m.viewSettings()
		}, func() {
			m.viewMain()
		})
	})
}

// viewMain 渲染主视图:工具栏 + 侧边栏/任务列表 + 状态栏。
func (m *MainWindow) viewMain() {
	ui.Shortcut(ui.Cmd, ui.KeyN, func() {
		showAddTaskDialog(m.win, m.svc)
	})
	ui.Shortcut(ui.Cmd, ui.KeyV, func() {
		m.pasteClipboardToAddTask()
	})
	ui.Shortcut(ui.Cmd, ui.KeyC, func() {
		m.copySelectedLinks()
	})
	ui.Shortcut(ui.Cmd, ui.KeyA, func() {
		m.taskList.selectAllVisible()
	})
	ui.Shortcut(ui.Cmd, ui.KeyF, func() {
		m.searchInput.Focus()
	})
	ui.Shortcut(0, ui.KeyDelete, func() {
		m.confirmDeleteSelected()
	})
	ui.Shortcut(0, ui.KeySpace, func() {
		go m.toggleSelectedTasks()
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		m.handleEscape()
	})
	m.viewToolbar()
	m.viewSelectionBar()
	ui.Row().Style(s.Of(s.Grow(1), s.Width(s.Fill))).Children(func() {
		m.viewSidebar()
		ui.Column().Style(s.Of(s.Grow(1), s.Height(s.Fill))).Children(func() {
			m.taskList.view()
		})
	})
	// 状态栏：最左侧是全局累计流量（下载总量/上传总量），接着是全局
	// 上下行速度，右侧磁盘空间文案 + 占用条
	ui.Divider()
	ui.Row().Style(s.Of(s.Gap(12), s.Padding(s.Pad(4, 12)), s.Align(s.Center))).Children(func() {
		ui.Text(func() string { return m.totalDown.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		ui.Text(func() string { return m.totalUp.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		ui.Text(func() string { return m.speedDown.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		ui.Text(func() string { return m.speedUp.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		if m.taskStats != nil {
			ui.Text(func() string { return m.taskStats.Get() }).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		}
		ui.Spacer()
		ui.Text(func() string { return m.diskLabel.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		ui.ProgressBar(func() float64 { return m.diskPct.Get() }).
			Style(s.Of(s.Width(200), s.Height(4)))
	})
}

// viewToolbar 渲染顶部工具栏:新建 / 添加 Torrent / 暂停全部 / 恢复全部 / 搜索 / 设置。
//
// 它只属于主视图:设置页有自己的标题栏(返回图标 + 标题),不叠工具栏。
func (m *MainWindow) viewToolbar() {
	ui.Toolbar(func() {
		iconButton(iconPlus, locales.MainToolbarNew(), locales.MainToolbarNew(), func() {
			showAddTaskDialog(m.win, m.svc)
		})
		iconButton(iconFile, locales.MainToolbarAddTorrent(), locales.MainToolbarAddTorrent(), func() {
			m.pickTorrentTasks()
		})
		iconButton(iconPause, locales.MainToolbarPauseAll(), locales.MainToolbarPauseAll(), func() {
			q := m.bulkQuery()
			go m.pauseAllTasksFor(q)
		})
		iconButton(iconPlay, locales.MainToolbarResumeAll(), locales.MainToolbarResumeAll(), func() {
			q := m.bulkQuery()
			go m.resumeAllTasksFor(q)
		})
		iconButton(iconReplay, locales.MainToolbarRetryFailed(), locales.MainToolbarRetryFailed(), func() {
			q := m.bulkQuery()
			go m.retryFailedTasksFor(q)
		})
		ui.Button("").Label(locales.MainToolbarCleanup()).Tooltip(locales.MainToolbarCleanup()).
			Menu(func(menu *ui.Menu) {
				menu.Item(locales.MainToolbarClearCompleted()).OnClick(func() {
					m.confirmClearStatus(api.FilterCompleted,
						locales.MainToolbarClearCompleted(), locales.MainClearCompletedConfirm())
				})
				menu.Item(locales.MainToolbarClearFailed()).OnClick(func() {
					m.confirmClearStatus(api.FilterFailed,
						locales.MainToolbarClearFailed(), locales.MainClearFailedConfirm())
				})
			}).
			Children(func() {
				ui.Icon(iconTrash).Style(s.Width(16), s.Height(16))
			})
		ui.Spacer()
		if m.queueStats != nil {
			ui.Text(func() string { return m.queueStats.Get() }).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		}
		ui.TextInput(m.searchDraft).
			Placeholder(locales.MainToolbarSearchPlaceholder()).
			OnChange(func() {
				// OnChange 不带参数：草稿已经在 m.searchDraft 里了。
				m.scheduleSearchApply()
			}).
			OnSubmit(func() {
				if m.searchDebounce != nil {
					m.searchDebounce.Cancel()
				}
				m.applySearchNow()
			}).
			Style(s.Width(260)).
			Ref(&m.searchInput)
		ui.Show(func() bool {
			return m.taskList != nil && m.taskList.showSearchCount.Get()
		}, func() {
			ui.Text(func() string { return m.taskList.searchCount.Get() }).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		})
		ui.Show(func() bool { return m.searchDraft.Get() != "" }, func() {
			iconButton(iconClose, locales.MainToolbarClearSearch(), locales.MainToolbarClearSearch(), func() {
				m.clearSearch()
			})
		})
		iconButton(iconSettings, locales.MainToolbarSettings(), locales.MainToolbarSettings(), func() {
			m.settingsPage.Set(true)
		})
	}).Label(locales.MainWindowTitle()).Style(s.Width(s.Fill))
}

// viewSelectionBar 在存在选中任务时显示批量操作条。
func (m *MainWindow) viewSelectionBar() {
	ui.Show(func() bool {
		return m.taskList != nil && m.taskList.selected != nil && m.taskList.selected.Len() > 0
	}, func() {
		ui.Row().Style(s.Of(s.Gap(8), s.Padding(s.Pad(6, 12)), s.Align(s.Center))).Children(func() {
			ui.Text(func() string {
				return locales.MainSelectionCount(strconv.Itoa(m.taskList.selected.Len()))
			}).Style(s.FontWeight(s.Bold))
			ui.Button(locales.TaskRowActionPause()).OnClick(func() {
				go m.pauseSelectedTasks()
			})
			ui.Button(locales.MainSelectionResume()).OnClick(func() {
				go m.resumeSelectedTasks()
			})
			ui.Button(locales.CommonRetry()).OnClick(func() {
				go m.retrySelectedTasks()
			})
			ui.Button(locales.TaskRowActionDelete()).OnClick(func() {
				m.confirmDeleteSelected()
			})
			ui.Button("").Label(locales.TaskRowActionSetPriority()).Menu(func(menu *ui.Menu) {
				menu.Item(locales.AddTaskPriorityNormal()).OnClick(func() {
					go m.setSelectedPriority(0)
				})
				menu.Item(locales.AddTaskPriorityHigh()).OnClick(func() {
					go m.setSelectedPriority(1)
				})
				menu.Item(locales.AddTaskPriorityUrgent()).OnClick(func() {
					go m.setSelectedPriority(2)
				})
			})
			ui.Spacer()
			ui.Button(locales.MainSelectionClear()).OnClick(func() {
				m.taskList.clearSelection()
			})
		})
	})
}

// readClipboardText 是读剪贴板的入口，抽成变量便于测试替换。
var readClipboardText = func() string { return mygo.Clipboard.ReadText() }

// pasteClipboardToAddTask 取剪贴板里的文本，非空时打开新建任务对话框
// 预填为下载地址（可包含多行链接）。
func (m *MainWindow) pasteClipboardToAddTask() {
	text := strings.TrimSpace(readClipboardText())
	if text == "" {
		return
	}
	showAddTaskDialogWithPreset(m.win, m.svc, addTaskPreset{URL: text})
}

// pickTorrentTasks 让用户从本地挑选一个或多个 .torrent 文件，并按默认
// 保存目录直接创建、启动 BT 任务；需要自定义保存目录或高级选项时仍可走
// 「新建任务」。
func (m *MainWindow) pickTorrentTasks() {
	settings := GlobalSettings
	svc := m.svc
	parent := m.win
	go func() {
		paths, err := openFileDialog(torrentDialogOptions(
			parent,
			locales.MainToolbarAddTorrent(),
			settings.DefaultSaveDir,
		))
		if err != nil {
			showError(parent, err)
			return
		}
		torrents := filterTorrentPaths(paths)
		if len(torrents) == 0 {
			return
		}
		usedPaths := make(map[string]struct{}, len(torrents))
		auth := api.AuthOptions{
			UserAgent: settings.UserAgent,
			Cookies:   settings.Cookies,
		}
		var failures []string
		for _, rawURL := range torrents {
			rawURL = normalizeTorrentSource(rawURL)
			kind, _ := urlkind.DetectKind(rawURL, "")
			taskPath := batchTaskPath(rawURL, settings.DefaultSaveDir, usedPaths)
			usedPaths[taskPath] = struct{}{}
			tk, err := svc.AddTask(api.AddTaskInput{
				URL:          rawURL,
				SavePath:     taskPath,
				Protocol:     kind,
				ChunkCount:   settings.DefaultThreads,
				MinChunkSize: settings.MinChunkSize,
				Auth:         auth,
			})
			if err == nil {
				if tk == nil {
					err = fmt.Errorf("empty task response")
				} else {
					err = svc.Start(tk.ID)
				}
			}
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", rawURL, err))
			}
		}
		if len(failures) > 0 {
			m.post(func() {
				showError(parent, fmt.Errorf("%s", strings.Join(failures, "\n")))
			})
		}
	}()
}

// viewSidebar 渲染筛选侧边栏。
//
// 用原生 ui.Sidebar：条目的 ID 直接就是筛选值，选中写进 m.filter 信号，
// 不再需要 Fyne 版那套「标签 ↔ 筛选值」的双向映射。
func (m *MainWindow) viewSidebar() {
	ui.Sidebar(m.filter, func() {
		ui.SidebarSection(locales.MainSidebarHeader(), nil, func() {
			for _, fv := range sidebarFilters {
				count := m.sidebarCountSignal(fv)
				item := ui.SidebarItem(fv, nil, m.sidebarLabel(fv))
				item.Children(func() {
					ui.Show(func() bool { return count.Get() != "" }, func() {
						ui.Badge(func() string { return count.Get() })
					})
				})
			}
		})
		ui.SidebarSection(locales.MainSidebarGroups(), nil, func() {
			ungrouped := groupFilterID("")
			count := m.sidebarCountSignal(ungrouped)
			item := ui.SidebarItem(ungrouped, nil, locales.MainFilterUngrouped())
			item.Children(func() {
				ui.Show(func() bool { return count.Get() != "" }, func() {
					ui.Badge(func() string { return count.Get() })
				})
			})
			ui.For(m.groupList, func(g string) string { return g }, func(g string) {
				id := groupFilterID(g)
				gc := m.sidebarCountSignal(id)
				gi := ui.SidebarItem(id, nil, g)
				gi.Children(func() {
					ui.Show(func() bool { return gc.Get() != "" }, func() {
						ui.Badge(func() string { return gc.Get() })
					})
				})
			})
		})
	}).Label(locales.MainSidebarHeader()).
		Style(s.Of(s.Width(200), s.Height(s.Fill)))
	// 筛选变化后必须重新取数：过滤条件参与 filterKey。
	// 用 Watch 而不是 Effect：apply 里才允许写信号（refresh 会写 items）。
	ui.Watch(func() string { return m.filter.Get() }, func(cur, prev string) {
		if cur != prev {
			m.taskList.clearSelection()
			m.taskList.refresh()
		}
	})
}

// viewSettings 渲染设置页：返回图标按钮 + 标题 + 表单。
func (m *MainWindow) viewSettings() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.Padding(s.Pad(12)))).Children(func() {
		ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
			iconButton(iconBack, locales.SettingsHeaderBack(), locales.SettingsHeaderBack(), func() {
				m.settingsPage.Set(false)
			})
			ui.Text(locales.SettingsHeaderTitle()).Style(s.FontWeight(s.Bold))
		})
		ui.ScrollView().Style(s.Grow(1)).Children(func() {
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				ui.DynamicOn(m.settingsRevision.Get, func(rev uint64) {
					if rev > 0 {
						m.suppressPersist = true
						defer func() { m.suppressPersist = false }()
					}
					buildSettingsContent(m.svc, func() {
						m.taskList.refresh()
						m.refreshStatsLabels()
						m.syncClipboardWatch()
					}, func() bool {
						return m.suppressPersist
					}, m.applyLanguage)
				})
			})
		})
	})
}

// sidebarFilters 是侧边栏的固定顺序。
var sidebarFilters = []string{"all", "pending", "downloading", "seeding", "paused", "completed", "failed", "filelost"}

// sidebarLabel 把筛选值翻译成当前语言的显示标签。
func (m *MainWindow) sidebarLabel(filterVal string) string {
	switch filterVal {
	case "all":
		return locales.MainFilterAll()
	case "pending":
		return locales.MainFilterPending()
	case "downloading":
		return locales.MainFilterDownloading()
	case "seeding":
		return locales.MainFilterSeeding()
	case "paused":
		return locales.MainFilterPaused()
	case "completed":
		return locales.MainFilterCompleted()
	case "failed":
		return locales.MainFilterFailed()
	case "filelost":
		return locales.MainFilterFilelost()
	}
	if g, ok := groupFilterName(filterVal); ok {
		if g == "" {
			return locales.MainFilterUngrouped()
		}
		return g
	}
	return filterVal
}

// appliedLocale 记录本进程最近一次交给 mygo.App 的语言,用来去重。
// 用指针而不是 atomic.Value:后者零值负载读出来是 nil,"""(跟随系统)
// 这个合法目标值会和"还没设置过"混在一起,导致第一次调用被误判成重复。
var appliedLocale atomic.Pointer[string]

// applyConfiguredLanguage 把权威设置里的语言交给 mygo.App。
//
// 设置值可能被外部改坏(旧 db、手改配置),而 SetLocale 对非法标签会
// panic,所以先用 i18n.Match 折到目录里真实存在的一种语言再交给它。
// 无头环境(测试)没有 App 运行,SetLocale 只投递不生效,不会报错。
func applyConfiguredLanguage(tag string) {
	// 空值、非法值、以及目录里没有的语言都交给 mygo 的「跟随系统」
	// (SetLocale("")):它会在运行时按用户读得最好的语言挑一门。
	target := ""
	if strings.TrimSpace(tag) != "" {
		if langs := i18n.Languages(); len(langs) > 0 {
			target = i18n.Match([]string{tag}, langs)
		}
	}
	if p := appliedLocale.Load(); p != nil && *p == target {
		// 已经是这门语言:SetLocale 会写一次持久化文件,没必要。
		// 这里不去问 mygo.App.Locale():App 运行后它在非主线程上会把调用
		// 投递回主线程并等待,而本函数可能正是从主线程以外的回调里调用的。
		return
	}
	appliedLocale.Store(&target)
	setAppLocale(target)
}

// applyLanguage 把当前语言的文案写进各处信号。
//
// 视图只跑一次，所以切语言不是"重建界面"而是"重写信号"。设置页若正打开，
// 需要整体重建才能刷新表单内文案——重建期间用 suppressPersist 挡住写回。
func (m *MainWindow) applyLanguage() {
	// 配置里的 Language 是本进程语言的唯一来源:契约层的语言控制消息不带
	// 载荷,所以切语言时要主动把它交给 mygo,否则 locales.* 仍读旧语言。
	applyConfiguredLanguage(GlobalSettings.Language)
	if m.win != nil {
		m.win.SetTitle(locales.MainWindowTitle())
	}
	m.taskList.applyLanguage()
	m.refreshDiskSpace()
	m.refreshSpeedLabels()
	m.refreshTotalLabels()
	m.refreshStatsLabels()
	if m.settingsPage.Peek() && m.settingsRevision != nil {
		// 设置页的表单文案与未绑定控件的初值是在构建时读取的，重置默认
		// 设置或切语言时递增版本号重建。不能用 settingsPage 的 false→true
		// 同步切换：点击回调本身在批处理中，两次写入会被合并，ui.Show
		// 看不到变化。
		m.settingsRevision.Set(m.settingsRevision.Peek() + 1)
	}
}

// resync 在连接重建之后把界面拉回真实状态。断线期间的事件全部丢失，
// 缓存里的任务快照与设置镜像都可能已经过期。
func (m *MainWindow) resync() {
	GlobalSettings = m.svc.Settings()
	applyConfiguredLanguage(GlobalSettings.Language)
	// 断线期间速度读数已经过期，等下一次 speed 事件再刷新。
	m.setTrafficSpeed(0, 0)
	// 累计流量同理：它跟着 speed 事件一起下发，等下一次事件刷新。
	m.setTrafficTotals(0, 0)
	m.taskList.invalidate()
	m.taskList.refresh()
	m.loadTaskStats()
	m.syncClipboardWatch()
}

// bulkQuery 是批量操作（暂停全部 / 恢复全部 / 重试失败）的作用范围快照：
// 当前状态筛选、搜索词与排序。必须在主线程取快照后再交给后台协程，避免
// 后台读信号。
type bulkQuery struct {
	sort    api.TaskSort
	filter  api.StatusFilter
	group   string
	grouped bool
	search  string
}

// bulkQuery 读取当前筛选/搜索/排序快照。没有视图状态（测试直接调用）时
// 退回全量、无搜索。
func (m *MainWindow) bulkQuery() bulkQuery {
	q := bulkQuery{sort: GlobalSettings.TaskSort}
	if m.filter != nil {
		if fv := m.filter.Peek(); fv != "" && fv != "all" {
			if g, ok := groupFilterName(fv); ok {
				q.group = g
				q.grouped = true
			} else {
				q.filter = api.StatusFilter(fv)
			}
		}
	}
	if m.taskList != nil && m.taskList.searchQ != nil {
		q.search = strings.ToLower(strings.TrimSpace(m.taskList.searchQ.Peek()))
	}
	return q
}

// loadBulkTasks 按批量操作快照取任务：状态筛选交给业务侧，搜索在本地
// 过滤，与列表视图保持一致。
func (m *MainWindow) loadBulkTasks(q bulkQuery) ([]*api.Task, error) {
	tasks, err := m.svc.List(q.filter, q.sort)
	if err != nil {
		return nil, err
	}
	if q.grouped {
		tasks = filterByGroup(tasks, q.group)
	}
	return filterBySearch(tasks, q.search), nil
}

// reportBulkFailures 把批量操作中单条任务的失败汇总显示，不再静默丢弃。
func (m *MainWindow) reportBulkFailures(failures []string) {
	if len(failures) == 0 {
		return
	}
	err := fmt.Errorf("%s", strings.Join(failures, "\n"))
	m.post(func() { showError(m.win, err) })
}

// pauseAllTasks 暂停当前筛选/搜索范围内正在下载或等待中的任务。
func (m *MainWindow) pauseAllTasks(sort api.TaskSort) {
	q := m.bulkQuery()
	q.sort = sort
	m.pauseAllTasksFor(q)
}

// pauseAllTasksFor 暂停所有正在下载或等待中的任务（按快照范围）。
//
// 取数与逐条 Pause 都在后台协程里做：每次 Pause 都是一次阻塞往返，
// 任务一多，放在 UI 线程上会让整个窗口失去响应。已完成/失败的任务
// 本来就没有可暂停的东西，跳过它们。
func (m *MainWindow) pauseAllTasksFor(q bulkQuery) {
	tasks, err := m.loadBulkTasks(q)
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	for _, tk := range tasks {
		id := tk.ID
		if tk.Status != api.StatusDownloading && tk.Status != api.StatusPending {
			continue
		}
		m.post(func() { m.taskList.setOptimistic(id, api.StatusPaused) })
		if err := m.svc.Pause(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
}

// resumeAllTasks 恢复当前筛选/搜索范围内已暂停的任务。
func (m *MainWindow) resumeAllTasks(sort api.TaskSort) {
	q := m.bulkQuery()
	q.sort = sort
	m.resumeAllTasksFor(q)
}

// resumeAllTasksFor 只恢复已暂停的任务；失败任务的重试是独立的
// retryFailedTasksFor，不再混进「恢复全部」。
func (m *MainWindow) resumeAllTasksFor(q bulkQuery) {
	tasks, err := m.loadBulkTasks(q)
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	for _, tk := range tasks {
		id := tk.ID
		if tk.Status != api.StatusPaused {
			continue
		}
		m.post(func() { m.taskList.setOptimistic(id, api.StatusDownloading) })
		if err := m.svc.Start(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
}

// retryFailedTasks 重试当前筛选/搜索范围内的失败任务。
func (m *MainWindow) retryFailedTasks(sort api.TaskSort) {
	q := m.bulkQuery()
	q.sort = sort
	m.retryFailedTasksFor(q)
}

func (m *MainWindow) retryFailedTasksFor(q bulkQuery) {
	tasks, err := m.loadBulkTasks(q)
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	for _, tk := range tasks {
		id := tk.ID
		if tk.Status != api.StatusFailed {
			continue
		}
		m.post(func() { m.taskList.setOptimistic(id, api.StatusDownloading) })
		if err := m.svc.Start(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
}

// confirmClearStatus 在清除已完成/失败任务前先确认，再在后台逐条删除。
// 清除只移除任务记录，保留磁盘上已下载的文件（deleteFiles=false）。
func (m *MainWindow) confirmClearStatus(filter api.StatusFilter, title, message string) {
	showConfirmDialog(globalWin, title, message, locales.MainClearConfirmBtn(), func() {
		go m.clearTasksWithStatus(filter, GlobalSettings.TaskSort)
	})
}

func (m *MainWindow) clearTasksWithStatus(filter api.StatusFilter, sort api.TaskSort) {
	tasks, err := m.svc.List(filter, sort)
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	for _, tk := range tasks {
		if err := m.svc.Delete(tk.ID, false); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
}

// Show 显示主窗口。
func (m *MainWindow) Show() {
	if m.win != nil {
		m.win.Show()
	}
}

// ShowFromTray 在业务进程托盘「显示窗口」时调用（MsgShow）。
func (m *MainWindow) ShowFromTray() {
	if m.win == nil {
		return
	}
	m.win.Show()
	m.win.Focus()
}

// ShowSettingsFromTray 在托盘「设置」时显示窗口并切到设置页。
func (m *MainWindow) ShowSettingsFromTray() {
	m.ShowFromTray()
	if m.settingsPage != nil {
		m.settingsPage.Set(true)
	}
}

// Close 清理事件订阅与后台周期任务（进程退出路径）。
func (m *MainWindow) Close() {
	if m.searchDebounce != nil {
		m.searchDebounce.Stop()
	}
	if m.taskList != nil {
		m.taskList.stop()
	}
	if m.events != nil {
		m.events.stop()
		m.events = nil
	}
	if m.unsub != nil {
		m.unsub()
		m.unsub = nil
	}
	m.stopClipboardWatch()
	m.stopDiskTicker()
}

// startDiskTicker 启动状态栏磁盘空间的周期刷新。
func (m *MainWindow) startDiskTicker() {
	ticker := time.NewTicker(diskRefreshInterval)
	done := make(chan struct{})
	m.diskTicker, m.diskDone = ticker, done
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				// refreshDiskSpace 会读 GlobalSettings 并写信号，都在主线程做。
				m.post(m.refreshDiskSpace)
			}
		}
	}()
}

// stopDiskTicker 停止周期刷新；重复调用是安全的。
func (m *MainWindow) stopDiskTicker() {
	if m.diskTicker != nil {
		m.diskTicker.Stop()
		m.diskTicker = nil
	}
	if m.diskDone != nil {
		close(m.diskDone)
		m.diskDone = nil
	}
}

// subscribe 把业务事件流接进任务列表。
//
// 事件的读循环跑在 RPC 的 goroutine 上，而 mygo 的信号只能在主线程写，
// 所以交给事件泵的调度器是 m.post：合并完一批之后投递到主线程再刷新。
func (m *MainWindow) subscribe() {
	ch, unsub := m.svc.Subscribe()
	m.unsub = unsub
	events := newUIEventPump(m.post, m.handleEvent)
	m.events = events
	go func() {
		for ev := range ch {
			events.enqueue(ev)
		}
	}()
}

// handleEvent 是事件泵在主线程上投递的单条事件入口。
func (m *MainWindow) handleEvent(ev api.Event) {
	// speed 事件是全局聚合读数（Task 为 nil），不属于任何任务行，
	// 不能交给 taskList：那会把它当成集合变化触发一次整表重取。
	if ev.Why == "speed" {
		m.setTrafficSpeed(ev.SpeedBPS, ev.UploadBPS)
		m.setTrafficTotals(ev.TotalDownloaded, ev.TotalUploaded)
		return
	}
	m.applyTaskStatsEvent(ev)
	m.taskList.onEvent(ev)
}

// loadTaskStats 在后台拉取全量任务列表，覆盖统计状态快照。
func (m *MainWindow) loadTaskStats() {
	if m.svc == nil {
		return
	}
	svc := m.svc
	go func() {
		tasks, err := svc.List(api.FilterAll, api.SortCreatedDesc)
		if err != nil {
			logging.Printf("ui: load task stats: %v", err)
			return
		}
		m.post(func() { m.setTaskStats(tasks) })
	}()
}

// setTaskStats 用一次全量快照重建状态统计。
func (m *MainWindow) setTaskStats(tasks []*api.Task) {
	next := make(map[string]api.Status, len(tasks))
	groups := make(map[string]string, len(tasks))
	for _, tk := range tasks {
		if tk != nil && tk.ID != "" {
			next[tk.ID] = tk.Status
			groups[tk.ID] = tk.Group
		}
	}
	m.taskStatuses = next
	m.taskGroups = groups
	m.refreshStatsLabels()
}

// applyTaskStatsEvent 把一条任务事件并入统计；列表整体事件缺任务快照时
// 退回后台重拉。
func (m *MainWindow) applyTaskStatsEvent(ev api.Event) {
	if m.taskStatuses == nil {
		m.taskStatuses = make(map[string]api.Status)
	}
	if m.taskGroups == nil {
		m.taskGroups = make(map[string]string)
	}
	if ev.Task != nil && ev.Task.ID != "" {
		if ev.Why == "deleted" {
			delete(m.taskStatuses, ev.Task.ID)
			delete(m.taskGroups, ev.Task.ID)
		} else {
			m.taskStatuses[ev.Task.ID] = ev.Task.Status
			m.taskGroups[ev.Task.ID] = ev.Task.Group
		}
		m.refreshStatsLabels()
		return
	}
	if ev.Why == "deleted" {
		m.loadTaskStats()
	}
}

// sidebarCountSignal 返回某个筛选的侧边栏数量徽标信号（按需创建）。
func (m *MainWindow) sidebarCountSignal(filterVal string) *ui.Signal[string] {
	if m.sidebarCounts == nil {
		m.sidebarCounts = make(map[string]*ui.Signal[string], len(sidebarFilters))
	}
	sig := m.sidebarCounts[filterVal]
	if sig == nil {
		sig = ui.NewSignal("")
		m.sidebarCounts[filterVal] = sig
	}
	return sig
}

// refreshStatsLabels 按当前语言、任务状态统计与并发上限重写统计文案，
// 并刷新侧边栏各筛选的数量徽标。
func (m *MainWindow) refreshStatsLabels() {
	running, pending, downloading, completed := 0, 0, 0, 0
	counts := map[string]int{}
	for _, st := range m.taskStatuses {
		switch st {
		case api.StatusDownloading:
			running++
			downloading++
			counts["downloading"]++
		case api.StatusPending:
			pending++
			counts["pending"]++
		case api.StatusSeeding:
			counts["seeding"]++
		case api.StatusPaused:
			counts["paused"]++
		case api.StatusCompleted:
			completed++
			counts["completed"]++
		case api.StatusFailed:
			counts["failed"]++
		case api.StatusFileLost:
			counts["filelost"]++
		}
	}
	total := len(m.taskStatuses)
	counts["all"] = total
	if m.queueStats != nil {
		m.queueStats.Set(locales.MainToolbarQueueStats(
			strconv.Itoa(running),
			strconv.Itoa(pending),
			strconv.Itoa(effectiveMaxConcurrent(GlobalSettings)),
		))
	}
	if m.taskStats != nil {
		m.taskStats.Set(locales.MainStatusTaskStats(
			strconv.Itoa(total),
			strconv.Itoa(downloading),
			strconv.Itoa(completed),
		))
	}
	for _, fv := range sidebarFilters {
		sig := m.sidebarCountSignal(fv)
		if n := counts[fv]; n > 0 {
			sig.Set(strconv.Itoa(n))
		} else {
			sig.Set("")
		}
	}
	groupCounts := map[string]int{}
	ungrouped := 0
	for id := range m.taskStatuses {
		g := strings.TrimSpace(m.taskGroups[id])
		if g == "" {
			ungrouped++
			continue
		}
		groupCounts[g]++
	}
	setGroupCount := func(id string, n int) {
		sig := m.sidebarCountSignal(id)
		if n > 0 {
			sig.Set(strconv.Itoa(n))
		} else {
			sig.Set("")
		}
	}
	setGroupCount(groupFilterID(""), ungrouped)
	names := make([]string, 0, len(groupCounts))
	for g := range groupCounts {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		setGroupCount(groupFilterID(g), groupCounts[g])
	}
	for id, sig := range m.sidebarCounts {
		g, ok := groupFilterName(id)
		if !ok || g == "" {
			continue
		}
		if _, exists := groupCounts[g]; !exists {
			sig.Set("")
		}
	}
	if m.groupList != nil {
		m.groupList.Set(names)
	}
}

// setTrafficTotals 记录全局累计流量（字节）并刷新状态栏文案。
// 只能在主线程调用：事件经事件泵投递，语言切换也在主线程。
func (m *MainWindow) setTrafficTotals(downloaded, uploaded int64) {
	m.totalDownBytes, m.totalUpBytes = downloaded, uploaded
	m.refreshTotalLabels()
}

// refreshTotalLabels 按当前语言与最新的累计流量重写状态栏信号。
// 视图只跑一次，切语言时靠它把文案换成新语言。
func (m *MainWindow) refreshTotalLabels() {
	if m.totalDown != nil {
		m.totalDown.Set(locales.MainStatusTotalDownFormat(formatBytes(m.totalDownBytes)))
	}
	if m.totalUp != nil {
		m.totalUp.Set(locales.MainStatusTotalUpFormat(formatBytes(m.totalUpBytes)))
	}
}

// setTrafficSpeed 记录全局上下行速度（字节/秒）并刷新状态栏文案。
// 只能在主线程调用：事件经事件泵投递，语言切换也在主线程。
func (m *MainWindow) setTrafficSpeed(downBPS, upBPS float64) {
	m.downBPS, m.upBPS = downBPS, upBPS
	m.refreshSpeedLabels()
}

// refreshSpeedLabels 按当前语言与最新速度重写状态栏信号。
// 视图只跑一次，切语言时靠它把文案换成新语言。
func (m *MainWindow) refreshSpeedLabels() {
	if m.speedDown != nil {
		m.speedDown.Set(locales.MainStatusSpeedDownFormat(formatSpeed(m.downBPS)))
	}
	if m.speedUp != nil {
		m.speedUp.Set(locales.MainStatusSpeedUpFormat(formatSpeed(m.upBPS)))
	}
}

// refreshDiskSpace 根据 GlobalSettings.DefaultSaveDir 更新状态栏。
// diskstat.Usage 是阻塞的文件系统调用，放在后台协程里做。
func (m *MainWindow) refreshDiskSpace() {
	dir := GlobalSettings.DefaultSaveDir
	if dir == "" {
		m.diskLabel.Set(locales.MainStatusDiskUnset())
		m.diskPct.Set(0)
		return
	}
	d := filepath.Dir(dir)
	if d == "" {
		d = "."
	}
	go func() {
		// Usage 是阻塞的文件系统调用:在后台算,算完把结果投递回主线程写信号。
		free, total, err := diskstat.Usage(d)
		m.post(func() {
			if err != nil {
				m.diskLabel.Set(locales.MainStatusDiskError(err.Error()))
				m.diskPct.Set(0)
				return
			}
			if total == 0 {
				m.diskLabel.Set(locales.MainStatusDiskUnavailable())
				m.diskPct.Set(0)
				return
			}
			frac := 1.0 - float64(free)/float64(total)
			m.diskPct.Set(frac)
			m.diskLabel.Set(locales.MainStatusDiskFormat(formatBytes(free), formatBytes(total)))
		})
	}()
}

// selectedIDsSnapshot 返回当前选中任务 ID 的快照。
func (m *MainWindow) selectedIDsSnapshot() []string {
	if m.taskList == nil || m.taskList.selected == nil {
		return nil
	}
	return m.taskList.selected.PeekKeys()
}

// loadSelectedTasks 取回当前选中任务的最新快照（按服务端顺序）。
func (m *MainWindow) loadSelectedTasks() ([]*api.Task, error) {
	ids := m.selectedIDsSnapshot()
	if len(ids) == 0 {
		return nil, nil
	}
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	tasks, err := m.svc.List(api.FilterAll, GlobalSettings.TaskSort)
	if err != nil {
		return nil, err
	}
	out := make([]*api.Task, 0, len(ids))
	for _, tk := range tasks {
		if tk == nil {
			continue
		}
		if _, ok := want[tk.ID]; ok {
			out = append(out, tk)
		}
	}
	return out, nil
}

func (m *MainWindow) clearSelection() {
	if m.taskList != nil {
		m.taskList.clearSelection()
	}
}

// pauseSelectedTasks 批量暂停选中的下载中/等待中任务。
func (m *MainWindow) pauseSelectedTasks() {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	changed := false
	for _, tk := range tasks {
		if tk.Status != api.StatusDownloading && tk.Status != api.StatusPending {
			continue
		}
		changed = true
		id := tk.ID
		m.post(func() { m.taskList.setOptimistic(id, api.StatusPaused) })
		if err := m.svc.Pause(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 && changed {
		m.post(m.clearSelection)
	}
}

// resumeSelectedTasks 批量恢复选中的已暂停任务。
func (m *MainWindow) resumeSelectedTasks() {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	changed := false
	for _, tk := range tasks {
		if tk.Status != api.StatusPaused {
			continue
		}
		changed = true
		id := tk.ID
		m.post(func() { m.taskList.setOptimistic(id, api.StatusDownloading) })
		if err := m.svc.Start(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 && changed {
		m.post(m.clearSelection)
	}
}

// retrySelectedTasks 批量重试选中的失败任务。
func (m *MainWindow) retrySelectedTasks() {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	changed := false
	for _, tk := range tasks {
		if tk.Status != api.StatusFailed {
			continue
		}
		changed = true
		id := tk.ID
		m.post(func() { m.taskList.setOptimistic(id, api.StatusDownloading) })
		if err := m.svc.Start(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 && changed {
		m.post(m.clearSelection)
	}
}

// toggleSelectedTasks 是空格快捷键：有下载中/等待中任务时暂停，否则启动
// 可启动任务（已暂停/失败/文件丢失）。
func (m *MainWindow) toggleSelectedTasks() {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	active := false
	for _, tk := range tasks {
		if tk.Status == api.StatusDownloading || tk.Status == api.StatusPending {
			active = true
			break
		}
	}
	if active {
		m.pauseSelectedTasks()
		return
	}
	var failures []string
	changed := false
	for _, tk := range tasks {
		switch tk.Status {
		case api.StatusPaused, api.StatusFailed, api.StatusFileLost:
		default:
			continue
		}
		changed = true
		id := tk.ID
		m.post(func() { m.taskList.setOptimistic(id, api.StatusDownloading) })
		if err := m.svc.Start(id); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 && changed {
		m.post(m.clearSelection)
	}
}

// setSelectedPriority 批量设置选中任务的优先级。
func (m *MainWindow) setSelectedPriority(priority int) {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	changed := false
	for _, tk := range tasks {
		if tk.Priority == priority {
			continue
		}
		changed = true
		id := tk.ID
		m.post(func() { m.taskList.setPriorityOptimistic(id, priority) })
		if err := m.svc.SetPriority(id, priority); err != nil {
			old := tk.Priority
			m.post(func() { m.taskList.setPriorityOptimistic(id, old) })
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 && changed {
		m.post(m.clearSelection)
	}
}

// confirmDeleteSelected 批量删除前确认是否同时删除文件。
func (m *MainWindow) confirmDeleteSelected() {
	ids := m.selectedIDsSnapshot()
	if len(ids) == 0 {
		return
	}
	message := locales.MainBatchDeleteConfirm(strconv.Itoa(len(ids)))
	showDeleteChoiceDialog(m.win, locales.TaskRowDeleteTitle(), message,
		locales.TaskRowDeleteKeepFilesBtn(), locales.TaskRowDeleteWithFilesBtn(),
		func(deleteFiles bool) {
			go m.deleteSelectedTasks(deleteFiles)
		})
}

// deleteSelectedTasks 批量删除选中的任务。
func (m *MainWindow) deleteSelectedTasks(deleteFiles bool) {
	tasks, err := m.loadSelectedTasks()
	if err != nil {
		m.reportBulkFailures([]string{err.Error()})
		return
	}
	var failures []string
	for _, tk := range tasks {
		if err := m.svc.Delete(tk.ID, deleteFiles); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", displayName(tk), err))
		}
	}
	m.reportBulkFailures(failures)
	if len(failures) == 0 {
		m.post(m.clearSelection)
	}
}

// copySelectedLinks 把选中任务的下载链接按行复制到剪贴板。
func (m *MainWindow) copySelectedLinks() {
	if m.taskList == nil || m.taskList.selected == nil || m.taskList.items == nil {
		return
	}
	var urls []string
	for _, tk := range m.taskList.items.Peek() {
		if tk != nil && m.taskList.selected.PeekHas(tk.ID) && tk.URL != "" {
			urls = append(urls, tk.URL)
		}
	}
	if len(urls) > 0 {
		copyText(strings.Join(urls, "\n"))
	}
}

// handleEscape 处理 Esc：先退出设置页，其次清空选择，最后清空搜索。
func (m *MainWindow) handleEscape() {
	if m.settingsPage != nil && m.settingsPage.Peek() {
		m.settingsPage.Set(false)
		return
	}
	if m.taskList != nil && m.taskList.selected != nil && m.taskList.selected.PeekLen() > 0 {
		m.taskList.clearSelection()
		return
	}
	if m.searchDraft != nil && m.searchDraft.Peek() != "" {
		m.clearSearch()
	}
}

// applySearchNow 立即把搜索框草稿应用到列表（回车或点击清除后用）。
func (m *MainWindow) applySearchNow() {
	if m.searchDraft == nil {
		return
	}
	v := m.searchDraft.Peek()
	if m.searchApplied != nil {
		m.searchApplied.Set(v)
	}
	if m.taskList != nil {
		m.taskList.setSearch(v)
	}
}

// scheduleSearchApply 为搜索框输入安排一次去抖应用；输入变化期间只保留
// 最后一次，被取消或已被新输入取代的回调不再落到列表上。
func (m *MainWindow) scheduleSearchApply() {
	if m.searchDebounce == nil {
		m.applySearchNow()
		return
	}
	m.searchDebounce.Trigger(func(seq uint64) {
		// 防抖回调跑在 time.AfterFunc 的 goroutine 上，写信号前切回主线程。
		m.post(func() {
			if !m.searchDebounce.IsCurrent(seq) {
				return
			}
			m.applySearchNow()
		})
	})
}

// clearSearch 清空搜索框草稿、已应用搜索词与列表过滤。
func (m *MainWindow) clearSearch() {
	if m.searchDebounce != nil {
		m.searchDebounce.Cancel()
	}
	if m.searchDraft != nil {
		m.searchDraft.Set("")
	}
	if m.searchApplied != nil {
		m.searchApplied.Set("")
	}
	if m.taskList != nil {
		m.taskList.setSearch("")
	}
}
