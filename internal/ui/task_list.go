// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strconv"
	"strings"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/locales"
)

// taskList 是右侧显示下载队列的面板。
//
// mygo 版与 Fyne 版的结构差别：这里不再持有控件，只持有**状态**。
// 条目集合放在 items 信号里（ui.List 跟着它），每行的可变字段放在
// rowMap 里的 taskRowSignals 里（见 task_row.go）。视图函数 view() 只在
// 窗口显示时跑一次。
type taskList struct {
	svc rpc.Client
	// filter 只保存状态筛选值（all/pending/...）；groupFilter 独立保存
	// 分组筛选值（all 或 group:<组名>），两者可叠加生效。
	filter      *ui.Signal[string]
	groupFilter *ui.Signal[string]
	searchQ     *ui.Signal[string]

	// items 是 ui.List 跟随的条目信号。只在集合/顺序真的变化时才 Set：
	// 进度事件只改对应行的信号，不碰它，避免整表重建。
	items *ui.Signal[[]*api.Task]

	// 表头与空状态的文案放在信号里，切换语言时只写信号。
	headerName     *ui.Signal[string]
	headerPriority *ui.Signal[string]
	headerSize     *ui.Signal[string]
	headerStatus   *ui.Signal[string]
	emptyText      *ui.Signal[string]
	showEmpty      *ui.Signal[bool]

	// 搜索命中数：搜索框非空且结果就绪时显示「N 个结果」。
	searchCount     *ui.Signal[string]
	showSearchCount *ui.Signal[bool]

	// 正在为当前过滤条件取数、且还没有可用快照时显示加载态，
	// 避免切换筛选/搜索时列表整块空白。
	showLoading *ui.Signal[bool]

	// 取数失败时显示错误条与重试按钮，而不是把它伪装成空列表。
	showLoadError *ui.Signal[bool]
	loadErrorText *ui.Signal[string]

	// post 把后台协程的写信号动作投递到主线程。mygo 的信号只能在主线程
	// 写，取数循环跑在自己的 goroutine 上，发布必须经它。
	// 无头测试里没有窗口，它就是就地执行，行为与之前一致。
	post func(func())

	// rowMap 将 taskID 映射到该行的信号容器，以便 O(1) 地派发事件。
	// ui.List 的行视图可能被重建，但信号容器按任务 ID 复用，状态不丢。
	rowMu  sync.Mutex
	rowMap map[string]*taskRowSignals

	// cacheMu 保护过滤结果缓存。空状态判断、事件打补丁都会查询过滤结果，
	// 没有缓存时每一步都要走一次 svc.List（阻塞调用，最长 30s 超时）。
	cacheMu    sync.Mutex
	cache      []*api.Task
	cacheKey   string
	cacheValid bool
	cacheErr   error

	// cacheGen 是缓存版本：就地修改（状态事件）或整体失效（集合变化）
	// 时递增。后台取数若在取数期间发现版本变了，说明结果已过期，丢弃
	// 后重新取一轮，避免把旧快照盖到新状态上。
	cacheGen uint64

	// onSortChange 在用户点击表头切换排序后回调，用于把新排序持久化。
	onSortChange func(api.TaskSort)

	// 后台取数的单飞状态：fetching 表示已有一个取数协程在跑，
	// fetchWant 是最近一次请求的过滤键。
	fetching  bool
	fetchWant string

	// closed 在窗口关闭后置位：后台取数不再发布结果，避免应用退出后
	// 还往已销毁的界面写数据。
	closed bool
}

// newTaskList 只建立状态，不创建任何元素（元素必须由视图函数创建）。
// groupFilter 可选：传入后与状态筛选独立组合；不传时兼容把 group: 前缀
// 放在 filter 里的旧用法。
func newTaskList(svc rpc.Client, filter *ui.Signal[string], groupFilter ...*ui.Signal[string]) *taskList {
	var gf *ui.Signal[string]
	if len(groupFilter) > 0 {
		gf = groupFilter[0]
	}
	return &taskList{
		svc:             svc,
		filter:          filter,
		groupFilter:     gf,
		searchQ:         ui.NewSignal(""),
		items:           ui.NewSignalFunc([]*api.Task(nil), nil),
		headerName:      ui.NewSignal(""),
		headerPriority:  ui.NewSignal(""),
		headerSize:      ui.NewSignal(""),
		headerStatus:    ui.NewSignal(""),
		emptyText:       ui.NewSignal(""),
		showEmpty:       ui.NewSignal(false),
		searchCount:     ui.NewSignal(""),
		showSearchCount: ui.NewSignal(false),
		showLoading:     ui.NewSignal(false),
		showLoadError:   ui.NewSignal(false),
		loadErrorText:   ui.NewSignal(""),
		post:            postMain,
		rowMap:          map[string]*taskRowSignals{},
	}
}

