// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/locales"
)

// archiveCompressionExts 列出常见的归档/压缩单段扩展名。任何"<x>.<archive>"
// 形式都会被 splitExt 当作复合扩展名处理——例如 .tar.gz、.cpio.gz、.img.zst。
// 这样新出现的压缩格式（.sz、.br、.zst 等）无需改动代码即可正确拆分。
//
// 注意：第二段必须以 'archive'/'compression' 角色出现；常见的次级扩展名覆盖了
// 当前主流（gzip / bzip2 / xz / zstd / lz 系列），未来若有新压缩格式被广泛
// 使用，只需在此追加一行。
var archiveCompressionExts = []string{
	".gz", ".bz2", ".xz", ".zst", ".lz", ".lzma", ".lzo", ".br", ".sz", ".Z",
}

// uniqueSuffixRegex 匹配 'name(N)' 形式的后缀——用于在文件名已存在时递增编号。
var uniqueSuffixRegex = regexp.MustCompile(`^(.*?)(\((\d+)\))$`)

// splitExt 拆分文件名后缀为 (stem, ext)。优先识别复合扩展名：
// 当 base 形如 "<something>.<archiveCompressionExt>" 且 <archiveCompressionExt>
// 是已知的压缩归档格式时，把整段当作 ext。否则退化为 filepath.Ext。
// 大小写不敏感匹配，但返回的 ext 保留原始大小写。
//
// 这种启发式无需枚举所有可能的复合扩展名——只要新增了压缩格式（往
// archiveCompressionExts 追加），新的复合形式就会自动工作。
func splitExt(base string) (string, string) {
	lower := strings.ToLower(base)
	// 找到最后一个 '.'，尝试把它当作复合扩展名的分界点。
	idx := strings.LastIndex(lower, ".")
	if idx <= 0 || idx == len(lower)-1 {
		// 没有 '.' 或以 '.' 结尾——退回 filepath.Ext。
		return base[:len(base)-len(filepath.Ext(base))], filepath.Ext(base)
	}
	candidate := lower[idx:] // 例如 ".gz"
	for _, comp := range archiveCompressionExts {
		if candidate == comp {
			// 第二段是已知的压缩格式。再往左看是否有"更外层"的 .xxx。
			before := lower[:idx] // 例如 "archive.tar"
			if j := strings.LastIndex(before, "."); j > 0 {
				return base[:j], base[j:]
			}
		}
	}
	return base[:len(base)-len(filepath.Ext(base))], filepath.Ext(base)
}