// view 组装任务列表面板：表头行 + 虚拟化列表 + 空状态。
// 必须在一个视图函数里调用。
func (tl *taskList) view() {
	ui.Column().Style(s.Of(s.Gap(0), s.Grow(1), s.Width(s.Fill))).Children(func() {
		// 表头：列顺序与任务行第一行保持一致（名称 / 优先级 / 大小 / 状态）。
		ui.Row().Style(s.Of(s.Gap(8), s.Padding(s.Pad(8, 12)), s.Align(s.Center))).Children(func() {
			ui.Text(func() string { return tl.headerName.Get() }).
				Style(s.Of(s.Grow(1), s.FontWeight(s.Bold))).
				OnClick(func() { tl.toggleSort(tl.headerNameSort()) })
			ui.Text(func() string { return tl.headerPriority.Get() }).
				Style(s.Of(s.FontWeight(s.Bold), s.NoWrap(true), s.MinWidth(taskPriorityColWidth)))
			ui.Text(func() string { return tl.headerSize.Get() }).
				Style(s.Of(s.FontWeight(s.Bold), s.NoWrap(true)))
			ui.Text(func() string { return tl.headerStatus.Get() }).
				Style(s.Of(s.FontWeight(s.Bold), s.NoWrap(true)))
		})
		ui.Divider()
		// 取数失败：错误条 + 重试入口，避免把「连不上引擎」显示成「暂无任务」。
		ui.Show(func() bool { return tl.showLoadError.Get() }, func() {
			ui.Row().Style(s.Of(s.Gap(8), s.Padding(s.Pad(8, 12)), s.Align(s.Center))).Children(func() {
				ui.Text(func() string { return tl.loadErrorText.Get() }).
					Style(s.Of(s.Grow(1), s.TextColor(s.Palette.Danger), s.SingleLine(true)))
				ui.Button(locales.CommonRetry()).OnClick(func() { tl.retry() })
			})
		})
		// 加载态 / 空状态 / 列表三选一：取数还没回来时显示加载中，
		// 不显示「暂无任务」，也不让列表整块空白。
		ui.Show(func() bool { return tl.showLoading.Get() }, func() {
			ui.Row().Style(s.Of(s.Grow(1), s.Justify(s.Center), s.Align(s.Center))).Children(func() {
				ui.Column().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Spinner().Label(locales.TaskListLoading())
					ui.Text(locales.TaskListLoading()).
						Style(s.TextColor(s.Palette.TextMuted))
				})
			})
		}, func() {
			ui.Show(func() bool { return tl.showEmpty.Get() }, func() {
				ui.Row().Style(s.Of(s.Grow(1), s.Justify(s.Center), s.Align(s.Center))).Children(func() {
					ui.Text(func() string { return tl.emptyText.Get() }).
						Style(s.TextColor(s.Palette.TextMuted))
				})
			}, func() {
				ui.List(tl.items, func(t *api.Task) string { return t.ID }, func(t *api.Task, _ ui.ListRow) {
					buildTaskRow(tl.rowFor(t))
				}).
					RowLabel(func(t *api.Task) string {
						if t == nil {
							return ""
						}
						return displayName(t)
					}).
					OnActivate(func(t *api.Task) {
						if t != nil {
							showChunkDetails(t, tl.svc, globalWin)
						}
					}).Style(s.Grow(1))
			})
		})
	})
}

// rowFor 返回该任务的行状态容器，没有就建一个。
//
// 它由 ui.List 的行回调调用，处在"只能读不能写"的上下文里：所以这里**不写
// 任何信号**，新行直接用算好的初始值构造（见 newTaskRowSignals）。后续的
// 更新一律由 onEvent 在事件处理器里做。
func (tl *taskList) rowFor(t *api.Task) *taskRowSignals {
	tl.rowMu.Lock()
	defer tl.rowMu.Unlock()
	if row, ok := tl.rowMap[t.ID]; ok {
		return row
	}
	row := newTaskRowSignals(t, tl.svc)
	row.search = tl.searchQ
	tl.rowMap[t.ID] = row
	return row
}

// rowOf 只查询已有行，不创建。
func (tl *taskList) rowOf(taskID string) (*taskRowSignals, bool) {
	tl.rowMu.Lock()
	row, ok := tl.rowMap[taskID]
	tl.rowMu.Unlock()
	return row, ok
}

// statusFilterVal 返回当前状态筛选值；filter 里若混入分组 ID 则归一为全量状态。
func (tl *taskList) statusFilterVal() string {
	if tl.filter == nil {
		return string(api.FilterAll)
	}
	fv := tl.filter.Peek()
	if fv == "" || isGroupFilter(fv) {
		return string(api.FilterAll)
	}
	return fv
}

// groupFilterVal 返回分组筛选的组名与是否启用分组过滤（空组名 + true 表示「未分组」）。
func (tl *taskList) groupFilterVal() (string, bool) {
	if tl.groupFilter != nil {
		gv := tl.groupFilter.Peek()
		if gv == "" || gv == filterAll {
			return "", false
		}
		if g, ok := groupFilterName(gv); ok {
			return g, true
		}
		return strings.TrimSpace(gv), true
	}
	// 兼容未传 groupFilter 信号的旧调用方（把 group: 放在 filter 里）。
	if tl.filter != nil {
		return groupFilterName(tl.filter.Peek())
	}
	return "", false
}

// groupFilterKeyPart 把分组筛选编码进 filterKey 的一段。
func (tl *taskList) groupFilterKeyPart() string {
	if g, ok := tl.groupFilterVal(); ok {
		return groupFilterID(g)
	}
	return ""
}

// filterKey 返回过滤条件的组合键：状态筛选 + 分组筛选 + 排序 + 搜索文本。
func (tl *taskList) filterKey() string {
	return tl.statusFilterVal() + "\x00" + tl.groupFilterKeyPart() + "\x00" +
		string(GlobalSettings.TaskSort) + "\x00" + tl.searchQ.Peek()
}

// syncListFetch 让 filtered() 就地取数，仅供测试使用。
// 生产环境始终为 false。
var syncListFetch bool

// filtered 返回当前过滤条件下的任务快照。
//
// 结果被缓存：状态过滤由业务侧（SQL）完成，搜索框匹配 URL 或保存路径，
// 在内存里完成。只有过滤条件本身变化，或集合发生变化时才会重新调用
// svc.List。
//
// 关键约束：svc.List 是一次阻塞往返（最长 30s），所以这里只读缓存，
// 绝不在渲染路径上等 RPC：缓存过期就先用上一次的快照顶着，同时在后台
// 取数，取完再发布新条目。
func (tl *taskList) filtered() []*api.Task {
	key := tl.filterKey()
	if syncListFetch {
		return tl.loadSync(key)
	}
	tl.cacheMu.Lock()
	if tl.cacheKey == key {
		tasks, valid := tl.cache, tl.cacheValid
		tl.cacheMu.Unlock()
		if valid {
			return tasks
		}
		// 过滤键没变但缓存过期：先显示旧快照，避免列表在数据回来之前闪成空白。
		tl.fetchAsync(key)
		return tasks
	}
	tl.cacheMu.Unlock()
	// 过滤键变了：旧快照属于另一个过滤条件，不能拿来冒充新结果。
	tl.fetchAsync(key)
	return nil
}

// loadSync 是测试专用的同步取数路径，语义与后台取数一致。
func (tl *taskList) loadSync(key string) []*api.Task {
	tl.cacheMu.Lock()
	if tl.cacheValid && tl.cacheKey == key {
		tasks := tl.cache
		tl.cacheMu.Unlock()
		return tasks
	}
	tl.cacheMu.Unlock()

	tasks, err := tl.load(key)

	tl.cacheMu.Lock()
	tl.cache, tl.cacheKey, tl.cacheValid, tl.cacheErr = tasks, key, true, err
	tl.cacheMu.Unlock()
	return tasks
}