// uniqueSavePath 若 path 指向的文件已存在，则在扩展名前插入 (N) 直到
// 找到不存在的名字（N 从 1 开始）。目录不存在或 IO 错误时返回原 path。
func uniqueSavePath(path string) string {
	if !downloadPathExists(path) {
		// 不存在或无法访问——直接返回原 path，由调用方按需处理错误。
		return path
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	stem, ext := splitExt(base)

	// 如果已经是 name(N) 形式，则从 N+1 开始递增；否则从 (1) 开始。
	start := 1
	if m := uniqueSuffixRegex.FindStringSubmatch(stem); m != nil {
		if n, err := strconv.Atoi(m[3]); err == nil {
			start = n + 1
			stem = m[1]
		}
	}
	for n := start; n < 10000; n++ {
		candidate := filepath.Join(dir, stem+"("+strconv.Itoa(n)+")"+ext)
		if !downloadPathExists(candidate) {
			return candidate
		}
	}
	return path
}

// downloadPathExists 同时检查最终路径与下载中的 ".part" 路径，避免
// 桌面上的可视文件已删除、但崩溃残留的分片文件仍被新任务误用。
func downloadPathExists(path string) bool {
	if _, err := os.Stat(path); err == nil {
		return true
	}
	if _, err := os.Stat(path + ".part"); err == nil {
		return true
	}
	return false
}

// showAddTaskDialog 打开"新建下载任务"窗口，并预填全局设置中的内容。
// 这里只显示必要的字段；高级选项位于"设置"窗口中。
//
// 弹出方式为独立窗口（与任务详情一致），用户可以同时与主窗口交互。
// URL 变更时自动从路径末尾提取文件名填入保存路径，并异步请求业务进程
// 探测文件大小进行预览（探针复用业务侧代理配置）。
func showAddTaskDialog(parent *mygo.Window, svc rpc.Client) {
	showAddTaskDialogWithPreset(parent, svc, addTaskPreset{})
}

// addTaskPreset 描述对话框打开时的可选预填值。所有字段都可选——空值
// 表示「保持默认/GlobalSettings」。用于:
//
//   - lgom:// URL 转发:从业务进程收到的 ShowAddTaskParams 转过来;
//   - 未来:拖拽、剪贴板粘贴等本地快捷入口。
//
// UA / Cookies / Headers 非空时优先预填到表单对应输入框（可被用户编辑）；
// 未提供时 UA / Cookies 回退到 GlobalSettings 的默认值。
type addTaskPreset struct {
	URL     string
	Name    string
	UA      string
	Headers string
	Cookies string
}

// ShowAddTaskDialogForURL 由 show_add_task 控制消息回调调用:把载荷转成
// 对话框预填值并打开。预期在 Fyne 事件线程上执行。
//
// URL 自带的 UA / Cookies 仅在该次提交中有效——它们由 showAddTaskDialog
// 内部作为 taskAuth 的覆盖值传入,关闭/取消后即丢弃;再次点开「新建
// 任务」时回到 GlobalSettings 的常规路径。
func ShowAddTaskDialogForURL(svc rpc.Client, params api.ShowAddTaskParams) {
	showAddTaskDialogWithPreset(nil, svc, addTaskPreset{
		URL:     params.URL,
		Name:    params.Name,
		UA:      params.UA,
		Headers: params.Headers,
		Cookies: params.Cookies,
	})
}

// probeDebounce 是 URL 变化后等待多久才真正发起探测。连续键击时每敲
// 一个字符就发一次探测请求,会在网络上打出一串无用的请求——这里等到
// 用户停下来再探一次。
const probeDebounce = 400 * time.Millisecond

// addTaskForm 是「新建下载任务」窗口的全部可变状态。
//
// mygo 的视图函数（view）在窗口显示时只运行一次,之后一切变化都走信号:
// URL 编辑、保存路径推导、大小预览、提交进度都是信号,视图里只绑定它们。
// 因此原先 Fyne 版里 widget.SetText/Show/Hide 的调用全部换成了 Signal.Set;
// 后台协程（探测、批量提交）通过窗口的 Update 把写入投递回主线程。
type addTaskForm struct {
	parent *mygo.Window
	svc    rpc.Client

	// win 在 NewWindow 之后写入;提交成功时用它关窗。
	win *mygo.Window

	// url / savePath 是表单里两个真正可编辑的值。
	url      *ui.Signal[string]
	savePath *ui.Signal[string]

	// autoPath 记录「对话框自动推导出来的保存路径」。用户一旦手动改过,
	// 后续 URL 变化不再覆盖用户输入——这既保住了人工选择,也让 BT/BT 之间
	// 的 URL 切换能自然刷新默认目录名。
	autoPath *ui.Signal[string]

	// sizeText 显示探测到的文件大小或批量链接条数。
	sizeText *ui.Signal[string]

	// isDir 表示保存路径当前是「目录」语义（BT 种子 / 批量任务），
	// 视图据此切换字段标签。
	isDir *ui.Signal[bool]

	// btHint 为真时在保存路径字段下方显示 BT 语义说明。
	btHint *ui.Signal[bool]

	// 提交状态行：批量添加时显示「正在添加 3/12…」。
	submitText  *ui.Signal[string]
	submitShown *ui.Signal[bool]

	// submitting 在提交期间置真,用于禁用两个按钮。
	submitting *ui.Signal[bool]

	// submitLatch 是提交的原子上闩:回车与按钮点击可能在同一帧内排队
	// 到达,只靠界面状态去重会让它们都进入提交流程。
	submitLatch atomic.Bool

	// touched 在第一次提交失败后置真,让 URL 字段显示必填错误。
	touched *ui.Signal[bool]

	// probe 合并连续键击产生的探测请求,并给每次探测编号:只有最后一次
	// 探测的结果会被采纳。
	probe *debouncer

	// priority 是调度优先级下拉框的显示文案（本地化标签）。
	priority *ui.Signal[string]

	// startNow 控制提交后是否立即 Start；关闭时仅 AddTask 进入等待队列。
	startNow *ui.Signal[bool]

	// scheduleStart / scheduleStop 是单次定时开始/暂停输入（本地时间
	// YYYY-MM-DD HH:MM，留空表示不启用）。
	scheduleStart *ui.Signal[string]
	scheduleStop  *ui.Signal[string]

	// group 是可选的任务分组/分类名。
	group *ui.Signal[string]

	// downloadLimit / uploadLimit 是单任务限速输入（KiB/s，留空或 0 不限速）。
	downloadLimit *ui.Signal[string]
	uploadLimit   *ui.Signal[string]

	// mirrors 是用户手动填写的镜像源（每行/逗号分隔）。BT 任务与批量
	// 任务不显示该字段；showMirrors 控制可见性。
	mirrors     *ui.Signal[string]
	showMirrors *ui.Signal[bool]

	// 任务级认证与 TLS 选项（HTTP/HTTPS/WebDAV/FTP）。
	userAgent    *ui.Signal[string]
	cookies      *ui.Signal[string]
	username     *ui.Signal[string]
	password     *ui.Signal[string]
	referer      *ui.Signal[string]
	headers      *ui.Signal[string]
	insecureSkip *ui.Signal[bool]

	// BT 任务级选项：顺序下载（边下边播）与选择性下载文件列表。
	// showBT 仅在单条 BT 链接时置真。
	btSequential *ui.Signal[bool]
	btFiles      *ui.Signal[string]
	showBT       *ui.Signal[bool]

	// btPreview 是种子文件列表预览的状态；btFileOpts 是预览到的文件
	// （每项自带勾选信号，多文件时可逐项勾选）。
	btPreview  *ui.Signal[btPreviewState]
	btFileOpts *ui.Signal[[]*btFileOption]

	// postHook 供测试替换窗口投递（真实窗口走 win.Update）。
	postHook func(func())

	defaultName string
}

// btPreviewState 是 BT 文件列表预览的状态机取值。
type btPreviewState string

const (
	btPreviewIdle        btPreviewState = ""
	btPreviewLoading     btPreviewState = "loading"
	btPreviewReady       btPreviewState = "ready"
	btPreviewUnavailable btPreviewState = "unavailable"
)

// btFileOption 是种子文件预览里的一行：文件相对路径、大小与勾选状态。
type btFileOption struct {
	path    string
	length  int64
	checked *ui.Signal[bool]
}

// label 返回勾选行显示文案。
func (o *btFileOption) label() string {
	return o.path + "  (" + formatBytes(o.length) + ")"
}

// newAddTaskForm 构造对话框状态。这里只创建信号（不创建元素）——
// mygo 的元素必须由视图函数创建。
func newAddTaskForm(parent *mygo.Window, svc rpc.Client, preset addTaskPreset) *addTaskForm {
	defaultName := "download.bin"
	if preset.URL != "" {
		if name := urlkind.Filename(preset.URL); name != "" {
			defaultName = name
		}
	}
	// preset.Name 覆盖 URL 末端推导出的文件名(lgom:// 的 &name= 参数
	// 比路径末尾更具体,例如镜像源常通过它指定真实文件名)。
	if name := urlkind.SanitizeFilename(preset.Name); name != "" {
		defaultName = name
	}
	initialSavePath := filepath.Join(GlobalSettings.DefaultSaveDir, defaultName)

	restHeaders, hdrUA, hdrCookies, hdrReferer := splitPresetHeaders(preset.Headers)
	ua := GlobalSettings.UserAgent
	if preset.UA != "" {
		ua = preset.UA
	} else if hdrUA != "" {
		ua = hdrUA
	}
	cookies := GlobalSettings.Cookies
	if preset.Cookies != "" {
		cookies = preset.Cookies
	} else if hdrCookies != "" {
		cookies = hdrCookies
	}

	f := &addTaskForm{
		parent:        parent,
		svc:           svc,
		url:           ui.NewSignal(preset.URL),
		savePath:      ui.NewSignal(initialSavePath),
		autoPath:      ui.NewSignal(initialSavePath),
		sizeText:      ui.NewSignal(""),
		isDir:         ui.NewSignal(false),
		btHint:        ui.NewSignal(false),
		submitText:    ui.NewSignal(""),
		submitShown:   ui.NewSignal(false),
		submitting:    ui.NewSignal(false),
		touched:       ui.NewSignal(false),
		probe:         &debouncer{delay: probeDebounce},
		priority:      ui.NewSignal(locales.AddTaskPriorityNormal()),
		startNow:      ui.NewSignal(true),
		scheduleStart: ui.NewSignal(""),
		scheduleStop:  ui.NewSignal(""),
		group:         ui.NewSignal(""),
		downloadLimit: ui.NewSignal(""),
		uploadLimit:   ui.NewSignal(""),
		mirrors:       ui.NewSignal(""),
		showMirrors:   ui.NewSignal(true),
		userAgent:     ui.NewSignal(ua),
		cookies:       ui.NewSignal(cookies),
		username:      ui.NewSignal(""),
		password:      ui.NewSignal(""),
		referer:       ui.NewSignal(hdrReferer),
		headers:       ui.NewSignal(restHeaders),
		insecureSkip:  ui.NewSignal(false),
		btSequential:  ui.NewSignal(false),
		btFiles:       ui.NewSignal(""),
		showBT:        ui.NewSignal(false),
		btPreview:     ui.NewSignal(btPreviewIdle),
		btFileOpts: ui.NewSignalFunc([]*btFileOption(nil), func(a, b []*btFileOption) bool {
			return slices.Equal(a, b)
		}),
		defaultName: defaultName,
	}
	if preset.URL != "" {
		f.updateFromURL(preset.URL)
	}
	return f
}

// splitPresetHeaders 把扩展透传的 "Name: value" 请求头拆成独立的 UA、Cookie、
// Referer 与其余请求头。拆出的三项放进专属输入框，避免与请求头文本域里的同名行
// 同时存在而在编辑后互相覆盖；其余请求头规范化为每行 "Name: value"。
func splitPresetHeaders(raw string) (rest, ua, cookies, referer string) {
	var kept []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			kept = append(kept, line)
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" {
			kept = append(kept, line)
			continue
		}
		switch strings.ToLower(name) {
		case "user-agent":
			if ua == "" {
				ua = value
			}
		case "cookie":
			if cookies == "" {
				cookies = value
			}
		case "referer":
			if referer == "" {
				referer = value
			}
		default:
			kept = append(kept, name+": "+value)
		}
	}
	return strings.Join(kept, "\n"), ua, cookies, referer
}

// view 是该窗口的 mygo 视图函数:只在窗口显示时运行一次。
func (f *addTaskForm) view() {
	// URL 变化时同步推导保存路径、刷新预览,并（单链接时）延迟探测大小。
	// Watch 的 apply 是合法的信号写入位置:它在编辑事件之后运行。
	ui.Watch(func() string { return f.url.Get() }, func(raw string, _ string) {
		urls := parseDownloadURLs(raw)
		if len(urls) == 0 {
			f.sizeText.Set("")
			return
		}
		f.updateFromURL(raw)
		if len(urls) > 1 {
			// 批量任务不探测单个链接的大小。
			f.probe.Stop()
			return
		}
		// 探测合并:连续键击时只探最后一次,免得每敲一个字就发一次请求。
		f.probe.Trigger(func(seq uint64) { f.probeMetadata(urls[0], seq) })
	})

	ui.Column().
		Style(s.Of(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Padding(s.Pad(8, 12)),
			s.Gap(12),
		)).
		Children(func() {
			ui.ScrollView().Style(s.Grow(1)).Children(func() {
				ui.Form(func() {
					ui.Field(locales.AddTaskUrlLabel(), func() {
						ui.Row().Style(s.Gap(8), s.Align(s.Start)).Children(func() {
							ui.TextArea(f.url).
								Placeholder(locales.AddTaskUrlPlaceholder()).
								Lines(3, 3).
								OnSubmit(f.startDownload).
								Style(s.Grow(1))
							ui.Button(locales.AddTaskPickTorrent()).OnClick(f.pickTorrent)
						})
					}).Error(func() string {
						// 提交失败之前不打扰用户;之后空 URL 会标红并给出提示。
						if !f.touched.Get() {
							return ""
						}
						if err := notEmptyValidator()(f.url.Get()); err != nil {
							return err.Error()
						}
						return ""
					})

					ui.Field(locales.AddTaskSizeLabel(), func() {
						ui.Text(f.sizeText).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
					})

					ui.Field(locales.AddTaskPriorityLabel(), func() {
						ui.Select(f.priority, []string{
							locales.AddTaskPriorityNormal(),
							locales.AddTaskPriorityHigh(),
							locales.AddTaskPriorityUrgent(),
						})
					})

					ui.Field(locales.AddTaskStartNowLabel(), func() {
						ui.Checkbox(f.startNow, locales.AddTaskStartNowCheck())
					})

					ui.Field(locales.AddTaskScheduleStartLabel(), func() {
						ui.TextInput(f.scheduleStart).
							Placeholder(locales.AddTaskSchedulePlaceholder())
					}).Description(func() string { return locales.AddTaskScheduleHint() })
					ui.Field(locales.AddTaskScheduleStopLabel(), func() {
						ui.TextInput(f.scheduleStop).
							Placeholder(locales.AddTaskSchedulePlaceholder())
					})

					ui.Field(locales.AddTaskGroupLabel(), func() {
						ui.TextInput(f.group).
							Placeholder(locales.AddTaskGroupPlaceholder())
					})

					ui.Field(locales.AddTaskDownloadLimitLabel(), func() {
						ui.TextInput(f.downloadLimit).
							Placeholder(locales.AddTaskLimitPlaceholder())
					})
					ui.Field(locales.AddTaskUploadLimitLabel(), func() {
						ui.TextInput(f.uploadLimit).
							Placeholder(locales.AddTaskLimitPlaceholder())
					}).Description(func() string { return locales.AddTaskLimitHint() })

					ui.DynamicOn(f.showMirrors.Get, func(show bool) {
						if !show {
							return
						}
						ui.Field(locales.AddTaskMirrorsLabel(), func() {
							ui.TextArea(f.mirrors).
								Placeholder(locales.AddTaskMirrorsPlaceholder()).
								Lines(2, 4)
						})
					})

					ui.DynamicOn(f.showBT.Get, func(show bool) {
						if !show {
							return
						}
						ui.Field(locales.AddTaskBtSequentialLabel(), func() {
							ui.Checkbox(f.btSequential, locales.AddTaskBtSequentialCheck())
						})
						ui.Field(locales.AddTaskBtFilesLabel(), func() {
							f.btFilesField()
						})
					})

					// 保存路径的标签会随 URL 形态切换:普通任务是「保存路径」
					// (单个文件),BT 任务与批量任务是「保存目录」(其下落在
					// 多个文件)。标签是 Field 的构造参数,只能在重建时改,
					// 所以用 DynamicOn 只在「目录/文件」切换时重建这一项。
					ui.DynamicOn(f.isDir.Get, func(isDir bool) {
						label := locales.AddTaskSavePathLabel()
						if isDir {
							label = locales.AddTaskSaveDirLabel()
						}
						ui.Field(label, func() {
							ui.Row().Style(s.Gap(8)).Children(func() {
								ui.TextInput(f.savePath).
									OnSubmit(f.startDownload).
									Style(s.Grow(1), s.MinWidth(240))
								ui.Button(locales.AddTaskBrowse()).OnClick(f.browse)
							})
						}).Description(func() string {
							if !f.btHint.Get() {
								return ""
							}
							return locales.AddTaskBtHint()
						})
					})

					ui.Field(locales.EditTaskUserAgentLabel(), func() {
						ui.TextInput(f.userAgent).Style(s.Grow(1))
					})
					ui.Field(locales.EditTaskCookiesLabel(), func() {
						ui.TextArea(f.cookies).
							Placeholder(locales.SettingsCookiesPlaceholder()).
							Lines(2, 4)
					})
					ui.Field(locales.TaskAuthUsernameLabel(), func() {
						ui.TextInput(f.username)
					})
					ui.Field(locales.TaskAuthPasswordLabel(), func() {
						ui.TextInput(f.password)
					})
					ui.Field(locales.TaskAuthRefererLabel(), func() {
						ui.TextInput(f.referer)
					})
					ui.Field(locales.TaskAuthHeadersLabel(), func() {
						ui.TextArea(f.headers).
							Placeholder(locales.TaskAuthHeadersPlaceholder()).
							Lines(4, 12)
					})
					ui.Field(locales.TaskAuthInsecureTLSLabel(), func() {
						ui.Switch(f.insecureSkip, "")
					})
				})
			})

			ui.Text(f.submitText).
				Style(s.TextColor(s.Palette.TextMuted)).
				Hidden(func() bool { return !f.submitShown.Get() })

			ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
				ui.Button(locales.AddTaskCancel()).
					OnClick(f.close).
					Disabled(func() bool { return f.submitting.Get() })
				ui.PrimaryButton(func() string {
					if f.startNow.Get() && strings.TrimSpace(f.scheduleStart.Get()) == "" {
						return locales.AddTaskStart()
					}
					return locales.AddTaskAddOnly()
				}).
					OnClick(f.startDownload).
					Disabled(func() bool { return f.submitting.Get() })
			})
		})
}