// fetchAsync 在后台按 key 取数。单飞 + 最新键优先。
func (tl *taskList) fetchAsync(key string) {
	tl.cacheMu.Lock()
	tl.fetchWant = key
	if tl.fetching {
		tl.cacheMu.Unlock()
		return
	}
	tl.fetching = true
	tl.cacheMu.Unlock()

	go tl.fetchLoop()
}

// fetchLoop 是后台取数协程：取一轮、写回缓存、发布条目，
// 直到没有更新的请求为止。
func (tl *taskList) fetchLoop() {
	for {
		tl.cacheMu.Lock()
		if tl.closed {
			tl.fetching = false
			tl.cacheMu.Unlock()
			return
		}
		key := tl.fetchWant
		gen := tl.cacheGen
		tl.cacheMu.Unlock()

		tasks, err := tl.load(key)

		tl.cacheMu.Lock()
		// 取数期间过滤条件变了，或者缓存被状态事件就地改写过：这一轮
		// 的结果已经过期，丢弃并重取，不能把旧状态盖回去。
		stale := tl.cacheGen != gen || tl.fetchWant != key
		closed := tl.closed
		if !stale {
			tl.cache = tasks
			tl.cacheKey = key
			tl.cacheValid = true
			tl.cacheErr = err
		}
		tl.cacheMu.Unlock()

		if !closed && !stale {
			// 取数在后台协程上,而 items 是主线程所有的信号:发布要投递回去。
			tl.post(tl.publish)
		}
		if stale && !closed {
			continue
		}
		tl.cacheMu.Lock()
		tl.fetching = false
		tl.cacheMu.Unlock()
		return
	}
}

// load 按过滤键取一次任务列表：状态过滤交给业务侧，分组与搜索在本地叠加过滤。
// 取数错误原样返回给调用方，由列表状态区分「空」与「失败」。
func (tl *taskList) load(key string) ([]*api.Task, error) {
	statusVal, groupVal, sortVal, searchVal := splitFilterKey(key)
	statusFilter := api.StatusFilter(statusVal)
	if statusFilter == "" {
		statusFilter = api.FilterAll
	}
	tasks, err := tl.svc.List(statusFilter, api.TaskSort(sortVal))
	if err != nil {
		return nil, err
	}
	if groupVal != "" {
		if groupName, ok := groupFilterName(groupVal); ok {
			tasks = filterByGroup(tasks, groupName)
		}
	}
	return filterBySearch(tasks, strings.ToLower(strings.TrimSpace(searchVal))), nil
}

// splitFilterKey 把 filterKey 拆回四个组成部分（状态、分组、排序、搜索）。
func splitFilterKey(key string) (status, group, sort, search string) {
	parts := strings.SplitN(key, "\x00", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2], parts[3]
}

// publish 把当前快照写进 items 信号，ui.List 据此重建变更的行。
// 只在集合/顺序变化时调用；进度事件不走这里。
func (tl *taskList) publish() {
	tl.cacheMu.Lock()
	closed := tl.closed
	tl.cacheMu.Unlock()
	if closed {
		return
	}
	tasks := tl.filtered()
	tl.items.Set(tasks)
	tl.updateSearchCount(len(tasks))
	tl.refreshLoading()
	tl.refreshEmptyState()
}

// stop 停止后台取数，窗口关闭时调用。
func (tl *taskList) stop() {
	tl.cacheMu.Lock()
	tl.closed = true
	tl.cacheMu.Unlock()
}

// filterBySearch 返回匹配搜索关键字（URL 或保存路径，大小写不敏感）的任务。
// needle 必须已小写化；空关键字匹配所有任务。
func filterBySearch(tasks []*api.Task, needle string) []*api.Task {
	if needle == "" {
		return tasks
	}
	var out []*api.Task
	for _, t := range tasks {
		if matchesSearch(t, needle) {
			out = append(out, t)
		}
	}
	return out
}

// matchesSearch 报告任务是否匹配已小写的搜索关键字。除 URL 与保存路径外，
// 还覆盖文件名、最终重定向地址、错误信息与校验摘要，大小写不敏感。
func matchesSearch(t *api.Task, needle string) bool {
	if t == nil {
		return false
	}
	needle = strings.ToLower(strings.TrimSpace(needle))
	if needle == "" {
		return true
	}
	for _, field := range []string{t.URL, t.SavePath, displayName(t), t.FinalURL, t.ErrorMessage, t.Digest, t.Group} {
		if containsFold(field, needle) {
			return true
		}
	}
	return false
}