// browse 用系统原生文件夹选择对话框挑选保存目录。
//
// Dialog.Open 会阻塞到用户作出选择,所以放到独立 goroutine 里;结果直接
// 写信号（mygo 的元素不能在这里创建,信号可以）。
func (f *addTaskForm) browse() {
	cur := f.savePath.Peek()
	base := filepath.Base(cur)
	if base == "." || base == string(filepath.Separator) {
		base = f.defaultName
	}
	startDir := filepath.Dir(cur)
	if startDir == "" || startDir == "." {
		startDir = GlobalSettings.DefaultSaveDir
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            f.parent,
			Title:             locales.AddTaskBrowse(),
			DefaultPath:       startDir,
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil {
			showError(f.parent, err)
			return
		}
		if len(paths) == 0 {
			// 用户取消。
			return
		}
		f.post(func() {
			f.savePath.Set(filepath.Join(paths[0], base))
		})
		// 不更新 autoPath:手动选过的目录必须被视为用户输入,后续
		// URL 变化不再覆盖它。
	}()
}

// openFileDialog 供「选择本地种子」使用；测试可替换为假的原生文件选择器。
var openFileDialog = mygo.Dialog.Open

// torrentDialogOptions 构造「选择一个或多个本地 .torrent」的原生文件
// 选择器参数，新建任务对话框与主界面工具栏共用。
func torrentDialogOptions(parent *mygo.Window, title, defaultPath string) mygo.OpenDialogOptions {
	return mygo.OpenDialogOptions{
		Parent:      parent,
		Title:       title,
		DefaultPath: defaultPath,
		Filters: []mygo.FileFilter{{
			Name:       locales.AddTaskTorrentFilter(),
			Extensions: []string{"torrent"},
			MIMETypes:  []string{"application/x-bittorrent"},
		}},
		Multiple: true,
	}
}

// pickTorrent 用系统原生文件选择器挑选一个或多个本地 .torrent 文件，
// 填入 URL 输入框后沿用现有的 BT 语义、预览与目录推导流程。
func (f *addTaskForm) pickTorrent() {
	startDir := GlobalSettings.DefaultSaveDir
	if urls := parseDownloadURLs(f.url.Peek()); len(urls) == 1 {
		if local, ok := urlkind.LocalPath(urls[0]); ok {
			if dir := filepath.Dir(local); dir != "" && dir != "." {
				startDir = dir
			}
		}
	}
	go func() {
		paths, err := openFileDialog(torrentDialogOptions(
			f.parent,
			locales.AddTaskPickTorrent(),
			startDir,
		))
		if err != nil {
			showError(f.parent, err)
			return
		}
		if len(paths) == 0 {
			return
		}
		f.post(func() {
			f.setTorrentPaths(paths)
		})
	}()
}

// filterTorrentPaths 只保留本地 .torrent 文件并规范化为绝对路径，
// 避免 UI 与引擎子进程工作目录不同导致相对路径失效。
func filterTorrentPaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" || !urlkind.IsBitTorrent(p) {
			continue
		}
		if local, ok := urlkind.LocalPath(p); ok {
			if abs, err := filepath.Abs(local); err == nil {
				p = abs
			} else {
				p = local
			}
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// handleDroppedPaths 区分拖入路径里的 .torrent 与不支持的文件：有种子时
// 交给 onTorrents，没有任何种子时调用 onUnsupported 给出反馈。
func handleDroppedPaths(paths []string, onTorrents func([]string), onUnsupported func()) {
	if len(paths) == 0 {
		return
	}
	torrents := filterTorrentPaths(paths)
	if len(torrents) == 0 {
		if onUnsupported != nil {
			onUnsupported()
		}
		return
	}
	if onTorrents != nil {
		onTorrents(torrents)
	}
}

// setTorrentPaths 把拖入或选中的本地种子文件写入 URL 输入框（每行一个）。
func (f *addTaskForm) setTorrentPaths(paths []string) bool {
	torrents := filterTorrentPaths(paths)
	if len(torrents) == 0 {
		return false
	}
	f.url.Set(strings.Join(torrents, "\n"))
	return true
}

// normalizeTorrentSource 把本地种子路径转成绝对路径；网络 URL 与磁力链接
// 保持原样，避免改变其已有行为。
func normalizeTorrentSource(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !urlkind.IsBitTorrent(trimmed) {
		return trimmed
	}
	if local, ok := urlkind.LocalPath(trimmed); ok {
		if abs, err := filepath.Abs(local); err == nil {
			return abs
		}
		return local
	}
	return trimmed
}

// btFilesField 构造 BT 文件区的动态内容：解析中 / 文件列表（多文件可勾选）/
// 解析失败时退回手动填写路径。文件列表只在状态切换时重建，勾选由各行
// 自己的信号驱动，不会因为勾选而重建整个列表。
func (f *addTaskForm) btFilesField() {
	ui.DynamicOn(f.btPreview.Get, func(st btPreviewState) {
		switch st {
		case btPreviewLoading:
			ui.Text(locales.AddTaskBtPreviewLoading()).
				Style(s.TextColor(s.Palette.TextMuted))
		case btPreviewReady:
			opts := f.btFileOpts.Peek()
			if len(opts) == 1 {
				o := opts[0]
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text(o.path).
						Style(s.FontSize(12), s.Grow(1), s.SingleLine(true))
					ui.Text(formatBytes(o.length)).
						Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
				})
				return
			}
			var total int64
			for _, o := range opts {
				if o.length > 0 {
					total += o.length
				}
			}
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(locales.AddTaskBtPreviewSummary(strconv.Itoa(len(opts)), formatBytes(total))).
					Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.SingleLine(true))
				ui.Button(locales.AddTaskBtSelectAll()).OnClick(func() { f.setAllBTFiles(true) })
				ui.Button(locales.AddTaskBtSelectNone()).OnClick(func() { f.setAllBTFiles(false) })
			})
			ui.ScrollView().Style(s.Height(132), s.MinWidth(320)).Children(func() {
				ui.Column().Style(s.Gap(4)).Children(func() {
					ui.For(opts, func(o *btFileOption) string { return o.path }, func(o *btFileOption) {
						ui.Checkbox(o.checked, o.label())
					})
				})
			})
		case btPreviewUnavailable:
			ui.Text(locales.AddTaskBtPreviewUnavailable()).
				Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.TextArea(f.btFiles).
				Placeholder(locales.AddTaskBtFilesPlaceholder()).
				Lines(2, 4)
		default:
			ui.Text(locales.AddTaskBtPreviewLoading()).
				Style(s.TextColor(s.Palette.TextMuted))
		}
	})
}

// setAllBTFiles 全选/全不选预览到的种子文件。
func (f *addTaskForm) setAllBTFiles(on bool) {
	for _, o := range f.btFileOpts.Peek() {
		o.checked.Set(on)
	}
}

// resetBTPreview 清除旧 URL 的种子预览（切到非 BT / 批量 / 新 URL 时）。
func (f *addTaskForm) resetBTPreview() {
	f.btFileOpts.Set(nil)
	f.btPreview.Set(btPreviewIdle)
}

// setBTPreviewLoading 标记正在解析当前 BT 源的文件列表，并清掉旧列表。
func (f *addTaskForm) setBTPreviewLoading() {
	f.btFileOpts.Set(nil)
	f.btPreview.Set(btPreviewLoading)
}

// applyBTProbe 用一次 Probe 结果刷新 BT 文件预览状态。
func (f *addTaskForm) applyBTProbe(rawURL string, info *api.ProbeResult, err error) {
	if !urlkind.IsBitTorrent(rawURL) {
		f.resetBTPreview()
		return
	}
	if err != nil || info == nil || len(info.BTFiles) == 0 {
		f.btFileOpts.Set(nil)
		f.btPreview.Set(btPreviewUnavailable)
		return
	}
	opts := make([]*btFileOption, 0, len(info.BTFiles))
	for _, bf := range info.BTFiles {
		path := strings.TrimSpace(bf.Path)
		if path == "" {
			continue
		}
		opts = append(opts, &btFileOption{
			path:    path,
			length:  bf.Length,
			checked: ui.NewSignal(true),
		})
	}
	if len(opts) == 0 {
		f.btFileOpts.Set(nil)
		f.btPreview.Set(btPreviewUnavailable)
		return
	}
	f.btFileOpts.Set(opts)
	f.btPreview.Set(btPreviewReady)
}

// selectedBTFiles 取本次提交的选择性下载文件列表。
//
//   - 预览就绪且多文件：按勾选结果；全部勾选或只勾一个文件时返回 nil
//     （传空表示下载种子内全部文件）；一个都没勾返回错误。
//   - 预览不可用（如磁力链接没解析出元数据）：退回手动输入的路径列表。
func (f *addTaskForm) selectedBTFiles() ([]string, error) {
	if f.btPreview.Peek() == btPreviewReady {
		opts := f.btFileOpts.Peek()
		if len(opts) <= 1 {
			return nil, nil
		}
		chosen := make([]string, 0, len(opts))
		for _, o := range opts {
			if o.checked.Peek() {
				chosen = append(chosen, o.path)
			}
		}
		if len(chosen) == 0 {
			return nil, fmt.Errorf("%s", locales.AddTaskBtFilesRequired())
		}
		if len(chosen) == len(opts) {
			return nil, nil
		}
		return chosen, nil
	}
	return parseBTFiles(f.btFiles.Peek()), nil
}

// updateFromURL 根据 URL 形态切换保存路径语义并推导默认值。
//
// 它在编辑事件、Watch 的 apply 与探测结果回填时运行,因此对其它信号的
// 读取一律用 Peek——避免把「读」也算成依赖而反复触发 Watch。
func (f *addTaskForm) updateFromURL(rawURL string) {
	urls := parseDownloadURLs(rawURL)
	if len(urls) > 1 {
		f.isDir.Set(true)
		f.btHint.Set(false)
		f.showMirrors.Set(false)
		f.showBT.Set(false)
		f.resetBTPreview()
		nextDefault := GlobalSettings.DefaultSaveDir
		// 单任务输入框表示文件路径；切到批量后改为目录。若用户此前
		// 手选过文件，保留它所在的目录而不是把文件名当成目录名。
		if current := strings.TrimSpace(f.savePath.Peek()); current != "" && current != f.autoPath.Peek() {
			if dir := filepath.Dir(current); dir != "" && dir != "." {
				nextDefault = dir
			}
		}
		f.savePath.Set(nextDefault)
		f.autoPath.Set(nextDefault)
		f.sizeText.Set(locales.AddTaskMultiple(strconv.Itoa(len(urls))))
		return
	}
	if len(urls) == 1 {
		rawURL = urls[0]
	}
	nextDefault := filepath.Join(GlobalSettings.DefaultSaveDir, f.defaultName)
	if urlkind.IsBitTorrent(rawURL) {
		// BT 任务的保存路径是「任务目录」:磁力链接用 dn 参数
		// (没有则 infohash 前缀),.torrent 用去掉后缀的文件名。
		f.isDir.Set(true)
		f.btHint.Set(true)
		f.showMirrors.Set(false)
		f.showBT.Set(true)
		f.setBTPreviewLoading()
		dirName := urlkind.BittorrentDefaultDir(rawURL)
		if dirName == "" {
			dirName = "bt-task"
		}
		nextDefault = filepath.Join(GlobalSettings.DefaultSaveDir, dirName)
	} else {
		f.isDir.Set(false)
		f.btHint.Set(false)
		f.showMirrors.Set(true)
		f.showBT.Set(false)
		f.resetBTPreview()
		if name := urlkind.Filename(rawURL); name != "" {
			nextDefault = filepath.Join(GlobalSettings.DefaultSaveDir, name)
		}
	}
	// 只在「用户没改过推导值」时刷新保存路径:否则手动选择会被 URL
	// 的每次键入覆盖掉。
	if cur := f.savePath.Peek(); cur == "" || cur == f.autoPath.Peek() {
		f.savePath.Set(nextDefault)
	}
	f.autoPath.Set(nextDefault)
}