func containsFold(s, lowerNeedle string) bool {
	return strings.Contains(strings.ToLower(s), lowerNeedle)
}

// updateSearchCount 刷新搜索命中数展示；无搜索词时隐藏。
func (tl *taskList) updateSearchCount(n int) {
	if strings.TrimSpace(tl.searchQ.Peek()) == "" {
		tl.showSearchCount.Set(false)
		return
	}
	tl.searchCount.Set(locales.MainToolbarSearchResults(strconv.Itoa(n)))
	tl.showSearchCount.Set(true)
}

// invalidate 标记过滤缓存失效：下一次 filtered() 重新向后端取数。
func (tl *taskList) invalidate() {
	tl.cacheMu.Lock()
	tl.cacheValid = false
	tl.cacheGen++
	tl.cacheMu.Unlock()
}

// patchProgress 把进度事件就地写进缓存，不递增版本。
// 进度事件每个 tick 都会来，而且下一拍就会自愈：为了它作废一次在飞的
// 取数只会让界面反复重取。
func (tl *taskList) patchProgress(t *api.Task) bool {
	return tl.patch(t, false)
}

// patchStatus 应用状态事件并递增缓存版本：状态是权威信息，必须保证
// 正在飞行的取数不会用取数开始前的旧快照把它盖回去。
func (tl *taskList) patchStatus(t *api.Task) bool {
	return tl.patch(t, true)
}

// patch 用事件携带的任务快照就地更新缓存。
// 返回 true 表示缓存的归属/顺序需要后端重新确认（调用方应 invalidate）。
func (tl *taskList) patch(t *api.Task, touchVersion bool) bool {
	needle := strings.ToLower(strings.TrimSpace(tl.searchQ.Peek()))
	fv := tl.statusFilterVal()
	statusFiltered := fv != "" && api.StatusFilter(fv) != api.FilterAll
	groupName, groupFiltered := tl.groupFilterVal()

	tl.cacheMu.Lock()
	defer tl.cacheMu.Unlock()
	if touchVersion {
		tl.cacheGen++
	}
	if !tl.cacheValid {
		return false
	}
	for i, cur := range tl.cache {
		if cur == nil || cur.ID != t.ID {
			continue
		}
		// 状态筛选下，状态变化可能让任务进出集合，且它在结果中的排序位置
		// 由后端 SQL 决定——UI 不在这里复制那份映射，交给 filtered() 重查。
		if statusFiltered && cur.Status != t.Status {
			return true
		}
		if groupFiltered && strings.TrimSpace(cur.Group) != strings.TrimSpace(t.Group) {
			return true
		}
		if needle != "" && !matchesSearch(t, needle) {
			tl.cache = append(tl.cache[:i], tl.cache[i+1:]...)
			return false
		}
		tl.cache[i] = t
		return false
	}
	if groupFiltered {
		// 不在当前分组缓存里的任务只有属于该分组时才需要重新取数。
		return strings.TrimSpace(t.Group) == groupName
	}
	return !statusFiltered && (needle == "" || matchesSearch(t, needle))
}

// applyLanguage 在语言切换时刷新表头与空状态文案。
func (tl *taskList) applyLanguage() {
	tl.headerName.Set(locales.TaskListHeaderName())
	tl.headerPriority.Set(locales.TaskListHeaderPriority())
	tl.headerSize.Set(locales.TaskListHeaderSize())
	tl.headerStatus.Set(locales.TaskListHeaderStatus())
	tl.emptyText.Set(tl.emptyTextNow())
	tl.updateSearchCount(len(tl.items.Peek()))
	tl.cacheMu.Lock()
	err := tl.cacheErr
	tl.cacheMu.Unlock()
	if err != nil {
		tl.loadErrorText.Set(locales.TaskListLoadError(err.Error()))
	}
}

// headerNameSort 返回点击名称表头应切换到的排序方式。
func (tl *taskList) headerNameSort() api.TaskSort {
	if GlobalSettings.TaskSort == api.SortNameAsc {
		return api.SortNameDesc
	}
	return api.SortNameAsc
}