// probeMetadata 在后台探测 URL 对应的文件大小与服务端建议名。失败时静默；
// 服务端给出的 Content-Disposition 文件名比 URL 路径更权威，但只在
// 用户没有手动改过保存路径时回填。
func (f *addTaskForm) probeMetadata(rawURL string, seq uint64) {
	isBT := urlkind.IsBitTorrent(rawURL)
	probeURL := normalizeTorrentSource(rawURL)
	go func() {
		info, perr := f.svc.Probe(probeURL)
		f.post(func() {
			if perr != nil || info == nil {
				if f.probe.IsCurrent(seq) {
					f.sizeText.Set("")
					if isBT {
						f.applyBTProbe(rawURL, nil, perr)
					}
				}
				return
			}
			if !f.probe.IsCurrent(seq) {
				// 早先发起的探测可能回来得更晚,不能让它把预览覆盖成旧值。
				return
			}
			if info.TotalSize > 0 {
				f.sizeText.Set(formatBytes(info.TotalSize))
			} else {
				f.sizeText.Set("")
			}
			if isBT {
				f.applyBTProbe(rawURL, info, nil)
			}
			if name := urlkind.SanitizeFilename(info.Filename); name != "" && !isBT {
				nextDefault := filepath.Join(GlobalSettings.DefaultSaveDir, name)
				if cur := f.savePath.Peek(); cur == "" || cur == f.autoPath.Peek() {
					f.savePath.Set(nextDefault)
				}
				f.autoPath.Set(nextDefault)
			}
		})
	}()
}

// close 关闭对话框窗口（若已创建）。
func (f *addTaskForm) close() {
	if f.win != nil {
		f.win.Close()
	}
}

// post 把信号写入排到窗口的主线程上:信号属于主线程,后台协程（探测、
// 文件夹选择、批量提交）不能直接 Set。窗口还没建好时静默丢弃。
func (f *addTaskForm) post(fn func()) {
	if f.postHook != nil {
		f.postHook(fn)
		return
	}
	if f.win == nil {
		return
	}
	f.win.Update(fn)
}

// startDownload 是「开始下载」：校验 + 创建任务 + 关闭窗口。
func (f *addTaskForm) startDownload() {
	// 第一次提交后立刻上闩并禁用按钮:回车与按钮点击可能在同一帧内
	// 排队到达,仅靠关窗去重会在关闭后继续执行并创建重复任务。
	// 失败时恢复,允许用户修正后重试。
	if !f.submitLatch.CompareAndSwap(false, true) {
		return
	}
	release := func() {
		f.submitLatch.Store(false)
		f.submitting.Set(false)
	}
	f.submitting.Set(true)

	if err := notEmptyValidator()(strings.TrimSpace(f.url.Peek())); err != nil {
		f.touched.Set(true)
		release()
		showError(f.parent, err)
		return
	}
	urls := parseDownloadURLs(f.url.Peek())
	savePath := strings.TrimSpace(f.savePath.Peek())
	if len(urls) == 0 || savePath == "" {
		// 明确提示必填,而不是静默返回。
		f.touched.Set(true)
		release()
		showError(f.parent, errEmpty)
		return
	}
	scheduledStart, scheduledStop, err := parseTaskScheduleFields(
		f.scheduleStart.Peek(), f.scheduleStop.Peek(), time.Now())
	if err != nil {
		release()
		showError(f.parent, err)
		return
	}
	downloadLimitKiB, err := parseTaskLimitKiB(f.downloadLimit.Peek())
	if err != nil {
		release()
		showError(f.parent, err)
		return
	}
	uploadLimitKiB, err := parseTaskLimitKiB(f.uploadLimit.Peek())
	if err != nil {
		release()
		showError(f.parent, err)
		return
	}
	directory := len(urls) > 1 || savePath == GlobalSettings.DefaultSaveDir

	// UA / Cookies 已在构造表单时预填好（预填凭据优先，否则用 GlobalSettings），
	// 提交时以用户在输入框里编辑后的值为准。信号必须在 UI 线程上取快照后再传给
	// 后台协程，避免与主线程重绘产生数据竞争。
	taskAuth := api.AuthOptions{
		UserAgent:          strings.TrimSpace(f.userAgent.Peek()),
		Cookies:            strings.TrimSpace(f.cookies.Peek()),
		Username:           strings.TrimSpace(f.username.Peek()),
		Password:           f.password.Peek(),
		Referer:            strings.TrimSpace(f.referer.Peek()),
		Headers:            f.headers.Peek(),
		InsecureSkipVerify: f.insecureSkip.Peek(),
	}
	threads := GlobalSettings.DefaultThreads
	minChunk := GlobalSettings.MinChunkSize
	total := len(urls)
	// 镜像只对单条非 BT 任务生效；批量或 BT 任务忽略隐藏字段里的残留内容。
	var mirrors []string
	if len(urls) == 1 && !urlkind.IsBitTorrent(urls[0]) {
		mirrors = parseMirrorURLs(f.mirrors.Peek())
	}
	// BT 任务级选项同样只对单条 BT 链接生效。
	var btSequential bool
	var btFiles []string
	if len(urls) == 1 && urlkind.IsBitTorrent(urls[0]) {
		btSequential = f.btSequential.Peek()
		var berr error
		btFiles, berr = f.selectedBTFiles()
		if berr != nil {
			release()
			showError(f.parent, berr)
			return
		}
	}
	// 优先级信号也必须在主线程快照：submit 在后台协程执行时直接读
	// ui.Signal 会与主线程重绘产生数据竞争。
	priority := addTaskPriorityValue(f.priority.Get())
	group := strings.TrimSpace(f.group.Peek())
	// 设置了定时开始时由计划接管启动时机，不立即 Start。
	startNow := f.startNow.Peek() && scheduledStart.IsZero()
	svc := f.svc

	// 每条链接都要 AddTask + Start 两次阻塞往返。批量粘贴几十条时
	// 放在 UI 线程上窗口会整段无响应（单条失败还要等满 30s 超时），
	// 所以提交整体移到后台，用状态行报告进度，结束时再关窗或报错。
	submit := func() {
		// 后台协程只能通过窗口把写入投递回主线程;测试里（asyncTaskSubmit
		// 为 false）提交本来就在调用协程上,就地改信号即可。
		commit := func(fn func()) {
			if asyncTaskSubmit {
				f.post(fn)
			} else {
				fn()
			}
		}
		usedPaths := make(map[string]struct{}, len(urls))
		var failures []string
		var failedURLs []string
		existing, listErr := svc.List(api.FilterAll, api.SortCreatedDesc)
		if listErr != nil {
			existing = nil
		}
		for i, rawURL := range urls {
			rawURL = normalizeTorrentSource(rawURL)
			urlAuth := taskAuth
			rawURL, urlAuth = extractEmbeddedURLAuth(rawURL, urlAuth)
			done := i + 1
			commit(func() {
				f.submitText.Set(locales.AddTaskSubmitting(strconv.Itoa(done), strconv.Itoa(total)))
				f.submitShown.Set(true)
			})
			if dup := findDuplicateTask(existing, rawURL); dup != nil {
				switch promptDuplicateAction(f.parent, rawURL, displayName(dup)) {
				case duplicateSkip:
					continue
				case duplicateResume:
					switch dup.Status {
					case api.StatusPaused, api.StatusFailed, api.StatusFileLost:
						if err := svc.Start(dup.ID); err != nil {
							failures = append(failures, fmt.Sprintf("%s: %v", rawURL, err))
							failedURLs = append(failedURLs, rawURL)
						}
					}
					continue
				case duplicateOverwrite:
					if err := svc.Delete(dup.ID, true); err != nil {
						failures = append(failures, fmt.Sprintf("%s: %v", rawURL, err))
						failedURLs = append(failedURLs, rawURL)
						continue
					}
					// 从现有列表移除，避免同批后续再次命中已删除任务。
					filtered := existing[:0]
					for _, tk := range existing {
						if tk != nil && tk.ID != dup.ID {
							filtered = append(filtered, tk)
						}
					}
					existing = filtered
				}
			}
			kind, _ := urlkind.DetectKind(rawURL, "")
			taskPath := savePath
			if directory {
				taskPath = batchTaskBasePath(rawURL, savePath)
				if _, used := usedPaths[taskPath]; used {
					taskPath = uniquePathNotIn(taskPath, usedPaths)
				}
			}
			if downloadPathExists(taskPath) {
				isDir := downloadPathIsDir(taskPath)
				switch promptFileConflictAction(f.parent, taskPath, isDir) {
				case fileConflictSkip:
					continue
				case fileConflictOverwrite:
					if isDir {
						taskPath = uniquePathNotIn(taskPath, usedPaths)
					} else if rerr := removeDownloadTarget(taskPath); rerr != nil {
						failures = append(failures, fmt.Sprintf("%s: %v", rawURL, rerr))
						failedURLs = append(failedURLs, rawURL)
						continue
					}
				default:
					taskPath = uniquePathNotIn(taskPath, usedPaths)
				}
			}
			usedPaths[taskPath] = struct{}{}
			tk, err := svc.AddTask(api.AddTaskInput{
				URL:              rawURL,
				SavePath:         taskPath,
				Protocol:         kind,
				ChunkCount:       threads,
				MinChunkSize:     minChunk,
				Priority:         priority,
				Mirrors:          mirrors,
				BTSequential:     btSequential,
				BTFiles:          btFiles,
				Auth:             urlAuth,
				ScheduledStartAt: scheduledStart,
				ScheduledStopAt:  scheduledStop,
				Group:            group,
				DownloadLimitKiB: downloadLimitKiB,
				UploadLimitKiB:   uploadLimitKiB,
			})
			if err == nil && tk != nil && startNow {
				err = svc.Start(tk.ID)
			}
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", rawURL, err))
				failedURLs = append(failedURLs, rawURL)
				continue
			}
			if tk != nil {
				existing = append(existing, tk)
			}
		}
		if len(failures) > 0 {
			commit(func() {
				f.submitShown.Set(false)
				release()
				f.touched.Set(true)
				// 失败的链接留在输入框里,用户可以直接重试。
				f.url.Set(strings.Join(failedURLs, "\n"))
			})
			showError(f.parent, fmt.Errorf("%s", strings.Join(failures, "\n")))
			return
		}
		commit(func() {
			f.submitShown.Set(false)
			f.close()
		})
	}
	if asyncTaskSubmit {
		go submit()
		return
	}
	// 测试路径：就地提交，语义与后台一致。
	submit()
}

// showAddTaskDialogWithPreset 是 showAddTaskDialog 的内部实现。
// preset 仅在窗口构造时被读取,运行期间用户对 URL 的修改不会被覆盖。
// preset.Name 仅在用户未自定义保存路径时参与文件名推导。
func showAddTaskDialogWithPreset(parent *mygo.Window, svc rpc.Client, preset addTaskPreset) {
	f := newAddTaskForm(parent, svc, preset)
	f.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     locales.AddTaskWindowTitle(),
		Width:     640,
		Height:    540,
		MinWidth:  520,
		MinHeight: 220,
		Content:   ui.View(f.view),
	})
	// 对话框关了就不该再探测:停掉待触发的定时器,已经发出的探测
	// 回来后也只会更新一个没人看的信号。
	f.win.OnClosed(func() {
		f.probe.Stop()
	})
	f.win.OnFileDrop(func(e *mygo.FileDropEvent) {
		if e == nil || len(e.Paths) == 0 {
			return
		}
		paths := append([]string(nil), e.Paths...)
		handleDroppedPaths(paths, func(torrents []string) {
			f.post(func() { f.setTorrentPaths(torrents) })
		}, func() {
			f.post(func() { showError(f.parent, errors.New(locales.DropTorrentOnly())) })
		})
	})
	f.win.Show()

	// 预设 URL 的首次探测:视图只会在窗口显示时运行一次,Watch 只响应
	// 后续变化,所以这里显式触发一次。
	if urls := parseDownloadURLs(preset.URL); len(urls) == 1 {
		f.probe.Trigger(func(seq uint64) { f.probeMetadata(urls[0], seq) })
	}
}

// notEmptyValidator 返回「必填」校验函数:空字符串返回 errEmpty。
func notEmptyValidator() func(string) error {
	return func(v string) error {
		if v == "" {
			return errEmpty
		}
		return nil
	}
}

// extractEmbeddedURLAuth 解析 URL 中的 user:pass@ 凭据并写入认证选项，
// 同时从保存的 URL 中移除 userinfo 避免凭据留在任务记录与日志里。
// 显式填写的用户名/密码优先于 URL 内嵌凭据。
func extractEmbeddedURLAuth(rawURL string, auth api.AuthOptions) (string, api.AuthOptions) {
	u, err := url.Parse(rawURL)
	if err != nil || u.User == nil {
		return rawURL, auth
	}
	if auth.Username == "" && auth.Password == "" {
		auth.Username = u.User.Username()
		auth.Password, _ = u.User.Password()
	}
	u.User = nil
	return u.String(), auth
}

// parseDownloadURLs 支持一次粘贴多行链接，过滤空行并去重。重复链接
// 不应在一次批量提交中创建两个完全相同的任务。
func parseDownloadURLs(raw string) []string {
	seen := make(map[string]struct{})
	var urls []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, ok := seen[line]; ok {
			continue
		}
		seen[line] = struct{}{}
		urls = append(urls, line)
	}
	return urls
}

// parseMirrorURLs 解析镜像输入框：支持每行一个或逗号/空白分隔，去空并
// 按出现顺序去重。最终仍由服务端做协议/URL 校验。
func parseMirrorURLs(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case '\n', '\r', '\t', ',', ' ', ';':
			return true
		}
		return false
	})
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