// toggleSort 应用点击表头得到的新排序并刷新列表。
func (tl *taskList) toggleSort(sort api.TaskSort) {
	if GlobalSettings.TaskSort == sort {
		return
	}
	GlobalSettings.TaskSort = sort
	if tl.onSortChange != nil {
		tl.onSortChange(sort)
	}
	tl.invalidate()
	tl.refresh()
}

// retry 在错误条点「重试」时重新取数。
func (tl *taskList) retry() {
	tl.invalidate()
	tl.refresh()
}

func (tl *taskList) setSearch(v string) {
	tl.searchQ.Set(v)
	tl.refresh()
}

// refresh 在过滤条件或集合变化后重新发布条目。
func (tl *taskList) refresh() {
	tl.publish()
}

// refreshLoading 在当前过滤键还没有可用缓存且后台正在取数时显示加载态。
func (tl *taskList) refreshLoading() {
	if syncListFetch {
		tl.showLoading.Set(false)
		return
	}
	key := tl.filterKey()
	tl.cacheMu.Lock()
	ready := tl.cacheValid && tl.cacheKey == key
	pending := tl.fetching && tl.fetchWant == key
	tl.cacheMu.Unlock()
	tl.showLoading.Set(!ready && pending)
}

// refreshEmptyState 只在「当前过滤条件确实已加载完成且结果为空」时
// 显示空状态：取数还没返回就显示空状态，会先闪一下「暂无任务」。
func (tl *taskList) refreshEmptyState() {
	key := tl.filterKey()
	tl.cacheMu.Lock()
	ready := tl.cacheValid && tl.cacheKey == key
	empty := len(tl.cache) == 0
	err := tl.cacheErr
	tl.cacheMu.Unlock()
	if ready && err != nil {
		tl.showEmpty.Set(false)
		tl.loadErrorText.Set(locales.TaskListLoadError(err.Error()))
		tl.showLoadError.Set(true)
		return
	}
	tl.showLoadError.Set(false)
	if !ready || !empty {
		tl.showEmpty.Set(false)
		return
	}
	tl.emptyText.Set(tl.emptyTextNow())
	tl.showEmpty.Set(true)
}

// emptyTextNow 根据当前是否处于搜索/状态筛选选择空状态措辞：
// 有筛选条件却一个任务都没有，意思不是「还没有任务」。
func (tl *taskList) emptyTextNow() string {
	search := strings.TrimSpace(tl.searchQ.Peek())
	fv := tl.statusFilterVal()
	_, groupFiltered := tl.groupFilterVal()
	filtered := (fv != "" && api.StatusFilter(fv) != api.FilterAll) || groupFiltered
	if search != "" || filtered {
		return locales.TaskListEmptyFiltered()
	}
	return locales.TaskListEmpty()
}

// onEvent 把事件反应到列表与对应的行上。
//
// 事件已经携带任务快照，因此非集合类事件只需就地打补丁：progress 事件
// 只更新对应行的信号，状态事件就地替换缓存快照后再发布，两者都不再触发
// svc.List。只有集合真正变化才重新向后端取数。
func (tl *taskList) onEvent(ev api.Event) {
	if ev.Task == nil {
		tl.invalidate()
		tl.refresh()
		return
	}

	row, ok := tl.rowOf(ev.Task.ID)

	if ev.Why == "progress" {
		// 进度事件只影响该行的进度显示：写该行的信号即可，
		// 不触碰 items，避免整表重建。
		tl.patchProgress(ev.Task)
		if ok {
			row.onProgress(ev)
		}
		return
	}

	// 状态事件到达时，若行持有匹配的乐观覆盖，则清掉它，
	// 让 refresh 重新按真实 status 渲染（进度事件不清覆盖，避免乐观闪烁）。
	if ok && row.optimisticStatus != nil && *row.optimisticStatus == ev.Task.Status {
		row.optimisticStatus = nil
	}
	if ev.Why == "added" || tl.patchStatus(ev.Task) {
		tl.invalidate()
	}
	tl.refresh()
	if ok {
		row.task = ev.Task
		row.refresh()
	}
}

// setOptimistic 给定任务 ID 立刻设置其行的乐观状态并刷新。
func (tl *taskList) setOptimistic(taskID string, st api.Status) {
	row, ok := tl.rowOf(taskID)
	if !ok {
		return
	}
	row.setOptimistic(&st)
}