// parseBTFiles 解析 BT 选择性下载文件列表：支持每行一个或逗号/分号
// 分隔，去掉空项与重复项；最终由服务端校验路径是否合法。
func parseBTFiles(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case '\n', '\r', '\t', ',', ';':
			return true
		}
		return false
	})
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

func batchTaskPath(rawURL, directory string, used map[string]struct{}) string {
	var name string
	if urlkind.IsBitTorrent(rawURL) {
		name = urlkind.BittorrentDefaultDir(rawURL)
	} else {
		name = urlkind.Filename(rawURL)
	}
	if name == "" || name == "." || name == "/" {
		name = "download.bin"
	}
	candidate := uniqueSavePath(filepath.Join(directory, name))
	if _, exists := used[candidate]; !exists {
		return candidate
	}
	stem, ext := splitExt(name)
	for n := 1; n < 10000; n++ {
		candidate = filepath.Join(directory, stem+"("+strconv.Itoa(n)+")"+ext)
		if _, exists := used[candidate]; !exists && !downloadPathExists(candidate) {
			return candidate
		}
	}
	return filepath.Join(directory, name)
}

// duplicateAction 是发现已有相同任务时用户选择的处理方式。
type duplicateAction int

const (
	duplicateSkip duplicateAction = iota
	duplicateResume
	duplicateOverwrite
)

// fileConflictAction 是保存路径已存在时用户选择的处理方式。
type fileConflictAction int

const (
	fileConflictRename fileConflictAction = iota
	fileConflictOverwrite
	fileConflictSkip
)

// 抽成变量便于测试替换原生对话框。
var promptDuplicateAction = defaultPromptDuplicateAction
var promptFileConflictAction = defaultPromptFileConflictAction

func defaultPromptDuplicateAction(parent *mygo.Window, _ string, existingName string) duplicateAction {
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:             parent,
		Type:               mygo.MessageQuestion,
		Title:              locales.AddTaskDuplicateTitle(),
		Message:            locales.AddTaskDuplicateMessage(existingName),
		Buttons:            []string{locales.AddTaskDuplicateResumeBtn(), locales.AddTaskDuplicateOverwriteBtn(), locales.AddTaskDuplicateSkipBtn()},
		DefaultButton:      0,
		CancelButton:       2,
		DestructiveButtons: []int{1},
	})
	if err != nil {
		return duplicateSkip
	}
	switch res.Button {
	case 0:
		return duplicateResume
	case 1:
		return duplicateOverwrite
	default:
		return duplicateSkip
	}
}

func defaultPromptFileConflictAction(parent *mygo.Window, path string, isDir bool) fileConflictAction {
	buttons := []string{locales.AddTaskFileConflictRenameBtn(), locales.AddTaskFileConflictSkipBtn()}
	actions := []fileConflictAction{fileConflictRename, fileConflictSkip}
	destructive := []int(nil)
	if !isDir {
		buttons = []string{locales.AddTaskFileConflictRenameBtn(), locales.AddTaskFileConflictOverwriteBtn(), locales.AddTaskFileConflictSkipBtn()}
		actions = []fileConflictAction{fileConflictRename, fileConflictOverwrite, fileConflictSkip}
		destructive = []int{1}
	}
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:             parent,
		Type:               mygo.MessageWarning,
		Title:              locales.AddTaskFileExistsTitle(),
		Message:            locales.AddTaskFileExistsMessage(path),
		Buttons:            buttons,
		DefaultButton:      0,
		CancelButton:       len(buttons) - 1,
		DestructiveButtons: destructive,
	})
	if err != nil {
		return fileConflictRename
	}
	if res.Button < 0 || res.Button >= len(actions) {
		return fileConflictSkip
	}
	return actions[res.Button]
}

// findDuplicateTask 在已有任务里查找同 URL 或同 infohash 的任务。
func findDuplicateTask(tasks []*api.Task, rawURL string) *api.Task {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return nil
	}
	ih := strings.ToLower(urlkind.MagnetInfoHash(raw))
	for _, tk := range tasks {
		if tk == nil {
			continue
		}
		if strings.TrimSpace(tk.URL) == raw {
			return tk
		}
		if ih != "" {
			if other := strings.ToLower(urlkind.MagnetInfoHash(tk.URL)); other == ih {
				return tk
			}
		}
	}
	return nil
}

func downloadPathIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// removeDownloadTarget 删除已存在的目标文件与残留 .part，供覆盖选项使用。
func removeDownloadTarget(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(path + ".part"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// batchTaskBasePath 返回批量任务的基础保存路径（不自动改名）。
func batchTaskBasePath(rawURL, directory string) string {
	var name string
	if urlkind.IsBitTorrent(rawURL) {
		name = urlkind.BittorrentDefaultDir(rawURL)
	} else {
		name = urlkind.Filename(rawURL)
	}
	if name == "" || name == "." || name == "/" {
		name = "download.bin"
	}
	return filepath.Join(directory, name)
}

// uniquePathNotIn 返回既不存在于 used 中也不存在于磁盘上的唯一路径。
func uniquePathNotIn(path string, used map[string]struct{}) string {
	if _, exists := used[path]; !exists && !downloadPathExists(path) {
		return path
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	stem, ext := splitExt(base)
	start := 1
	if m := uniqueSuffixRegex.FindStringSubmatch(stem); m != nil {
		if n, err := strconv.Atoi(m[3]); err == nil {
			start = n + 1
			stem = m[1]
		}
	}
	for n := start; n < 10000; n++ {
		candidate := filepath.Join(dir, stem+"("+strconv.Itoa(n)+")"+ext)
		if _, exists := used[candidate]; !exists && !downloadPathExists(candidate) {
			return candidate
		}
	}
	return path
}

// asyncTaskSubmit 控制「开始下载」是否在后台协程里逐条提交。
//
// 生产环境始终为 true：批量链接要逐条 AddTask + Start，每条都是一次
// 阻塞往返，放在 UI 线程上窗口会整段无响应。测试里关掉它，提交就会
// 在调用者的协程上完成，断言不必等待后台协程。
var asyncTaskSubmit = true

// errEmpty 在每次 Error() 时取当前语言的翻译——切语言后下一次校验
// 失败就会用新语言的「必填」措辞显示,无需重建对话框。
var errEmpty = errEmptyField{}

type errEmptyField struct{}

func (errEmptyField) Error() string { return locales.AddTaskRequired() }

// addTaskPriorityValue 把优先级下拉框的本地化标签映射回 0/1/2。
func addTaskPriorityValue(label string) int {
	switch label {
	case locales.AddTaskPriorityUrgent():
		return 2
	case locales.AddTaskPriorityHigh():
		return 1
	default:
		return 0
	}
}
